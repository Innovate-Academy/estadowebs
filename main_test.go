package main

import (
	"path/filepath"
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
	if got := len(monitor.list()); got != 1 {
		t.Fatalf("new monitor contains %d sites, want initial site", got)
	}

	added, err := monitor.add("Example", "example.com")
	if err != nil {
		t.Fatal(err)
	}
	monitor, err = newMonitor(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(monitor.list()); got != 2 {
		t.Fatalf("reloaded monitor contains %d sites, want 2", got)
	}

	removed, err := monitor.remove(added.ID)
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
	if got := len(monitor.list()); got != 1 {
		t.Fatalf("reloaded monitor contains %d sites after deletion, want 1", got)
	}
}
