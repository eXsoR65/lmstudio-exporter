package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eXsoR65/lmstudio-exporter/internal/lms"
	"github.com/eXsoR65/lmstudio-exporter/internal/metrics"
)

// The listener may be reachable from the LAN, so it must serve only the
// three documented endpoints. A "/" page or a debug handler (pprof,
// expvar) would widen what the network can see.
func TestMuxServesOnlyDocumentedEndpoints(t *testing.T) {
	store := metrics.NewStore("test", "", "")
	store.SetPoll(lms.DaemonStatus{Running: true}, nil, true)
	mux := newMux("/metrics", store)

	tests := []struct {
		path string
		want int
	}{
		{"/metrics", http.StatusOK},
		{"/healthz", http.StatusOK},
		{"/readyz", http.StatusOK},
		{"/", http.StatusNotFound},
		{"/index.html", http.StatusNotFound},
		{"/debug/pprof/", http.StatusNotFound},
		{"/debug/vars", http.StatusNotFound},
		{"/metrics/extra", http.StatusNotFound},
		{"/v1/models", http.StatusNotFound},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if rec.Code != tt.want {
			t.Errorf("GET %s: status %d, want %d", tt.path, rec.Code, tt.want)
		}
	}
}

func TestReadyzReflectsDaemonState(t *testing.T) {
	store := metrics.NewStore("test", "", "")
	mux := newMux("/metrics", store)
	get := func() int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return rec.Code
	}
	if code := get(); code != http.StatusServiceUnavailable {
		t.Fatalf("before first poll: %d, want 503", code)
	}
	store.SetDaemonOnly(lms.DaemonStatus{Running: false}, true)
	if code := get(); code != http.StatusServiceUnavailable {
		t.Fatalf("daemon stopped: %d, want 503", code)
	}
	store.SetPoll(lms.DaemonStatus{Running: true}, nil, true)
	if code := get(); code != http.StatusOK {
		t.Fatalf("daemon running: %d, want 200", code)
	}
}
