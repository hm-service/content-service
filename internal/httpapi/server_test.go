package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/cache"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
	"hiromuraki.dev/content-service/internal/sign"
)

func TestIfNoneMatch(t *testing.T) {
	const etag = `"abc"`
	cases := []struct {
		header string
		want   bool
	}{
		{`"abc"`, true},
		{`W/"abc"`, true},
		{`"other", "abc"`, true},
		{`"other"`, false},
		{"*", true},
		{"", false},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		if c.header != "" {
			req.Header.Set("If-None-Match", c.header)
		}
		if got := ifNoneMatch(req, etag); got != c.want {
			t.Errorf("ifNoneMatch(%q) = %v, want %v", c.header, got, c.want)
		}
	}
}

func TestKebabCase(t *testing.T) {
	cases := map[string]string{
		"NotFoundError":                  "not-found-error",
		"UnableToGenerateThumbnailError": "unable-to-generate-thumbnail-error",
		"BadFile":                        "bad-file",
	}
	for in, want := range cases {
		if got := kebabCase(in); got != want {
			t.Errorf("kebabCase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidPropertyLength(t *testing.T) {
	if !validProperty("md5") {
		t.Fatal("md5 rejected")
	}
	if validProperty("") {
		t.Fatal("empty property accepted")
	}
	if validProperty(strings.Repeat("p", 256)) {
		t.Fatal("256-char property accepted")
	}
	if !validProperty(strings.Repeat("p", 255)) {
		t.Fatal("255-char property rejected")
	}
	if validProperty("a\nb") {
		t.Fatal("newline property accepted")
	}
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	return newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file/type" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"contentType":"text/plain"}`)
	}))
}

func newTestServerWithMedia(t *testing.T, handler http.Handler) *Server {
	t.Helper()
	s, _ := newTestServerWithStore(t, handler)
	return s
}

func newTestServerWithStore(t *testing.T, handler http.Handler) (*Server, *cache.Store) {
	t.Helper()
	mediaSrv := httptest.NewServer(handler)
	t.Cleanup(mediaSrv.Close)

	dir := t.TempDir()
	store, err := cache.Open(filepath.Join(dir, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.Config{
		DataDir:         dir,
		AllowedOrigins:  []string{"http://example.test"},
		SignatureKey:    []byte("0123456789abcdef"),
		MaxBlobSize:     1 << 20,
		MediaServiceURL: mediaSrv.URL,
	}
	repository := repo.New(dir, store)
	client, err := media.NewClient(cfg.MediaServiceURL)
	if err != nil {
		t.Fatal(err)
	}
	svc := blob.NewService(repository, store, client)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, svc, sign.New(cfg.SignatureKey), logger), store
}

func signedURL(method, path string, key []byte, expires int64) string {
	q := url.Values{}
	q.Set("sign", sign.Sign(key, method, path, expires))
	q.Set("expires", strconv.FormatInt(expires, 10))
	return path + "?" + q.Encode()
}

func TestServerRoutingAndCORS(t *testing.T) {
	s := newTestServer(t)

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/livez", nil))
	if rec.Code != 200 {
		t.Fatalf("livez = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/not-a-sha", nil)
	s.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("invalid sha = %d, want 400", rec.Code)
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("HEAD", "/"+strings.Repeat("a", 64)+"/metadata", nil))
	if rec.Code != 405 {
		t.Fatalf("HEAD metadata = %d, want 405", rec.Code)
	}

	// Preflight succeeds without any signature for an allowed origin.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("OPTIONS", "/abc", nil)
	req.Header.Set("Origin", "http://example.test")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	s.ServeHTTP(rec, req)
	if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Origin") != "http://example.test" {
		t.Fatalf("preflight = %d %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/"+strings.Repeat("a", 64), nil)
	req.Header.Set("Origin", "http://example.test")
	s.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("unsigned read = %d, want 403", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://example.test" {
		t.Fatal("403 response lost its CORS header")
	}
}

func TestServerUploadReadMetadataFlow(t *testing.T) {
	s := newTestServer(t)
	key := []byte("0123456789abcdef")
	expires := time.Now().Add(time.Hour).Unix()

	data := []byte("hello http api")
	sha := sha256hex(data)
	put := signedURL("PUT", "/"+sha, key, expires) + "&fileName=note.txt"
	req := httptest.NewRequest("PUT", put, strings.NewReader(string(data)))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("PUT = %d body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "/"+sha) {
		t.Fatalf("Location = %q", loc)
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", signedURL("GET", "/"+sha, key, expires), nil))
	if rec.Code != 200 || rec.Body.String() != string(data) {
		t.Fatalf("GET = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"`+sha+`"` {
		t.Fatalf("ETag = %q", rec.Header().Get("ETag"))
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", signedURL("GET", "/"+sha+"/metadata", key, expires), nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "\"contentType\":\"text/plain\"") {
		t.Fatalf("metadata = %d %q", rec.Code, rec.Body.String())
	}

	// The same content now returns 200, not 201.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("PUT", signedURL("PUT", "/"+sha, key, expires), strings.NewReader(string(data))))
	if rec.Code != 200 {
		t.Fatalf("second PUT = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", signedURL("GET", "/"+sha+"/computed/bogus", key, expires), nil))
	if rec.Code != 422 {
		t.Fatalf("unknown property = %d, want 422", rec.Code)
	}
}
func sha256hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
