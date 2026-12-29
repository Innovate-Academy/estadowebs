package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var webFiles embed.FS

const (
	checkInterval = 30 * time.Second
	checkTimeout  = 10 * time.Second
	maxHistory    = 50
)

type Check struct {
	Success   bool      `json:"success"`
	Status    int       `json:"status"`
	Duration  int64     `json:"durationMs"`
	CheckedAt time.Time `json:"checkedAt"`
	Error     string    `json:"error,omitempty"`
}

type Site struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	URL    string  `json:"url"`
	Checks []Check `json:"checks"`
}

type siteRequest struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type monitor struct {
	mu       sync.RWMutex
	sites    map[string]*Site
	dataPath string
}

func newMonitor(dataPath string) (*monitor, error) {
	m := &monitor{sites: make(map[string]*Site), dataPath: dataPath}
	content, err := os.ReadFile(dataPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read site data: %w", err)
	}
	if err == nil {
		var sites []Site
		if err := json.Unmarshal(content, &sites); err != nil {
			return nil, fmt.Errorf("decode site data: %w", err)
		}
		for i := range sites {
			if sites[i].ID == "" {
				return nil, fmt.Errorf("site at index %d has no id", i)
			}
			normalizedURL, err := normalizeURL(sites[i].URL)
			if err != nil {
				return nil, fmt.Errorf("invalid URL for saved site %q: %w", sites[i].ID, err)
			}
			sites[i].URL = normalizedURL
			if sites[i].Checks == nil {
				sites[i].Checks = []Check{}
			}
			m.sites[sites[i].ID] = &sites[i]
		}
	} else {
		id, err := newID()
		if err != nil {
			return nil, err
		}
		m.sites[id] = &Site{
			ID:     id,
			Name:   "Innovate Academy",
			URL:    "https://www.innovateacademy.digital/",
			Checks: []Check{},
		}
		if err := m.saveLocked(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *monitor) list() []Site {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sites := make([]Site, 0, len(m.sites))
	for _, site := range m.sites {
		clone := *site
		clone.Checks = append([]Check{}, site.Checks...)
		sites = append(sites, clone)
	}
	sort.Slice(sites, func(i, j int) bool {
		return strings.ToLower(sites[i].Name) < strings.ToLower(sites[j].Name)
	})
	return sites
}

func (m *monitor) add(name, rawURL string) (Site, error) {
	normalizedURL, err := normalizeURL(rawURL)
	if err != nil {
		return Site{}, err
	}
	id, err := newID()
	if err != nil {
		return Site{}, err
	}
	if strings.TrimSpace(name) == "" {
		parsed, _ := url.Parse(normalizedURL)
		name = parsed.Hostname()
	}
	site := &Site{ID: id, Name: strings.TrimSpace(name), URL: normalizedURL, Checks: []Check{}}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sites[id] = site
	if err := m.saveLocked(); err != nil {
		delete(m.sites, id)
		return Site{}, err
	}
	return *site, nil
}

func (m *monitor) remove(id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	site, exists := m.sites[id]
	if !exists {
		return false, nil
	}
	delete(m.sites, id)
	if err := m.saveLocked(); err != nil {
		m.sites[id] = site
		return false, err
	}
	return true, nil
}

func (m *monitor) saveLocked() error {
	sites := make([]Site, 0, len(m.sites))
	for _, site := range m.sites {
		sites = append(sites, *site)
	}
	content, err := json.MarshalIndent(sites, "", "  ")
	if err != nil {
		return fmt.Errorf("encode site data: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(m.dataPath), 0700); err != nil {
		return fmt.Errorf("create site data directory: %w", err)
	}
	tempFile, err := os.CreateTemp(filepath.Dir(m.dataPath), "sites-*.json")
	if err != nil {
		return fmt.Errorf("create temporary site data file: %w", err)
	}
	tempName := tempFile.Name()
	defer os.Remove(tempName)
	if _, err := tempFile.Write(content); err != nil {
		tempFile.Close()
		return fmt.Errorf("write site data: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("close site data file: %w", err)
	}
	if err := os.Rename(tempName, m.dataPath); err != nil {
		return fmt.Errorf("save site data: %w", err)
	}
	return nil
}

func (m *monitor) checkAll(ctx context.Context) {
	const concurrency = 8
	semaphore := make(chan struct{}, concurrency)
	var checks sync.WaitGroup

checkSites:
	for _, site := range m.list() {
		select {
		case <-ctx.Done():
			break checkSites
		case semaphore <- struct{}{}:
		}
		checks.Add(1)
		go func(site Site) {
			defer checks.Done()
			defer func() { <-semaphore }()
			m.checkOne(ctx, site)
		}(site)
	}
	checks.Wait()
}

func (m *monitor) checkOne(ctx context.Context, site Site) {
	check := checkSite(ctx, site.URL)
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.sites[site.ID]
	if !exists {
		return
	}
	current.Checks = append(current.Checks, check)
	if len(current.Checks) > maxHistory {
		current.Checks = current.Checks[len(current.Checks)-maxHistory:]
	}
	if err := m.saveLocked(); err != nil {
		log.Printf("save status for %s: %v", current.URL, err)
	}
}

func checkSite(parent context.Context, rawURL string) Check {
	start := time.Now()
	result := Check{CheckedAt: start.UTC()}
	ctx, cancel := context.WithTimeout(parent, checkTimeout)
	defer cancel()

	client := &http.Client{
		Timeout: checkTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := normalizeURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		result.Error = err.Error()
		result.Duration = time.Since(start).Milliseconds()
		return result
	}
	request.Header.Set("User-Agent", "EstadoWebs/1.0")
	response, err := client.Do(request)
	result.Duration = time.Since(start).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Status = response.StatusCode
	result.Success = response.StatusCode >= 200 && response.StatusCode < 400
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1024))
	if err := response.Body.Close(); err != nil {
		result.Error = err.Error()
	}
	return result
}

func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("escribe una dirección web")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("usa una dirección http o https válida")
	}
	host := parsed.Hostname()
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("no se permiten direcciones de red local")
	}
	if ip := net.ParseIP(host); ip != nil && !isPublicIP(ip) {
		return "", errors.New("no se permiten direcciones de red local")
	}
	return parsed.String(), nil
}

func isPublicIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsMulticast() &&
		!ip.IsUnspecified()
}

func newID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("write JSON response: %v", err)
	}
}

func requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	password := os.Getenv("ADMIN_PASSWORD")
	required := os.Getenv("REQUIRE_ADMIN_PASSWORD") == "true"
	return func(w http.ResponseWriter, r *http.Request) {
		if password == "" {
			if required {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "La gestión requiere configurar una contraseña"})
				return
			}
			next(w, r)
			return
		}
		username, provided, ok := r.BasicAuth()
		if !ok || username != "admin" || subtle.ConstantTimeCompare([]byte(provided), []byte(password)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Contraseña de administración incorrecta"})
			return
		}
		next(w, r)
	}
}

func listenAddress() string {
	if address := os.Getenv("ADDR"); address != "" {
		return address
	}
	if port := os.Getenv("PORT"); port != "" {
		return net.JoinHostPort("0.0.0.0", port)
	}
	return "127.0.0.1:8080"
}

func (m *monitor) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sites", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, m.list())
	})
	mux.HandleFunc("POST /api/sites", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var request siteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Solicitud no válida"})
			return
		}
		site, err := m.add(request.Name, request.URL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, site)
		go m.checkOne(context.Background(), site)
	}))
	mux.HandleFunc("DELETE /api/sites/{id}", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		removed, err := m.remove(r.PathValue("id"))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "No se pudo guardar el cambio"})
			return
		}
		if !removed {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Web no encontrada"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		page, err := webFiles.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "No se pudo cargar la página", http.StatusInternalServerError)
			log.Printf("read embedded page: %v", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	return mux
}

func main() {
	dataPath := os.Getenv("SITES_DATA_PATH")
	if dataPath == "" {
		dataPath = filepath.Join("data", "sites.json")
	}
	m, err := newMonitor(dataPath)
	if err != nil {
		log.Fatal(err)
	}
	checkContext, stopChecks := context.WithCancel(context.Background())
	defer stopChecks()
	go func() {
		m.checkAll(checkContext)
		ticker := time.NewTicker(checkInterval)
		defer ticker.Stop()
		for {
			select {
			case <-checkContext.Done():
				return
			case <-ticker.C:
				m.checkAll(checkContext)
			}
		}
	}()
	if os.Getenv("REQUIRE_ADMIN_PASSWORD") == "true" && strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")) == "" {
		log.Fatal("ADMIN_PASSWORD es obligatorio cuando REQUIRE_ADMIN_PASSWORD está activado")
	}
	address := listenAddress()
	server := &http.Server{
		Addr:              address,
		Handler:           m.handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("EstadoWebs disponible en http://%s", address)
	log.Fatal(server.ListenAndServe())
}
