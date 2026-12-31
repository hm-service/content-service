package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"hiromuraki.dev/content-service/internal/auth"
	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/logging"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
)

type object struct{ body, typ string }
type backend struct {
	mu                              sync.Mutex
	objects                         map[string]object
	calls, renders, sniffs, failure int
	t                               *testing.T
}

func (b *backend) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	w := httptest.NewRecorder()
	path := r.URL.Path
	if r.URL.Host == "ms" {
		if path == "/file/type" {
			b.sniffs++
			if r.Method != "POST" || r.URL.Query().Has("src") || r.ContentLength < 1 || r.ContentLength > 512 {
				b.t.Error("invalid sniff request")
			} else {
				data, err := io.ReadAll(r.Body)
				if err != nil || len(data) != int(r.ContentLength) {
					b.t.Error("missing sniff body")
				}
				if r.URL.Query().Get("fileName") == "pic.png" && string(data) != strings.Repeat("x", 512) {
					b.t.Error("unexpected file prefix")
				}
			}
			io.WriteString(w, `{"contentType":"image/png"}`)
			return w.Result(), nil
		}

		raw, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("src"))
		u, e := url.Parse(string(raw))
		if err != nil || e != nil || u.Host != "storage:8333" || u.Query().Get("X-Amz-Signature") == "" || r.Header.Get("Authorization") != "" {
			b.t.Error("invalid media source")
			return nil, fmt.Errorf("bad source")
		}
		if !strings.HasPrefix(u.Query().Get("X-Amz-Credential"), "access/") {
			b.t.Error("wrong media source credential")
		}
		src, ok := b.objects[u.Path]
		if !ok {
			w.WriteHeader(404)
			return w.Result(), nil
		}
		switch path {
		case "/image/thumbnail":
			b.renders++
			if src.typ != "image/png" || r.URL.Query().Get("width") != "320" {
				b.t.Error("wrong render")
			}
			io.WriteString(w, "RIFF1234WEBPtest")
		default:
			b.t.Error(path)
		}
		return w.Result(), nil
	}
	if r.URL.Host != "storage:8333" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=access/") {
		b.t.Error("invalid storage request")
	}
	if b.failure != 0 {
		w.WriteHeader(b.failure)
		return w.Result(), nil
	}
	obj, found := b.objects[path]
	switch r.Method {
	case "HEAD":
		if path != "/blob" && !found {
			w.WriteHeader(404)
		} else {
			w.Header().Set("Content-Type", obj.typ)
			w.Header().Set("Content-Length", fmt.Sprint(len(obj.body)))
		}
	case "PUT":
		if r.Header.Get("If-None-Match") != "*" || !strings.Contains(r.Header.Get("Authorization"), ";if-none-match;") {
			b.t.Error("unconditional write")
		}
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
			r.Body.Close()
		}
		if r.Header.Get("X-Amz-Content-Sha256") != fmt.Sprintf("%x", sha256.Sum256(body)) || int64(len(body)) != r.ContentLength {
			b.t.Error("wrong digest or size")
		}
		if found {
			w.WriteHeader(412)
		} else {
			b.objects[path] = object{string(body), r.Header.Get("Content-Type")}
		}
	default:
		b.t.Error(r.Method)
	}
	return w.Result(), nil
}

func gateway(t *testing.T, cfg config.Config, log io.Writer) *Server {
	t.Helper()
	tokens, e := auth.Parse([]byte(`[
 {"token":"reader","namespaces":["album"],"actions":["read"]},
 {"token":"writer","namespaces":["album"],"actions":["put"]},
 {"token":"multi","namespaces":["album","chat"],"actions":["read"]}
 ]`))
	if e != nil {
		t.Fatal(e)
	}
	ms, e := media.NewClient(cfg.MediaServiceURL)
	if e != nil {
		t.Fatal(e)
	}
	return New(cfg, blob.NewService(repo.New(cfg.S3), ms), tokens, slog.New(slog.NewTextHandler(log, nil)))
}

func setup(t *testing.T) (*Server, *backend, *bytes.Buffer) {
	b := &backend{objects: map[string]object{}, t: t}
	prev := http.DefaultTransport
	http.DefaultTransport = b
	t.Cleanup(func() { http.DefaultTransport = prev })
	logs := new(bytes.Buffer)
	s := gateway(t, config.Config{MaxBlobSize: 1024, MediaServiceURL: "http://ms", AllowedOrigins: []string{"https://web"}, S3: config.S3{
		Endpoint: "https://objects.example", InternalEndpoint: "http://storage:8333", AccessKey: "access", SecretKey: "secret", Region: "us-east-1", Bucket: "blob",
	}}, logs)
	return s, b, logs
}
func request(s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestAccess(t *testing.T) {
	s, b, logs := setup(t)
	short := "/" + strings.Repeat("a", 64)
	p := "/n/album" + short
	for _, tc := range []struct {
		method, path, token string
		status              int
	}{
		{"GET", p, "", 401}, {"GET", p + "?sign=x&expires=9999999999", "", 401}, {"HEAD", p, "bogus", 401},
		{"GET", p, "writer", 403}, {"PUT", p, "reader", 403}, {"GET", p, "multi", 307},
		{"GET", short, "reader", 404}, {"GET", short, "multi", 404}, {"HEAD", short, "reader", 404},
		{"PUT", short, "writer", 404}, {"GET", short + "/thumbnail/320x180@80", "reader", 404},
		{"HEAD", short, "multi", 404}, {"PUT", short, "multi", 404}, {"GET", short + "/thumbnail/320x180@80", "multi", 404},
		{"GET", "/n/" + short, "reader", 400}, {"GET", "/n/-bad" + short, "reader", 400},
		{"HEAD", "/n/chat" + short, "reader", 403}, {"PUT", "/n/chat" + short, "writer", 403},
		{"GET", "/n/chat" + short + "/thumbnail/320x180@80", "reader", 403},
		{"GET", p + "/thumbnail/320x180@80", "writer", 403},
		{"GET", "/n/invalid_ns" + short, "reader", 400}, {"GET", "/n/chat" + short, "reader", 403},
		{"GET", "/n/private" + short, "multi", 403}, {"GET", "/n/chat" + short, "multi", 307},
		{"GET", p + "/thumbnail/320x180q80", "reader", 400}, {"HEAD", p + "/thumbnail/320x180@80", "reader", 405},
		{"POST", "/sign", "reader", 404}, {"GET", p + "/metadata", "reader", 404}, {"GET", p + "/computed/md5", "reader", 404},
		{"GET", p + "/raw", "reader", 404}, {"DELETE", p, "reader", 405}, {"GET", "/livez", "", 200},
	} {
		w := request(s, tc.method, tc.path, tc.token, "")
		if w.Code != tc.status {
			t.Errorf("%+v got %d", tc, w.Code)
		}
	}
	w := request(s, "GET", p, "reader", "")
	if !strings.Contains(w.Header().Get("Location"), "X-Amz-Credential=access%2F") || b.calls != 0 || w.Code != 307 || w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Location"), "https://objects.example/blob/album"+short+"?") {
		t.Fatal(w, b.calls)
	}
	for _, v := range []string{"reader", "X-Amz", "expires=", "secret"} {
		if strings.Contains(logs.String(), v) {
			t.Error("sensitive log", v)
		}
	}
}

func TestContentFlow(t *testing.T) {
	s, b, _ := setup(t)
	body := strings.Repeat("x", 700)
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	p := "/n/album/" + sha
	check := func(method, path, token, body string, code int) *httptest.ResponseRecorder {
		w := request(s, method, path, token, body)
		if w.Code != code {
			t.Fatalf("%s %s got %d want %d %s", method, path, w.Code, code, w.Body.String())
		}
		return w
	}
	check("GET", "/readyz", "", "", 200)
	if b.calls != 1 {
		t.Fatal("expected exactly one HeadBucket")
	}
	check("HEAD", p, "reader", "", 404)
	check("PUT", p, "writer", "wrong", 422)
	check("PUT", p, "writer", strings.Repeat("a", 1025), 413)
	check("PUT", p+"?fileName=pic.png", "writer", body, 201)
	check("PUT", p, "writer", body, 204)
	check("PUT", p, "writer", "wrong", 422)
	if b.sniffs != 1 || len(b.objects) != 1 || b.objects["/blob/album/"+sha].body != body {
		t.Fatal(b.objects)
	}
	h := check("HEAD", p, "reader", "", 200).Header()
	if h.Get("Content-Type") != "image/png" || h.Get("Content-Length") != "700" {
		t.Fatal(h)
	}
	thumb := p + "/thumbnail/320x180@80"
	b.failure = 403
	check("GET", thumb, "reader", "", 503)
	check("GET", "/readyz", "", "", 503)
	b.failure = 0
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			w := request(s, "GET", thumb, "reader", "")
			if !strings.Contains(w.Header().Get("Location"), "X-Amz-Credential=access%2F") || w.Code != 307 || !strings.HasPrefix(w.Header().Get("Location"), "https://objects.example/blob/_cache/album/"+sha+"/thumbnail/320x180%4080.webp?") {
				t.Error(w)
			}
		})
	}
	wg.Wait()
	check("GET", thumb, "reader", "", 307)
	chat := "/n/chat/" + sha + "/thumbnail/320x180@80"
	check("GET", chat, "reader", "", 403)
	check("GET", chat, "multi", "", 404)
	check("GET", "/n/_cache/"+sha, "multi", "", 400)
	b.objects["/blob/chat/"+sha] = b.objects["/blob/album/"+sha]
	w := check("GET", chat, "multi", "", 307)
	if !strings.HasPrefix(w.Header().Get("Location"), "https://objects.example/blob/_cache/chat/"+sha+"/thumbnail/320x180%4080.webp?") {
		t.Fatal("wrong namespace in thumbnail redirect")
	}
	before := b.calls
	check("GET", thumb, "reader", "", 307)
	check("GET", chat, "multi", "", 307)
	if b.calls != before+2 || b.renders != 2 || len(b.objects) != 4 {
		t.Fatal(b.renders, b.objects)
	}
}

func TestCORSAndLanguage(t *testing.T) {
	s, _, _ := setup(t)
	r := httptest.NewRequest("OPTIONS", "/x", nil)
	r.Header.Set("Origin", "https://web")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://web" {
		t.Error(w)
	}
	r = httptest.NewRequest("GET", "/n/album/"+strings.Repeat("a", 64), nil)
	r.Header.Set("Accept-Language", "zh-CN")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "Bearer" || !strings.Contains(w.Body.String(), "令牌") {
		t.Error(w)
	}
}

func TestConcurrentUploads(t *testing.T) {
	s, b, _ := setup(t)
	const body = "identical"
	p := fmt.Sprintf("/n/album/%x", sha256.Sum256([]byte(body)))
	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for range cap(codes) {
		wg.Go(func() { codes <- request(s, "PUT", p, "writer", body).Code })
	}
	wg.Wait()
	close(codes)
	created := 0
	for code := range codes {
		switch code {
		case 201:
			created++
		case 204:
		default:
			t.Error(code)
		}
	}
	if created != 1 || b.sniffs != 1 || len(b.objects) != 1 {
		t.Fatalf("created=%d sniffs=%d objects=%d", created, b.sniffs, len(b.objects))
	}
}
func TestStreamingLimitAndEmptyUpload(t *testing.T) {
	s, b, _ := setup(t)
	p := fmt.Sprintf("/n/album/%x", sha256.Sum256(nil))
	r := httptest.NewRequest("PUT", p, strings.NewReader(strings.Repeat("x", 1025)))
	r.Header.Set("Authorization", "Bearer writer")
	r.ContentLength = -1
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 413 || b.calls != 0 {
		t.Fatal(w.Code, b.calls)
	}
	if w := request(s, "PUT", p, "writer", ""); w.Code != 201 || b.sniffs != 0 {
		t.Fatal(w.Code, b.sniffs)
	}
}

func TestAccessLogTokenID(t *testing.T) {
	s, _, logs := setup(t)
	s.logger = logging.New(logs, "content-service")
	path := "/n/album/" + strings.Repeat("a", 64) + "?X-Amz-Signature=private"
	for _, tc := range []struct {
		token, id string
		status    int
	}{
		{"reader", "3d0941", 307}, {"writer", "b93006", 403}, {"multi", "4bd77c", 307}, {"delta", "", 401}, {"", "", 401},
	} {
		logs.Reset()
		w := request(s, "GET", path, tc.token, "")
		if w.Code != tc.status {
			t.Fatalf("got %d, want %d", w.Code, tc.status)
		}
		var record struct {
			ID *string `json:"token_id"`
		}
		if err := json.Unmarshal(logs.Bytes(), &record); err != nil || record.ID == nil || *record.ID != tc.id {
			t.Errorf("unexpected token_id for status %d, want %q", tc.status, tc.id)
		}
		for _, secret := range []string{tc.token, fmt.Sprintf("%x", sha256.Sum256([]byte(tc.token))), "X-Amz", "objects.example", w.Header().Get("Location")} {
			if secret != "" && strings.Contains(logs.String(), secret) {
				t.Fatal("sensitive data in access log")
			}
		}
	}
}
