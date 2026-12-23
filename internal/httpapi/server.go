// Package httpapi wires the content service's HTTP contract around blob.Service.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hiromuraki.dev/content-service/i18n"
	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/datadir"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/sign"
)

const (
	immutableCache      = "private, max-age=31536000, immutable"
	mediaSourceLifetime = 5 * time.Minute
)

// Server is the HTTP front end.
type Server struct {
	cfg     config.Config
	svc     *blob.Service
	signer  *sign.Signer
	logger  *slog.Logger
	mux     *http.ServeMux
	allowed map[string]struct{}
}

// New returns a Server and registers all routes.
func New(cfg config.Config, svc *blob.Service, signer *sign.Signer, logger *slog.Logger) *Server {
	s := &Server{
		cfg:     cfg,
		svc:     svc,
		signer:  signer,
		logger:  logger,
		mux:     http.NewServeMux(),
		allowed: make(map[string]struct{}, len(cfg.AllowedOrigins)),
	}
	for _, origin := range cfg.AllowedOrigins {
		s.allowed[origin] = struct{}{}
	}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /livez", s.handleLive)
	s.mux.HandleFunc("GET /readyz", s.handleReady)

	s.mux.HandleFunc("GET /{sha}", s.handleContent)
	s.mux.HandleFunc("PUT /{sha}", s.handleUpload)
	s.mux.HandleFunc("/{sha}", s.methodNotAllowedFor("GET, HEAD, PUT"))
	s.mux.HandleFunc("GET /{sha}/raw", s.handleRaw)
	s.mux.HandleFunc("HEAD /{sha}/raw", s.methodNotAllowed)
	s.mux.HandleFunc("/{sha}/raw", s.methodNotAllowed)
	s.mux.HandleFunc("GET /{sha}/metadata", s.handleMetadata)
	s.mux.HandleFunc("HEAD /{sha}/metadata", s.methodNotAllowed)
	s.mux.HandleFunc("/{sha}/metadata", s.methodNotAllowed)
	s.mux.HandleFunc("GET /{sha}/thumbnail/{spec}", s.handleThumbnail)
	s.mux.HandleFunc("HEAD /{sha}/thumbnail/{spec}", s.methodNotAllowed)
	s.mux.HandleFunc("/{sha}/thumbnail/{spec}", s.methodNotAllowed)
	s.mux.HandleFunc("GET /{sha}/computed/{property}", s.handleComputed)
	s.mux.HandleFunc("HEAD /{sha}/computed/{property}", s.methodNotAllowed)
	s.mux.HandleFunc("/{sha}/computed/{property}", s.methodNotAllowed)
}

func (s *Server) methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	s.writeMethodNotAllowed(w, r, "GET")
}

func (s *Server) methodNotAllowedFor(allow string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.writeMethodNotAllowed(w, r, allow)
	}
}

func (s *Server) writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	writeProblem(w, r, problem{Type: "/errors/method-not-allowed", Status: http.StatusMethodNotAllowed, messageKey: "error.request.method_not_allowed"})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(p)
}

// ServeHTTP applies CORS before routing. Preflights are answered here because the
// browser sends them without credentials and before any real request is made.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rw := &statusRecorder{ResponseWriter: w}
	setSecurityHeaders(rw.Header())
	defer s.logRequest(rw, r, start)
	defer s.recoverPanic(rw, r)

	lang := i18n.Negotiate(r.Header.Get("Accept-Language"))
	rw.Header().Set("Content-Language", string(lang))
	rw.Header().Add("Vary", "Accept-Language")

	origin := r.Header.Get("Origin")
	allowed := false
	if origin != "" {
		_, allowed = s.allowed[origin]
	}

	if r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != "" {
		s.preflight(rw, origin, allowed)
		return
	}

	if origin != "" {
		rw.Header().Add("Vary", "Origin")
		if allowed {
			rw.Header().Set("Access-Control-Allow-Origin", origin)
			rw.Header().Set("Access-Control-Expose-Headers", "ETag, Content-Length, Accept-Ranges")
		}
	}

	if (r.URL.Path == "/livez" || r.URL.Path == "/readyz") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.writeMethodNotAllowed(rw, r, "GET, HEAD")
		return
	}

	s.serveMux(rw, r)
}

func setSecurityHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
}

func (s *Server) logRequest(w *statusRecorder, r *http.Request, start time.Time) {
	if r.URL.Path == "/livez" {
		return
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	s.logger.Info("request",
		"client_ip", clientIP(r, s.cfg.TrustedProxies),
		"method", r.Method,
		"path", r.URL.Path,
		"status", status,
		"duration_ms", time.Since(start).Milliseconds(),
	)
}

func (s *Server) preflight(w http.ResponseWriter, origin string, allowed bool) {
	w.Header().Add("Vary", "Origin")
	if allowed {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PUT")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match, Range")
		w.Header().Set("Access-Control-Max-Age", "3600")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) recoverPanic(w http.ResponseWriter, r *http.Request) {
	if rec := recover(); rec != nil {
		s.logger.Error("request handler panic", "panic", rec, "path", r.URL.Path)
		writeProblem(w, r, problem{Type: "/errors/internal", Status: http.StatusInternalServerError, messageKey: "error.internal"})
	}
}

type responseBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *responseBuffer) Header() http.Header { return b.header }
func (b *responseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *responseBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

// serveMux converts ServeMux-generated 404/405 responses into localized problem
// details. Matched routes still go through ServeMux so path values are populated.
func (s *Server) serveMux(w http.ResponseWriter, r *http.Request) {
	handler, pattern := s.mux.Handler(r)
	if pattern != "" {
		s.mux.ServeHTTP(w, r)
		return
	}

	captured := &responseBuffer{header: make(http.Header)}
	handler.ServeHTTP(captured, r)
	switch captured.status {
	case http.StatusNotFound:
		writeProblem(w, r, problem{Type: "/errors/route-not-found", Status: http.StatusNotFound, messageKey: "error.request.route_not_found"})
		return
	case http.StatusMethodNotAllowed:
		if allow := captured.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		writeProblem(w, r, problem{Type: "/errors/method-not-allowed", Status: http.StatusMethodNotAllowed, messageKey: "error.request.method_not_allowed"})
		return
	}

	// Other ServeMux-generated responses (such as path-cleanup redirects) pass through.
	for name, values := range captured.header {
		w.Header()[name] = append([]string(nil), values...)
	}
	status := captured.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(captured.body.Bytes())
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if err := datadir.Check(s.cfg.DataDir); err != nil {
		s.logger.Warn("readiness probe failed", "component", "data_dir", "error", err)
		writeProblem(w, r, problem{Status: http.StatusServiceUnavailable, messageKey: "error.service.not_ready"})
		return
	}
	if err := s.svc.CheckCache(); err != nil {
		s.logger.Warn("readiness probe failed", "component", "cache", "error", err)
		writeProblem(w, r, problem{Status: http.StatusServiceUnavailable, messageKey: "error.service.not_ready"})
		return
	}
	w.WriteHeader(http.StatusOK)
}

// ---- content ----------------------------------------------------------------

func (s *Server) handleContent(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		s.handleHeadContent(w, r)
		return
	}
	sha := r.PathValue("sha")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !s.verify(w, r) {
		return
	}
	source := s.mediaSource(r)
	md, err := s.svc.Probe(r.Context(), sha, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	etag := quote(sha)
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r, etag) {
		w.Header().Set("Cache-Control", immutableCache)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	f, md, err := s.svc.OpenContent(r.Context(), sha, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", immutableCache)
	w.Header().Set("Content-Type", md.ContentType)
	serveRangeableContent(w, r, f, info.Size(), etag)
}

// handleHeadContent is the separate HEAD endpoint from the .NET implementation:
// it reports the whole representation and intentionally ignores Range.
func (s *Server) handleHeadContent(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !s.verify(w, r) {
		return
	}
	source := s.mediaSource(r)
	md, err := s.svc.Probe(r.Context(), sha, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	etag := quote(sha)
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r, etag) {
		w.Header().Set("Cache-Control", immutableCache)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Cache-Control", immutableCache)
	w.Header().Set("Content-Type", md.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(md.SizeInBytes, 10))
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleRaw(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !s.verify(w, r) {
		return
	}
	f, err := s.svc.OpenRawContent(r.Context(), sha)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) handleMetadata(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !s.verify(w, r) {
		return
	}
	source := s.mediaSource(r)
	md, err := s.svc.Probe(r.Context(), sha, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	etag := quote(sha)
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r, etag) {
		w.Header().Set("Cache-Control", immutableCache)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Cache-Control", immutableCache)
	writeJSON(w, http.StatusOK, metadataResponse{Sha256: sha, SizeInBytes: md.SizeInBytes, ContentType: md.ContentType})
}

func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	spec, ok := blob.ParseThumbnailSpec(r.PathValue("spec"))
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !ok {
		invalidParam(w, r, "spec")
		return
	}
	if !s.verify(w, r) {
		return
	}
	source := s.mediaSource(r)
	if _, err := s.svc.Probe(r.Context(), sha, source); err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	etag := quote(sha + ":thumbnail:" + spec.Raw)
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r, etag) {
		w.Header().Set("Cache-Control", immutableCache)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	data, err := s.svc.GetThumbnail(r.Context(), sha, spec, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", immutableCache)
	w.Header().Set("Content-Type", "image/webp")
	serveRangeableContent(w, r, bytes.NewReader(data), int64(len(data)), etag)
}

func (s *Server) handleComputed(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	property := r.PathValue("property")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if !validProperty(property) {
		invalidParam(w, r, "property")
		return
	}
	if !s.verify(w, r) {
		return
	}
	source := s.mediaSource(r)
	if _, err := s.svc.Probe(r.Context(), sha, source); err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	etag := quote(sha + ":computed:" + property)
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r, etag) {
		w.Header().Set("Cache-Control", immutableCache)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	value, err := s.svc.GetComputedProperty(r.Context(), sha, property, source)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", immutableCache)
	writeJSON(w, http.StatusOK, computedResponse{Sha256: sha, Property: property, Value: value})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}

	q := r.URL.Query()
	fileName := ""
	if values, present := q["fileName"]; present {
		if len(values) == 0 || !validFileName(values[0]) {
			invalidParam(w, r, "fileName")
			return
		}
		fileName = values[0]
	}
	if !s.verify(w, r) {
		return
	}

	if r.ContentLength > s.cfg.MaxBlobSize {
		s.writeBodyTooLarge(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxBlobSize)

	result, err := s.svc.Upload(r.Context(), sha, fileName, r.Body, s.mediaSource(r))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeBodyTooLarge(w, r)
			return
		}
		s.writeServiceError(w, r, err)
		return
	}

	body := metadataResponse{Sha256: sha, SizeInBytes: result.SizeInBytes, ContentType: result.ContentType}
	if result.Created {
		w.Header().Set("Location", requestScheme(r)+"://"+requestHost(r)+"/"+sha)
		writeJSON(w, http.StatusCreated, body)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// ---- request helpers --------------------------------------------------------

// mediaSource returns a function that signs a fresh absolute URL letting the
// media service fetch a blob's raw bytes. The URL follows the same external
// scheme and host rules as other externally visible URLs.
func (s *Server) mediaSource(r *http.Request) media.SourceFunc {
	scheme := requestScheme(r)
	host := requestHost(r)
	return func(sha string) media.Source {
		path := "/" + sha + "/raw"
		expires := time.Now().Add(mediaSourceLifetime).Unix()
		query := url.Values{}
		query.Set("sign", sign.Sign(s.cfg.SignatureKey, http.MethodGet, path, expires))
		query.Set("expires", strconv.FormatInt(expires, 10))
		return media.Source(scheme + "://" + host + path + "?" + query.Encode())
	}
}

// verify checks the request's URL signature after path parameters have passed validation.
func (s *Server) verify(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	rawExpires, present := q["expires"]
	if !present {
		writeInvalidSignature(w, r)
		return false
	}
	expires, err := strconv.ParseInt(rawExpires[0], 10, 64)
	if err != nil {
		invalidParam(w, r, "expires")
		return false
	}
	if !s.signer.Verify(r.Method, r.URL.Path, q.Get("sign"), expires) {
		writeInvalidSignature(w, r)
		return false
	}
	return true
}

func isSha256(v string) bool {
	if len(v) != 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validProperty enforces 1..255 UTF-16 code units and rejects control or
// invisible formatting characters ("single line text").
func validProperty(v string) bool {
	units := 0
	for _, r := range v {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	if units < 1 || units > 255 {
		return false
	}
	return isCommonSingleLineText(v)
}

func validFileName(v string) bool {
	if v == "" || strings.TrimSpace(v) == "" {
		return false
	}
	if strings.ContainsAny(v, "/\\") {
		return false
	}
	return isCommonSingleLineText(v)
}

func isCommonSingleLineText(v string) bool {
	for _, r := range v {
		if r == unicode.ReplacementChar {
			return false
		}
		if r <= 0x1F || (r >= 0x7F && r <= 0x9F) {
			return false
		}
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) ||
			r == 0x200E || r == 0x200F || r == 0x061C || r == 0x200B || r == 0xFEFF || r == 0x00AD {
			return false
		}
		if r >= 0xFDD0 && r <= 0xFDEF {
			return false
		}
		if (r & 0xFFFE) == 0xFFFE {
			return false
		}
	}
	return true
}

// ifNoneMatch implements weak comparison against a comma separated entity-tag list.
func ifNoneMatch(r *http.Request, etag string) bool {
	for _, header := range r.Header.Values("If-None-Match") {
		for _, candidate := range splitETagList(header) {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" {
				return true
			}
			candidate = strings.TrimPrefix(candidate, "W/")
			if candidate == etag {
				return true
			}
		}
	}
	return false
}

func splitETagList(header string) []string {
	var out []string
	start := 0
	inQuotes := false
	for i := 0; i < len(header); i++ {
		switch header[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				out = append(out, header[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, header[start:])
	return out
}

func quote(v string) string { return "\"" + v + "\"" }

func requestScheme(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		return strings.TrimSpace(strings.Split(v, ",")[0])
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func requestHost(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-Host"); v != "" {
		return strings.TrimSpace(strings.Split(v, ",")[0])
	}
	return r.Host
}

// ---- response helpers -------------------------------------------------------

type metadataResponse struct {
	Sha256      string `json:"sha256"`
	SizeInBytes int64  `json:"sizeInBytes"`
	ContentType string `json:"contentType"`
}

type computedResponse struct {
	Sha256   string `json:"sha256"`
	Property string `json:"property"`
	Value    string `json:"value"`
}

type problem struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Errors any    `json:"errors,omitempty"`

	messageKey  string
	messageArgs []any
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeProblem(w http.ResponseWriter, r *http.Request, p problem) {
	lang := i18n.Negotiate(r.Header.Get("Accept-Language"))
	if p.Title == "" {
		p.Title = i18n.T(lang, "http.status."+strconv.Itoa(p.Status))
	}
	if p.messageKey != "" {
		p.Detail = i18n.T(lang, p.messageKey, p.messageArgs...)
	}
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

func invalidParam(w http.ResponseWriter, r *http.Request, name string) {
	writeProblem(w, r, problem{
		Type:        "/errors/invalid-param",
		Status:      http.StatusBadRequest,
		messageKey:  "error.request.param_invalid",
		messageArgs: []any{name},
		Errors:      map[string]string{"paramName": name},
	})
}

func writeInvalidSignature(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, problem{
		Type:       "/errors/invalid-signature",
		Status:     http.StatusForbidden,
		messageKey: "error.request.invalid_signature",
	})
}

func (s *Server) writeBodyTooLarge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	writeProblem(w, r, problem{
		Type:       "/errors/request-body-too-large",
		Status:     http.StatusRequestEntityTooLarge,
		messageKey: "error.request.body_too_large",
	})
}

// writeServiceError maps blob.Error into RFC 9457 problem details.
func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	var be *blob.Error
	if errors.As(err, &be) {
		writeProblem(w, r, problem{
			Type:        "/errors/" + kebabCase(be.Code),
			Status:      be.Status,
			messageKey:  be.MessageKey,
			messageArgs: be.MessageArgs,
			Errors:      be.Payload,
		})
		if be.Status >= 500 {
			s.logger.Warn("request failed", "status", be.Status, "code", be.Code, "message_key", be.MessageKey, "path", r.URL.Path)
		}
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		writeProblem(w, r, problem{Type: "/errors/timeout-error", Status: http.StatusServiceUnavailable, messageKey: "error.timeout"})
		return
	}
	s.logger.Error("request failed", "error", err, "path", r.URL.Path)
	writeProblem(w, r, problem{Type: "/errors/internal", Status: http.StatusInternalServerError, messageKey: "error.internal"})
}

func kebabCase(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
