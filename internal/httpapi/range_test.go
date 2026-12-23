package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestParseRangeRequestMirrorsDotNetRangeHelper(t *testing.T) {
	tests := []struct {
		name   string
		values []string
		size   int64
		want   *byteRange
		range_ bool
	}{
		{"normal", []string{"bytes=0-9"}, 100, &byteRange{0, 9}, true},
		{"open ended", []string{"bytes=90-"}, 100, &byteRange{90, 99}, true},
		{"suffix", []string{"bytes=-5"}, 100, &byteRange{95, 99}, true},
		{"suffix clamped", []string{"bytes=-500"}, 100, &byteRange{0, 99}, true},
		{"end clamped", []string{"bytes=50-500"}, 100, &byteRange{50, 99}, true},
		{"whitespace", []string{"bytes= 0 - 4"}, 100, &byteRange{0, 4}, true},
		{"unit not validated", []string{"items=0-4"}, 100, &byteRange{0, 4}, true},
		{"missing", nil, 100, nil, false},
		{"empty", []string{""}, 100, nil, false},
		{"multiple comma", []string{"bytes=0-1,4-5"}, 100, nil, false},
		{"multiple fields", []string{"bytes=0-1", "bytes=4-5"}, 100, nil, false},
		{"wrong order is invalid and ignored", []string{"bytes=8-4"}, 100, nil, false},
		{"garbage is ignored", []string{"bytes=wat"}, 100, nil, false},
		{"unsatisfiable", []string{"bytes=100-200"}, 100, nil, true},
		{"suffix zero", []string{"bytes=-0"}, 100, nil, true},
		{"empty representation", []string{"bytes=0-0"}, 0, nil, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, isRange := parseRangeRequest(test.values, test.size)
			if isRange != test.range_ {
				t.Fatalf("isRange = %v, want %v", isRange, test.range_)
			}
			if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
				t.Fatalf("range = %+v, want %+v", got, test.want)
			}
		})
	}
}

func rangeTestUpload(t *testing.T) (*Server, []byte, string) {
	t.Helper()
	s := newTestServer(t)
	data := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	sha := putBlobForTest(t, s, data, "note.txt")
	return s, data, sha
}

func rangeRequest(s *Server, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	expires := time.Now().Add(time.Hour).Unix()
	req := httptest.NewRequest(method, signedURL(method, path, s.cfg.SignatureKey, expires), nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestGetContentRangeSingleAndHeaders(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	rec := rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": "bytes=10-19"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), data[10:20]) {
		t.Fatalf("body = %q", rec.Body.Bytes())
	}
	want := map[string]string{
		"Content-Range":  "bytes 10-19/" + strconv.Itoa(len(data)),
		"Content-Length": "10",
		"Accept-Ranges":  "bytes",
		"Content-Type":   "text/plain",
		"Cache-Control":  immutableCache,
	}
	for name, expected := range want {
		if got := rec.Header().Get(name); got != expected {
			t.Errorf("%s = %q, want %q", name, got, expected)
		}
	}
}

func TestGetContentRangeSuffixAndOpenEnded(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	cases := []struct {
		header string
		start  int
	}{
		{"bytes=10-", 10},
		{"bytes=-7", len(data) - 7},
		{"bytes=10-99999", 10},
	}
	for _, test := range cases {
		rec := rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": test.header})
		if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), data[test.start:]) {
			t.Fatalf("%s: status=%d body=%q", test.header, rec.Code, rec.Body.Bytes())
		}
	}
}

func TestGetContentIgnoresMultiRangeAndInvalidRange(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	for _, header := range []string{"bytes=0-1,4-5", "bytes=4-1", "bytes=wat"} {
		rec := rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": header})
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
			t.Fatalf("%s: status=%d body=%q", header, rec.Code, rec.Body.Bytes())
		}
		if got := rec.Header().Get("Content-Range"); got != "" {
			t.Fatalf("%s: Content-Range = %q", header, got)
		}
		if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
			t.Fatalf("%s: Accept-Ranges = %q", header, got)
		}
	}
}

func TestGetContentUnsatisfiableRangeIsBodiless416WithHeaders(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	rec := rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": "bytes=999-1000"})
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
	want := map[string]string{
		"Content-Range":  "bytes */" + strconv.Itoa(len(data)),
		"Content-Length": "0",
		"Accept-Ranges":  "bytes",
		"Content-Type":   "text/plain",
		"Cache-Control":  immutableCache,
		"ETag":           quote(sha),
	}
	for name, expected := range want {
		if got := rec.Header().Get(name); got != expected {
			t.Errorf("%s = %q, want %q", name, got, expected)
		}
	}
}

func TestHeadContentIgnoresRangeAndKeepsWholeLength(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	rec := rangeRequest(s, http.MethodHead, "/"+sha, map[string]string{"Range": "bytes=0-9"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD body length = %d", rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(data)) {
		t.Fatalf("Content-Length = %q", got)
	}
	if got := rec.Header().Get("Content-Range"); got != "" {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "" {
		t.Fatalf("Accept-Ranges = %q, want absent", got)
	}
	if got := rec.Header().Get("ETag"); got != quote(sha) {
		t.Fatalf("ETag = %q", got)
	}
}

func TestRawContentIgnoresRangeAndConditionals(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	rec := rangeRequest(s, http.MethodGet, "/"+sha+"/raw", map[string]string{
		"Range": "bytes=0-9", "If-None-Match": "*",
	})
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.Bytes())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(data)) {
		t.Fatalf("Content-Length = %q", got)
	}
	for _, name := range []string{"Content-Range", "Accept-Ranges"} {
		if got := rec.Header().Get(name); got != "" {
			t.Fatalf("%s = %q, want absent", name, got)
		}
	}
}

func TestIfRangeUsesStrongETagComparison(t *testing.T) {
	s, data, sha := rangeTestUpload(t)
	etag := quote(sha)
	rec := rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": "bytes=0-4", "If-Range": etag})
	if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), data[:5]) {
		t.Fatalf("matching If-Range: status=%d body=%q", rec.Code, rec.Body.Bytes())
	}
	for _, ifRange := range []string{"\"someone-else\"", "W/" + etag} {
		rec = rangeRequest(s, http.MethodGet, "/"+sha, map[string]string{"Range": "bytes=0-4", "If-Range": ifRange})
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) {
			t.Fatalf("If-Range %q: status=%d len=%d", ifRange, rec.Code, rec.Body.Len())
		}
	}
}

func TestThumbnailSupportsSingleRange(t *testing.T) {
	thumb := []byte("fake-webp-thumbnail-body")
	s := newTestServerWithMedia(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/type":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{\"contentType\":\"image/png\"}")
		case "/image/thumbnail":
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write(thumb)
		default:
			http.NotFound(w, r)
		}
	}))
	sha := putBlobForTest(t, s, []byte("fake image source"), "pic.png")
	rec := rangeRequest(s, http.MethodGet, "/"+sha+"/thumbnail/32x32q50", map[string]string{"Range": "bytes=5-9"})
	if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), thumb[5:10]) {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.Bytes())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 5-9/"+strconv.Itoa(len(thumb)) {
		t.Fatalf("Content-Range = %q", got)
	}
}
