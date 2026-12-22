package httpapi

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestReadyzChecksDataDirectory(t *testing.T) {
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz = %d, body = %s", rec.Code, rec.Body.String())
	}

	s.cfg.DataDir = filepath.Join(t.TempDir(), "missing")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with missing data dir = %d, want 503", rec.Code)
	}
}

func TestReadyzChecksCacheAndLivezStaysLive(t *testing.T) {
	s, store := newTestServerWithStore(t, http.NotFoundHandler())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with closed cache = %d, want 503", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("livez with closed cache = %d, want 200", rec.Code)
	}
}
