package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hiromuraki.dev/content-service/internal/logging"
)

type accessLog struct {
	Service    string   `json:"service"`
	Timestamp  string   `json:"timestamp"`
	Message    string   `json:"msg"`
	ClientIP   string   `json:"client_ip"`
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Status     int      `json:"status"`
	DurationMS *float64 `json:"duration_ms"`
}

func TestAccessLogHasTimestampAndClientIPButSkipsLivez(t *testing.T) {
	s := newTestServer(t)
	var buf bytes.Buffer
	s.logger = logging.New(&buf, "content-service")

	s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/livez", nil))
	if buf.Len() != 0 {
		t.Fatalf("livez was logged: %s", buf.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/not-a-sha", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	s.ServeHTTP(httptest.NewRecorder(), req)

	var record accessLog
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("access log is not JSON: %v\n%s", err, buf.String())
	}
	if record.Service != "content-service" || record.Message != "request" {
		t.Fatalf("record = %#v", record)
	}
	if record.ClientIP != "203.0.113.9" || record.Method != http.MethodGet || record.Path != "/not-a-sha" || record.Status != http.StatusBadRequest {
		t.Fatalf("record = %#v", record)
	}
	if record.DurationMS == nil {
		t.Fatal("duration_ms is missing")
	}
	if _, err := time.Parse(time.RFC3339Nano, record.Timestamp); err != nil {
		t.Fatalf("timestamp = %q: %v", record.Timestamp, err)
	}
}
