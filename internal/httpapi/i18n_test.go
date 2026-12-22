package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type problemBody struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

func TestProblemResponsesFollowAcceptLanguage(t *testing.T) {
	s := newTestServer(t)
	sha := strings.Repeat("a", 64)
	expires := time.Now().Add(time.Hour).Unix()
	key := s.cfg.SignatureKey
	cases := []struct {
		name     string
		method   string
		target   string
		status   int
		zhDetail string
		enDetail string
		allow    string
	}{
		{"invalid parameter", http.MethodGet, "/not-a-sha", 400, "参数 sha256 的值不合法", "parameter sha256 has an unacceptable value", ""},
		{"invalid signature", http.MethodGet, "/" + sha, 403, "expires 与 sign 必须是未过期的有效签名", "expires and sign must carry a valid signature that has not expired", ""},
		{"missing file", http.MethodGet, signedURL("GET", "/"+sha, key, expires), 404, "文件不存在", "file not found", ""},
		{"method not allowed", http.MethodPost, "/" + sha + "/metadata", 405, "该路由不允许此请求方法", "the request method is not allowed for this route", "GET"},
		{"route not found", http.MethodGet, "/no/such/path/here", 404, "请求的路由不存在", "the requested route was not found", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, langCase := range []struct {
				header string
				lang   string
				detail string
			}{
				{"", "en-us", tc.enDetail},
				{"en-US,en;q=0.8", "en-us", tc.enDetail},
				{"zh-CN,zh;q=0.9", "zh-cn", tc.zhDetail},
			} {
				req := httptest.NewRequest(tc.method, tc.target, nil)
				if langCase.header != "" {
					req.Header.Set("Accept-Language", langCase.header)
				}
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
				}
				if got := rec.Header().Get("Content-Language"); got != langCase.lang {
					t.Fatalf("Content-Language = %q, want %q", got, langCase.lang)
				}
				if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Language") {
					t.Fatalf("Vary = %q, want Accept-Language", got)
				}
				if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/problem+json") {
					t.Fatalf("Content-Type = %q", got)
				}
				if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
					t.Fatalf("Allow = %q, want %q", rec.Header().Get("Allow"), tc.allow)
				}
				var body problemBody
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("problem body: %v\n%s", err, rec.Body.String())
				}
				if body.Status != tc.status || body.Detail != langCase.detail {
					t.Fatalf("body = %#v", body)
				}
				if body.Title == "" {
					t.Fatal("problem title is empty")
				}
			}
		})
	}
}

func TestLanguageHeadersAreSetOnSuccess(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/livez", nil)
	req.Header.Set("Accept-Language", "zh-CN")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("livez = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Language"); got != "zh-cn" {
		t.Fatalf("Content-Language = %q", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Language") {
		t.Fatalf("Vary = %q", got)
	}
}
