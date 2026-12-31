// Package httpapi wires the content service's HTTP contract around blob.Service.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hiromuraki.dev/content-service/i18n"
	"hiromuraki.dev/content-service/internal/auth"
	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/namespace"
	"hiromuraki.dev/content-service/internal/repo"
)

// Server is the HTTP front end.
type Server struct {
	cfg     config.Config
	svc     *blob.Service
	tokens  *auth.Store
	logger  *slog.Logger
	allowed map[string]struct{}
}

// New returns a Server with immutable routing configuration.
func New(cfg config.Config, svc *blob.Service, tokens *auth.Store, logger *slog.Logger) *Server {
	s := &Server{
		cfg:     cfg,
		svc:     svc,
		tokens:  tokens,
		logger:  logger,
		allowed: make(map[string]struct{}, len(cfg.AllowedOrigins)),
	}
	for _, origin := range cfg.AllowedOrigins {
		s.allowed[origin] = struct{}{}
	}
	return s
}

func (s *Server) writeMethodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	writeProblem(w, r, problem{Type: "/errors/method-not-allowed", Status: http.StatusMethodNotAllowed, messageKey: "error.request.method_not_allowed"})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	tokenID string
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
			rw.Header().Set("Access-Control-Expose-Headers", "ETag, Content-Length, Location")
		}
	}

	if (r.URL.Path == "/livez" || r.URL.Path == "/readyz") && r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.writeMethodNotAllowed(rw, r, "GET, HEAD")
		return
	}

	s.route(rw, r)
}

func setSecurityHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store")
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
		"token_id", w.tokenID,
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
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match, Range")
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

func bearerToken(header string) (string, bool) {
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	value = strings.Trim(value, " \t")
	if value == "" || strings.ContainsFunc(value, unicode.IsSpace) {
		return "", false
	}
	return value, true
}

func writeUnauthorized(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeProblem(w, r, problem{
		Type:       "/errors/unauthorized",
		Status:     http.StatusUnauthorized,
		messageKey: "error.auth.unauthorized",
	})
}

func writeForbidden(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, problem{
		Type:       "/errors/forbidden",
		Status:     http.StatusForbidden,
		messageKey: "error.auth.forbidden",
	})
}

func (s *Server) route(w *statusRecorder, r *http.Request) {
	switch r.URL.Path {
	case "/livez":
		w.WriteHeader(200)
		return
	case "/readyz":
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := s.svc.Ready(ctx); err != nil {
			writeProblem(w, r, problem{Status: 503, messageKey: "error.service.not_ready"})
			return
		}
		w.WriteHeader(200)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	thumbnail := len(parts) == 5 && parts[3] == "thumbnail"
	if parts[0] != "n" || (len(parts) != 3 && !thumbnail) {
		writeProblem(w, r, problem{Status: 404, messageKey: "error.request.route_not_found"})
		return
	}
	ns, ok := namespace.Parse(parts[1])
	if !ok {
		invalidParam(w, r, "namespace")
		return
	}
	sha := parts[2]
	if !isSha256(sha) {
		invalidParam(w, r, "sha256")
		return
	}
	if thumbnail && r.Method != "GET" {
		s.writeMethodNotAllowed(w, r, "GET")
		return
	}
	action := auth.ActionRead
	switch r.Method {
	case "PUT":
		action = auth.ActionPut
	case "GET", "HEAD":
	default:
		s.writeMethodNotAllowed(w, r, "GET, HEAD, PUT")
		return
	}
	value, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		writeUnauthorized(w, r)
		return
	}
	token := s.tokens.Authenticate(value)
	if token == nil {
		writeUnauthorized(w, r)
		return
	}
	w.tokenID = token.ID
	if !token.Allows(ns, action) {
		writeForbidden(w, r)
		return
	}
	var spec *blob.ThumbnailSpec
	if thumbnail {
		parsed, valid := blob.ParseThumbnailSpec(parts[4])
		if !valid {
			invalidParam(w, r, "spec")
			return
		}
		spec = &parsed
	}
	s.serveResource(w, r, ns, sha, spec)
}

func (s *Server) serveResource(w http.ResponseWriter, r *http.Request, ns namespace.Name, sha string, spec *blob.ThumbnailSpec) {
	ctx := r.Context()
	switch r.Method {
	case "HEAD":
		md, err := s.svc.Head(ctx, ns, sha)
		if err != nil {
			s.writeServiceError(w, r, err)
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(md.Size, 10))
		w.Header().Set("Content-Type", md.Type)
		w.Header().Set("ETag", strconv.Quote(sha))
		w.WriteHeader(200)
	case "PUT":
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || q.Has("fileName") && (len(q["fileName"]) != 1 || !validFileName(q.Get("fileName"))) {
			invalidParam(w, r, "fileName")
			return
		}
		if r.ContentLength > s.cfg.MaxBlobSize {
			s.writeBodyTooLarge(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxBlobSize)
		created, err := s.svc.Upload(ctx, ns, sha, q.Get("fileName"), r.Body)
		if err != nil {
			s.writeServiceError(w, r, err)
			return
		}
		if created {
			w.WriteHeader(201)
		} else {
			w.WriteHeader(204)
		}
	case "GET":
		var location string
		var err error
		if spec != nil {
			location, err = s.svc.Thumbnail(ctx, ns, sha, *spec)
		} else {
			location, err = s.svc.Download(ctx, ns, sha)
		}
		if err != nil {
			s.writeServiceError(w, r, err)
			return
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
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

type problem struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Errors any    `json:"errors,omitempty"`

	messageKey  string
	messageArgs []any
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

func (s *Server) writeBodyTooLarge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	writeProblem(w, r, problem{
		Type:       "/errors/request-body-too-large",
		Status:     http.StatusRequestEntityTooLarge,
		messageKey: "error.request.body_too_large",
	})
}

func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		s.writeBodyTooLarge(w, r)
	case errors.Is(err, repo.ErrMissing), errors.Is(err, media.ErrNotFound):
		writeProblem(w, r, problem{Status: 404, messageKey: "error.blob.not_found"})
	case errors.Is(err, blob.ErrMismatch):
		writeProblem(w, r, problem{Status: 422, messageKey: "error.blob.bad_file"})
	case errors.Is(err, media.ErrUnprocessable):
		writeProblem(w, r, problem{Status: 422, messageKey: "error.blob.thumbnail_unavailable"})
	default:
		s.logger.Warn("request failed", "path", r.URL.Path, "error", err)
		writeProblem(w, r, problem{Status: 503, messageKey: "error.service.not_ready"})
	}
}
