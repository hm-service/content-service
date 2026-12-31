package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiromuraki.dev/content-service/internal/auth"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/repo"
)

// Observe only method and path. Forward all traffic to the real transport.
type observedTransport func(*http.Request) (*http.Response, error)

func (f observedTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestS3Media uses the configured, dedicated test bucket. A fresh PNG and
// its thumbnail remain there for inspection. Never opt in on production.
func TestS3Media(t *testing.T) {
	if os.Getenv("CS_INTEGRATION") != "1" {
		t.Skip("set CS_INTEGRATION=1 with a test S3 bucket and MS")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	rand.Read(img.Pix)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
	p := "/n/cs-test/" + sha

	const thumb = "/thumbnail/320x180@80"
	original := "/" + cfg.S3.Bucket + "/cs-test/" + sha
	cached := "/" + cfg.S3.Bucket + "/_cache/cs-test/" + sha + thumb + ".webp"
	var heads, cacheHeads, writes atomic.Int32
	transport := http.DefaultTransport
	http.DefaultTransport = observedTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-") {
			if r.URL.Scheme+"://"+r.URL.Host != cfg.S3.InternalEndpoint {
				t.Error("unexpected storage endpoint")
			}
			switch r.Method {
			case "HEAD":
				heads.Add(1)
				if r.URL.Path == cached {
					cacheHeads.Add(1)
				}
			case "PUT":
				writes.Add(1)
				if r.URL.Path != original && r.URL.Path != cached {
					t.Error("unexpected S3 write")
				}
			default:
				t.Error("unexpected signed S3 operation")
			}
		}
		return transport.RoundTrip(r)
	})
	defer func() { http.DefaultTransport = transport }()
	// Count real MS calls without logging signed source URLs. Reject one
	// sniff request to exercise the failed-upload path before publishing.
	target, err := url.Parse(cfg.MediaServiceURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var renders atomic.Int32
	var sniffs atomic.Int32
	ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/type":
			sniffs.Add(1)
			if r.Method != "POST" || r.URL.Query().Has("src") || r.ContentLength != 512 {
				t.Error("expected direct 512-byte POST")
				w.WriteHeader(400)
				return
			}
			if r.URL.Query().Get("fileName") == "fail.png" {
				w.WriteHeader(503)
				return
			}
		case "/image/thumbnail":
			renders.Add(1)
			raw, e := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("src"))
			u, err := url.Parse(string(raw))
			if r.Method != "GET" || e != nil || err != nil || u.Scheme+"://"+u.Host != cfg.S3.InternalEndpoint || u.Path != original || u.Query().Get("X-Amz-Signature") == "" {
				t.Error("invalid MS source")
				w.WriteHeader(400)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer ms.Close()
	cfg.MediaServiceURL = ms.URL
	s := gateway(t, cfg, io.Discard)
	s.tokens, err = auth.Parse([]byte(`[{"token":"reader","namespaces":["cs-test","cs-empty"],"actions":["read"]},{"token":"writer","namespaces":["cs-test"],"actions":["put"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	cs := httptest.NewServer(s)
	defer cs.Close()
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	store := repo.New(cfg.S3)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := store.Ready(ctx); err != nil {
		t.Fatalf("S3 readiness: %v", err)
	}
	t.Log("HeadBucket succeeded")
	check := func(method, path, token, body string, status int) http.Header {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, cs.URL+path, strings.NewReader(body))
		if err != nil {
			t.Error("invalid CS request")
			return nil
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Error("CS request failed")
			return nil
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != status {
			t.Errorf("%s %s returned %d, want %d", method, path, resp.StatusCode, status)
		}
		return resp.Header
	}
	before := heads.Load()
	check("GET", "/readyz", "", "", 200)
	if heads.Load() != before+1 {
		t.Error("readiness must issue one HEAD")
	}
	check("GET", "/"+sha, "reader", "", 404)
	check("HEAD", "/n/other/"+sha, "reader", "", 403)
	check("HEAD", p, "reader", "", 404)
	t.Log("uploading PNG under cs-test/" + sha + " and detecting Content-Type via MS")
	check("PUT", p, "writer", "wrong", 422)
	check("PUT", p+"?fileName=fail.png", "writer", buf.String(), 503)
	check("HEAD", p, "reader", "", 404)
	check("PUT", p, "writer", buf.String(), 201)
	check("PUT", p, "writer", "wrong", 422)
	check("PUT", p, "writer", buf.String(), 204)
	h := check("HEAD", p, "reader", "", 200)
	if h.Get("Content-Type") != "image/png" || h.Get("Content-Length") != fmt.Sprint(buf.Len()) {
		t.Fatal(h)
	}
	// PUT through CS short-circuits duplicates. Exercise storage-side
	// preconditions independently, using the same bytes and a test-only key.
	if err := store.Create(t.Context(), "cs-test/"+sha, bytes.NewReader(buf.Bytes()), int64(buf.Len()), "image/png", sha); !errors.Is(err, repo.ErrExists) {
		t.Fatalf("expected 412 on a second conditional PUT, got %v", err)
	}
	t.Log("upload, metadata and conditional create passed")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { check("GET", p+thumb, "reader", "", 307) })
	}
	wg.Wait()
	if renders.Load() != 1 {
		t.Fatalf("20 concurrent requests triggered %d renders", renders.Load())
	}
	check("GET", "/n/cs-empty/"+sha+thumb, "reader", "", 404)
	for _, suffix := range []string{"", thumb, thumb} {
		before, cacheBefore := heads.Load(), cacheHeads.Load()
		location := check("GET", p+suffix, "reader", "", 307).Get("Location")
		key := original
		if suffix != "" {
			key = cached
			if heads.Load() != before+1 || cacheHeads.Load() != cacheBefore+1 {
				t.Error("cache hit must issue only one cache HEAD")
			}
		}
		u, err := url.Parse(location)
		if err != nil || u.Scheme+"://"+u.Host != cfg.S3.Endpoint || u.Path != key {
			t.Fatal("unexpected bucket or object key")
		}
		t.Log("checking signed GET " + p + suffix)
		unsigned, _, ok := strings.Cut(location, "?")
		if !ok {
			t.Fatal("expected signed Location")
		}
		anon, err := client.Get(unsigned)
		if err != nil {
			t.Fatal("anonymous GET failed at transport")
		}
		anon.Body.Close()
		if anon.StatusCode != 403 {
			t.Errorf("anonymous GET returned %d", anon.StatusCode)
		}
		resp, e := client.Get(location)
		if e != nil {
			t.Fatal("failed to fetch signed object")
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if e != nil || resp.StatusCode != 200 {
			t.Fatalf("signed GET %s status %d", suffix, resp.StatusCode)
		}
		if suffix == "" {
			if !bytes.Equal(data, buf.Bytes()) {
				t.Fatal("original mismatch")
			}
			req, err := http.NewRequest("GET", location, nil)
			if err != nil {
				t.Fatal("invalid signed location")
			}
			req.Header.Set("Range", "bytes=0-7")
			part, err := client.Do(req)
			if err != nil {
				t.Fatal("signed Range request failed")
			}
			prefix, err := io.ReadAll(io.LimitReader(part.Body, 9))
			part.Body.Close()
			if err != nil || part.StatusCode != 206 || !bytes.Equal(prefix, buf.Bytes()[:8]) {
				t.Fatalf("expected first 8 bytes, HTTP %d", part.StatusCode)
			}
		} else if len(data) < 12 || string(data[8:12]) != "WEBP" || resp.Header.Get("Content-Type") != "image/webp" {
			t.Fatal("expected WebP")
		}
	}
	if renders.Load() != 1 || sniffs.Load() != 2 {
		t.Fatal("cache hit or duplicate upload contacted MS again")
	}
	// One original, its deliberate 412 retry and one thumbnail.
	if writes.Load() != 3 {
		t.Errorf("got %d S3 writes, want 3", writes.Load())
	}
	t.Log("prefix POST, Range, 20 concurrent requests, one render and cache hits passed")
}
