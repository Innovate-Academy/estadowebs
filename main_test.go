package main

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "adds https", input: "example.com", want: "https://example.com"},
		{name: "accepts https path", input: "https://example.com/health", want: "https://example.com/health"},
		{name: "rejects unsupported scheme", input: "ftp://example.com", wantErr: true},
		{name: "rejects local IP", input: "http://127.0.0.1", wantErr: true},
		{name: "rejects localhost", input: "http://localhost", wantErr: true},
		{name: "rejects credentials", input: "https://user:pass@example.com", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizeURL(test.input)
			if (err != nil) != test.wantErr {
				t.Fatalf("normalizeURL() error = %v, wantErr %v", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Errorf("normalizeURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMonitorPersistsSitesAndDeletion(t *testing.T) {
	t.Parallel()
	dataPath := filepath.Join(t.TempDir(), "data", "sites.json")
	monitor, err := newMonitor(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	sites, err := monitor.list(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(sites); got != 1 {
		t.Fatalf("new monitor contains %d sites, want initial site", got)
	}

	added, err := monitor.add(context.Background(), "Example", "example.com")
	if err != nil {
		t.Fatal(err)
	}
	monitor, err = newMonitor(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	sites, err = monitor.list(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(sites); got != 2 {
		t.Fatalf("reloaded monitor contains %d sites, want 2", got)
	}

	removed, err := monitor.remove(context.Background(), added.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("remove() did not find the site")
	}
	monitor, err = newMonitor(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	sites, err = monitor.list(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(sites); got != 1 {
		t.Fatalf("reloaded monitor contains %d sites after deletion, want 1", got)
	}
}

func TestMutationRoutesRequireAdminPassword(t *testing.T) {
	t.Setenv("REQUIRE_ADMIN_PASSWORD", "true")
	monitor, err := newMonitor(filepath.Join(t.TempDir(), "sites.json"))
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"name":"Example","url":"example.com"}`))
	response := httptest.NewRecorder()
	monitor.handler().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured admin password status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}

	t.Setenv("ADMIN_PASSWORD", "test-password")
	handler := monitor.handler()
	request = httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"name":"Example","url":"example.com"}`))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized POST status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"name":"Example","url":"example.com"}`))
	request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:test-password")))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("authorized POST status = %d, want %d: %s", response.Code, http.StatusCreated, response.Body.String())
	}
}

func TestListenAddress(t *testing.T) {
	t.Setenv("ADDR", "")
	t.Setenv("PORT", "")
	if got := listenAddress(); got != "127.0.0.1:8080" {
		t.Fatalf("listenAddress() = %q, want local default", got)
	}

	t.Setenv("PORT", "10000")
	if got := listenAddress(); got != "0.0.0.0:10000" {
		t.Fatalf("listenAddress() = %q, want Render port", got)
	}

	t.Setenv("ADDR", "127.0.0.1:9090")
	if got := listenAddress(); got != "127.0.0.1:9090" {
		t.Fatalf("listenAddress() = %q, want ADDR override", got)
	}
}

func TestCronRouteRequiresSecret(t *testing.T) {
	t.Setenv("CRON_SECRET", "test-cron-secret")
	monitor := &monitor{sites: make(map[string]*Site)}
	handler := monitor.handler()

	request := httptest.NewRequest(http.MethodGet, "/api/cron", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized cron status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/cron", nil)
	request.Header.Set("Authorization", "Bearer test-cron-secret")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authorized cron status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
}
