package media

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestThumbnailSelectsEndpointAndSendsQuery(t *testing.T) {
	const source Source = "http://storage.test/blob/album/abc?X-Amz-Signature=example"
	var paths []string
	var queries []url.Values
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		queries = append(queries, r.URL.Query())
		_, _ = io.WriteString(w, "webp")
	})
	client, err := NewClient("http://media.test")
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = stubTransport{handler}
	got, err := client.Thumbnail(context.Background(), source, "IMAGE/PNG", 320, 180, 75)
	if err != nil || string(got) != "webp" {
		t.Fatalf("Thumbnail = (%q, %v), want webp", got, err)
	}
	if len(paths) != 1 || paths[0] != "/image/thumbnail" {
		t.Fatalf("paths = %v, want [/image/thumbnail]", paths)
	}
	if gotSrc := queries[0].Get("src"); gotSrc != base64.RawURLEncoding.EncodeToString([]byte(source)) {
		t.Errorf("src = %q, want unpadded base64url source URL", gotSrc)
	}
	if queries[0].Get("width") != "320" || queries[0].Get("height") != "180" || queries[0].Get("quality") != "75" {
		t.Errorf("query = %v", queries[0])
	}

	if _, err := client.Thumbnail(context.Background(), source, "video/mp4", 1, 2, 3); err != nil {
		t.Fatalf("video Thumbnail: %v", err)
	}
	if len(paths) != 2 || paths[1] != "/video/thumbnail" {
		t.Fatalf("paths = %v, want video endpoint after image endpoint", paths)
	}
	if _, err := client.Thumbnail(context.Background(), source, "application/pdf", 1, 2, 3); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("non-media Thumbnail error = %v, want ErrUnprocessable", err)
	}
	if len(paths) != 2 {
		t.Fatalf("non-media source made a media request: %v", paths)
	}
}

func TestThumbnailMapsServiceResponses(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   error
	}{
		{"not found", http.StatusNotFound, ErrNotFound},
		{"unprocessable", http.StatusUnprocessableEntity, ErrUnprocessable},
		{"server error", http.StatusInternalServerError, ErrUnavailable},
		{"bad request", http.StatusBadRequest, ErrUnavailable},
		{"unavailable", http.StatusServiceUnavailable, ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			})
			client, err := NewClient("http://media.test")
			if err != nil {
				t.Fatal(err)
			}
			client.http.Transport = stubTransport{handler}
			_, err = client.Thumbnail(context.Background(), Source("http://content.test/raw"), "image/png", 1, 1, 50)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	client, _ := NewClient("http://media.test")
	client.http.Transport = stubTransport{}
	if _, err := client.Thumbnail(context.Background(), Source("http://content.test/raw"), "image/png", 1, 1, 50); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("transport error = %v, want ErrUnavailable", err)
	}
}

func TestSniffSendsPrefixAndOptionalFileName(t *testing.T) {
	prefix := []byte("abc")
	var queries []url.Values
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != string(prefix) || r.Method != "POST" || r.Header.Get("Content-Type") != "application/octet-stream" || r.URL.Query().Has("src") {
			t.Error("wrong sniff request")
		}
		if r.URL.Path != "/file/type" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.Query())
		_, _ = io.WriteString(w, `{"contentType":"image/jpeg"}`)
	})
	client, err := NewClient("http://media.test")
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = stubTransport{handler}

	got, err := client.Sniff(context.Background(), prefix, "photo.jpg")
	if err != nil || got != "image/jpeg" {
		t.Fatalf("Sniff = (%q, %v), want image/jpeg", got, err)
	}
	if queries[0].Get("fileName") != "photo.jpg" {
		t.Errorf("fileName = %q", queries[0].Get("fileName"))
	}
	if _, err := client.Sniff(context.Background(), prefix, "   "); err != nil {
		t.Fatalf("Sniff without fileName: %v", err)
	}
	if queries[1].Has("fileName") {
		t.Errorf("blank fileName was sent: %v", queries[1])
	}
}

func TestSniffRejectsMissingOrMalformedContentType(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing field", `{}`},
		{"empty field", `{"contentType":""}`},
		{"blank field", `{"contentType":"   "}`},
		{"wrong field type", `{"contentType":42}`},
		{"invalid json", `not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			client, err := NewClient("http://media.test")
			if err != nil {
				t.Fatal(err)
			}
			client.http.Transport = stubTransport{handler}
			if _, err := client.Sniff(context.Background(), []byte("abc"), ""); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("error = %v, want ErrUnavailable", err)
			}
		})
	}
}

func TestClientKeepsBaseURLPath(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/image/thumbnail" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "webp")
	})
	client, err := NewClient("http://media.test" + "/api")
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = stubTransport{handler}
	if _, err := client.Thumbnail(context.Background(), "http://content.test/raw", "image/png", 1, 1, 50); err != nil {
		t.Fatalf("Thumbnail through base path: %v", err)
	}
}

func TestNewClientRejectsNonAbsoluteHTTPURLs(t *testing.T) {
	for _, raw := range []string{"media:8080", "/media", "ftp://media.example", "http://"} {
		if _, err := NewClient(raw); err == nil {
			t.Errorf("NewClient(%q) accepted invalid URL", raw)
		}
	}
}

type stubTransport struct{ http.Handler }

func (t stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.Handler == nil {
		return nil, errors.New("unavailable")
	}
	w := httptest.NewRecorder()
	t.ServeHTTP(w, req)
	return w.Result(), nil
}

func TestMediaRedirectRejected(t *testing.T) {
	c, err := NewClient("http://media.test")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.http.Transport = stubTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Location", "http://other.test/")
		w.WriteHeader(307)
	})}
	if _, err := c.Sniff(t.Context(), []byte("abc"), ""); !errors.Is(err, ErrUnavailable) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
