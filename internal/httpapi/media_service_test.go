package httpapi

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRawContentSkipsMetadataProbe(t *testing.T) {
	var probeCalls atomic.Int32
	s := newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeCalls.Add(1)
		http.Error(w, "media service must not be called", http.StatusInternalServerError)
	}))
	data := []byte("raw content bytes")
	sha := sha256hex(data)
	path := filepath.Join(s.cfg.DataDir, "blob", sha[:2], sha[2:4], sha)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour).Unix()

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, signedURL("GET", "/"+sha+"/raw", s.cfg.SignatureKey, expires), nil))
	if rec.Code != http.StatusOK || rec.Body.String() != string(data) {
		t.Fatalf("raw GET = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("raw Content-Type = %q", got)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("raw GET called the media service %d times", probeCalls.Load())
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+sha+"/raw", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned raw GET = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/"+sha+"/raw", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("HEAD raw = %d Allow=%q, want 405 GET", rec.Code, rec.Header().Get("Allow"))
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, signedURL("GET", "/"+strings.Repeat("a", 64)+"/raw", s.cfg.SignatureKey, expires), nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing raw GET = %d, want 404", rec.Code)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("raw requests called the media service %d times", probeCalls.Load())
	}
}

func TestThumbnailUsesSignedRawSourceThroughMediaService(t *testing.T) {
	data := []byte("fake image bytes")
	sha := sha256hex(data)
	key := []byte("0123456789abcdef")
	expires := time.Now().Add(time.Hour).Unix()

	sniffQueries := make(chan url.Values, 1)
	thumbQueries := make(chan url.Values, 1)
	var thumbCalls atomic.Int32
	var rawFetches atomic.Int32
	var contentSrv *httptest.Server
	mediaHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/type":
			sniffQueries <- r.URL.Query()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"contentType":"image/png"}`)
		case "/image/thumbnail":
			thumbCalls.Add(1)
			thumbQueries <- r.URL.Query()
			src, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("src"))
			if err != nil {
				http.Error(w, "bad src", http.StatusBadRequest)
				return
			}
			rawResp, err := (&http.Client{Timeout: 10 * time.Second}).Get(string(src))
			if err != nil {
				http.Error(w, "source fetch failed", http.StatusBadGateway)
				return
			}
			body, _ := io.ReadAll(rawResp.Body)
			_ = rawResp.Body.Close()
			if rawResp.StatusCode != http.StatusOK || !bytes.Equal(body, data) {
				t.Errorf("media source fetch = (%d, %q), want the uploaded bytes", rawResp.StatusCode, body)
				http.Error(w, "bad source", http.StatusBadGateway)
				return
			}
			rawFetches.Add(1)
			w.Header().Set("Content-Type", "image/webp")
			_, _ = io.WriteString(w, "fake-webp")
		default:
			http.NotFound(w, r)
		}
	})
	s := newTestServerWithMedia(t, mediaHandler)
	contentSrv = httptest.NewServer(s)
	t.Cleanup(contentSrv.Close)
	client := &http.Client{Timeout: 10 * time.Second}

	putURL := contentSrv.URL + signedURL("PUT", "/"+sha, key, expires) + "&fileName=pic.png"
	putReq, err := http.NewRequest(http.MethodPut, putURL, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusCreated || !strings.Contains(string(putBody), `"contentType":"image/png"`) {
		t.Fatalf("PUT = %d %s", putResp.StatusCode, putBody)
	}

	sniffQuery := <-sniffQueries
	if sniffQuery.Get("fileName") != "pic.png" {
		t.Fatalf("sniff fileName = %q, want pic.png", sniffQuery.Get("fileName"))
	}
	decoded, err := base64.RawURLEncoding.DecodeString(sniffQuery.Get("src"))
	if err != nil {
		t.Fatalf("decode sniff src: %v", err)
	}
	sourceURL, err := url.Parse(string(decoded))
	if err != nil || sourceURL.Path != "/"+sha+"/raw" {
		t.Fatalf("sniff source = %q, want the signed raw URL", decoded)
	}
	if sourceURL.Query().Get("sign") == "" || sourceURL.Query().Get("expires") == "" {
		t.Fatalf("sniff source is not signed: %q", decoded)
	}

	thumbPath := "/" + sha + "/thumbnail/32x24q50"
	getThumb := func() (*http.Response, []byte) {
		req, err := http.NewRequest(http.MethodGet, contentSrv.URL+signedURL("GET", thumbPath, key, expires), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, body
	}
	resp, body := getThumb()
	if resp.StatusCode != http.StatusOK || string(body) != "fake-webp" {
		t.Fatalf("thumbnail GET = %d %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/webp" {
		t.Fatalf("thumbnail Content-Type = %q", got)
	}
	q := <-thumbQueries
	if q.Get("width") != "32" || q.Get("height") != "24" || q.Get("quality") != "50" {
		t.Fatalf("thumbnail query = %v", q)
	}
	if thumbCalls.Load() != 1 || rawFetches.Load() != 1 {
		t.Fatalf("media calls: thumbnail=%d raw=%d, want 1 each", thumbCalls.Load(), rawFetches.Load())
	}

	resp, body = getThumb()
	if resp.StatusCode != http.StatusOK || string(body) != "fake-webp" {
		t.Fatalf("cached thumbnail GET = %d %q", resp.StatusCode, body)
	}
	if thumbCalls.Load() != 1 || rawFetches.Load() != 1 {
		t.Fatalf("cached thumbnail made more media calls: thumbnail=%d raw=%d", thumbCalls.Load(), rawFetches.Load())
	}
}

func putBlobForTest(t *testing.T, s *Server, data []byte, fileName string) string {
	t.Helper()
	sha := sha256hex(data)
	expires := time.Now().Add(time.Hour).Unix()
	target := signedURL("PUT", "/"+sha, s.cfg.SignatureKey, expires)
	if fileName != "" {
		target += "&fileName=" + url.QueryEscape(fileName)
	}
	rec := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, target, bytes.NewReader(data))
	s.ServeHTTP(rec, request)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
	}
	return sha
}

func TestComputedImageHashesUseMediaServiceAndCache(t *testing.T) {
	var perceptualCalls atomic.Int32
	var averageCalls atomic.Int32
	s := newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/type":
			_, _ = io.WriteString(w, `{"contentType":"image/png"}`)
		case "/image/perceptual-hash":
			perceptualCalls.Add(1)
			_, _ = io.WriteString(w, `{"perceptualHash":"0123456789abcdef"}`)
		case "/image/average-hash":
			averageCalls.Add(1)
			_, _ = io.WriteString(w, `{"averageHash":"fedcba9876543210"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	sha := putBlobForTest(t, s, []byte("image bytes"), "pic.png")
	expires := time.Now().Add(time.Hour).Unix()
	getComputed := func(property string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, signedURL("GET", "/"+sha+"/computed/"+property, s.cfg.SignatureKey, expires), nil))
		return rec
	}
	for _, tc := range []struct {
		property string
		value    string
	}{
		{"phash", "0123456789abcdef"},
		{"ahash", "fedcba9876543210"},
	} {
		rec := getComputed(tc.property)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"value":"`+tc.value+`"`) {
			t.Fatalf("%s = %d %s", tc.property, rec.Code, rec.Body.String())
		}
		rec = getComputed(tc.property)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"value":"`+tc.value+`"`) {
			t.Fatalf("cached %s = %d %s", tc.property, rec.Code, rec.Body.String())
		}
	}
	if perceptualCalls.Load() != 1 || averageCalls.Load() != 1 {
		t.Fatalf("hash media calls = (%d, %d), want one each", perceptualCalls.Load(), averageCalls.Load())
	}
}

func TestUploadClassificationFailureFallsBackToDefaultContentType(t *testing.T) {
	var typeCalls atomic.Int32
	s := newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file/type" {
			typeCalls.Add(1)
		}
		http.Error(w, "media service unavailable", http.StatusInternalServerError)
	}))
	sha := putBlobForTest(t, s, []byte("unknown bytes"), "note.bin")
	expires := time.Now().Add(time.Hour).Unix()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, signedURL("GET", "/"+sha+"/metadata", s.cfg.SignatureKey, expires), nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"contentType":"application/octet-stream"`) {
		t.Fatalf("metadata = %d %s, want the default content type", rec.Code, rec.Body.String())
	}
	if typeCalls.Load() != 1 {
		t.Fatalf("media type calls = %d, want the cached fallback to avoid repeat calls", typeCalls.Load())
	}
}

func TestThumbnailUnprocessableIsCached(t *testing.T) {
	var thumbCalls atomic.Int32
	s := newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/type":
			_, _ = io.WriteString(w, `{"contentType":"image/png"}`)
		case "/image/thumbnail":
			thumbCalls.Add(1)
			w.WriteHeader(http.StatusUnprocessableEntity)
		default:
			http.NotFound(w, r)
		}
	}))
	sha := putBlobForTest(t, s, []byte("not really an image"), "broken.png")
	expires := time.Now().Add(time.Hour).Unix()
	path := signedURL("GET", "/"+sha+"/thumbnail/16x16q50", s.cfg.SignatureKey, expires)
	for attempt := 0; attempt < 2; attempt++ {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unable to generate file thumbnail") {
			t.Fatalf("attempt %d = %d %s", attempt+1, rec.Code, rec.Body.String())
		}
	}
	if thumbCalls.Load() != 1 {
		t.Fatalf("media thumbnail calls = %d, want one (failure sentinel cached)", thumbCalls.Load())
	}
}
