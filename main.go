package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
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

	_ "github.com/jackc/pgx/v5/stdlib"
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
	db       *sql.DB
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

func newPostgresMonitor(ctx context.Context, db *sql.DB) (*monitor, error) {
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS estadowebs_state (
			id SMALLINT PRIMARY KEY CHECK (id = 1),
			sites JSONB NOT NULL
		)
	`); err != nil {
		return nil, fmt.Errorf("create site storage table: %w", err)
	}
	initialSiteID, err := newID()
	if err != nil {
		return nil, err
	}
	initialSites, err := json.Marshal([]Site{{
		ID:     initialSiteID,
		Name:   "Innovate Academy",
		URL:    "https://www.innovateacademy.digital/",
		Checks: []Check{},
	}})
	if err != nil {
		return nil, fmt.Errorf("encode initial site: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO estadowebs_state (id, sites)
		VALUES (1, $1::jsonb)
		ON CONFLICT (id) DO NOTHING
	`, string(initialSites)); err != nil {
		return nil, fmt.Errorf("initialize site storage: %w", err)
	}
	return &monitor{db: db}, nil
}

func (m *monitor) list(ctx context.Context) ([]Site, error) {
	if m.db != nil {
		var content []byte
		if err := m.db.QueryRowContext(ctx, "SELECT sites FROM estadowebs_state WHERE id = 1").Scan(&content); err != nil {
			return nil, fmt.Errorf("read sites from database: %w", err)
		}
		var sites []Site
		if err := json.Unmarshal(content, &sites); err != nil {
			return nil, fmt.Errorf("decode sites from database: %w", err)
		}
		if sites == nil {
			sites = []Site{}
		}
		sort.Slice(sites, func(i, j int) bool {
			return strings.ToLower(sites[i].Name) < strings.ToLower(sites[j].Name)
		})
		return sites, nil
	}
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
	return sites, nil
}

func (m *monitor) updateDatabase(ctx context.Context, update func([]Site) ([]Site, error)) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin site update: %w", err)
	}
	defer tx.Rollback()
	var content []byte
	if err := tx.QueryRowContext(ctx, "SELECT sites FROM estadowebs_state WHERE id = 1 FOR UPDATE").Scan(&content); err != nil {
		return fmt.Errorf("read sites for update: %w", err)
	}
	var sites []Site
	if err := json.Unmarshal(content, &sites); err != nil {
		return fmt.Errorf("decode sites for update: %w", err)
	}
	sites, err = update(sites)
	if err != nil {
		return err
	}
	content, err = json.Marshal(sites)
	if err != nil {
		return fmt.Errorf("encode sites for update: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE estadowebs_state SET sites = $1::jsonb WHERE id = 1", string(content)); err != nil {
		return fmt.Errorf("write sites to database: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit site update: %w", err)
	}
	return nil
}

func (m *monitor) add(ctx context.Context, name, rawURL string) (Site, error) {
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
	if m.db != nil {
		err := m.updateDatabase(ctx, func(sites []Site) ([]Site, error) {
			return append(sites, *site), nil
		})
		if err != nil {
			return Site{}, err
		}
		return *site, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sites[id] = site
	if err := m.saveLocked(); err != nil {
		delete(m.sites, id)
		return Site{}, err
	}
	return *site, nil
}

func (m *monitor) remove(ctx context.Context, id string) (bool, error) {
	if m.db != nil {
		removed := false
		err := m.updateDatabase(ctx, func(sites []Site) ([]Site, error) {
			remaining := make([]Site, 0, len(sites))
			for _, site := range sites {
				if site.ID == id {
					removed = true
					continue
				}
				remaining = append(remaining, site)
			}
			return remaining, nil
		})
		return removed, err
	}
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

func (m *monitor) checkAll(ctx context.Context) error {
	sites, err := m.list(ctx)
	if err != nil {
		return err
	}
	const concurrency = 8
	semaphore := make(chan struct{}, concurrency)
	var checks sync.WaitGroup

checkSites:
	for _, site := range sites {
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
	return ctx.Err()
}

func (m *monitor) checkOne(ctx context.Context, site Site) {
	check := checkSite(ctx, site.URL)
	if m.db != nil {
		err := m.updateDatabase(ctx, func(sites []Site) ([]Site, error) {
			for i := range sites {
				if sites[i].ID != site.ID {
					continue
				}
				sites[i].Checks = append(sites[i].Checks, check)
				if len(sites[i].Checks) > maxHistory {
					sites[i].Checks = sites[i].Checks[len(sites[i].Checks)-maxHistory:]
				}
				break
			}
			return sites, nil
		})
		if err != nil {
			log.Printf("save status for %s: %v", site.URL, err)
		}
		return
	}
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
	required := os.Getenv("VERCEL") == "1" || os.Getenv("REQUIRE_ADMIN_PASSWORD") == "true"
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
		sites, err := m.list(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "No se pudieron cargar las webs"})
			log.Printf("list sites: %v", err)
			return
		}
		writeJSON(w, http.StatusOK, sites)
	})
	mux.HandleFunc("POST /api/sites", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var request siteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Solicitud no válida"})
			return
		}
		site, err := m.add(r.Context(), request.Name, request.URL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if os.Getenv("VERCEL") == "1" {
			m.checkOne(r.Context(), site)
		} else {
			go m.checkOne(context.Background(), site)
		}
		writeJSON(w, http.StatusCreated, site)
	}))
	mux.HandleFunc("DELETE /api/sites/{id}", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		removed, err := m.remove(r.Context(), r.PathValue("id"))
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
	mux.HandleFunc("GET /api/cron", func(w http.ResponseWriter, r *http.Request) {
		secret := os.Getenv("CRON_SECRET")
		if secret == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "El cron requiere configurar CRON_SECRET"})
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "No autorizado"})
			return
		}
		if err := m.checkAll(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "No se pudieron comprobar las webs"})
			log.Printf("scheduled check: %v", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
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
	isVercel := os.Getenv("VERCEL") == "1"
	if (isVercel || os.Getenv("REQUIRE_ADMIN_PASSWORD") == "true") && strings.TrimSpace(os.Getenv("ADMIN_PASSWORD")) == "" {
		log.Fatal("ADMIN_PASSWORD es obligatorio cuando REQUIRE_ADMIN_PASSWORD está activado")
	}
	if isVercel && strings.TrimSpace(os.Getenv("CRON_SECRET")) == "" {
		log.Fatal("CRON_SECRET es obligatorio en Vercel")
	}
	var (
		m   *monitor
		err error
	)
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		db, err := sql.Open("pgx", databaseURL)
		if err != nil {
			log.Fatal(err)
		}
		db.SetMaxOpenConns(5)
		db.SetMaxIdleConns(1)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := db.PingContext(ctx); err != nil {
			cancel()
			db.Close()
			log.Fatalf("connect to site database: %v", err)
		}
		m, err = newPostgresMonitor(ctx, db)
		cancel()
		if err != nil {
			db.Close()
			log.Fatal(err)
		}
		defer db.Close()
	} else {
		if isVercel || os.Getenv("REQUIRE_DATABASE") == "true" {
			log.Fatal("DATABASE_URL es obligatorio en el despliegue")
		}
		dataPath := os.Getenv("SITES_DATA_PATH")
		if dataPath == "" {
			dataPath = filepath.Join("data", "sites.json")
		}
		m, err = newMonitor(dataPath)
		if err != nil {
			log.Fatal(err)
		}
	}
	if !isVercel {
		checkContext, stopChecks := context.WithCancel(context.Background())
		defer stopChecks()
		go func() {
			if err := m.checkAll(checkContext); err != nil {
				log.Printf("initial site check: %v", err)
			}
			ticker := time.NewTicker(checkInterval)
			defer ticker.Stop()
			for {
				select {
				case <-checkContext.Done():
					return
				case <-ticker.C:
					if err := m.checkAll(checkContext); err != nil {
						log.Printf("scheduled site check: %v", err)
					}
				}
			}
		}()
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
