// Package server is the HTTP API and the web UI.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/OpsKiln/promdraft/internal/auth"
	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/publish"
	"github.com/OpsKiln/promdraft/internal/settings"
	"github.com/OpsKiln/promdraft/internal/store"
)

// Server holds everything that a request needs.
type Server struct {
	cfg    *settings.Settings
	dir    *promcfg.Dir
	store  *store.Store
	prom   *publish.Prometheus
	valid  promcfg.Validator
	redact promcfg.Redactor
	ui     fs.FS
	log    *slog.Logger

	version, library string

	// mu makes draft changes and publishing happen one at a time.
	mu sync.Mutex

	setupMu    sync.Mutex
	setupToken string

	perUser, perIP *auth.Limiter

	queries chan struct{} // Limits how many queries run at the same time.
}

// New prepares the server.
func New(cfg *settings.Settings, dir *promcfg.Dir, st *store.Store, ui fs.FS, version string, log *slog.Logger) (*Server, error) {
	key, err := st.Key("redact_key")
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, dir: dir, store: st, prom: publish.NewPrometheus(cfg), ui: ui, log: log, version: version,
		valid:   promcfg.Validator{ExperimentalPromQL: cfg.ExperimentalPromQL},
		redact:  promcfg.Redactor{Key: key},
		queries: make(chan struct{}, 4),
		perUser: auth.NewLimiter(15 * time.Minute), perIP: auth.NewLimiter(15 * time.Minute)}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "github.com/prometheus/prometheus" {
				s.library = libraryVersion(d.Version)
			}
		}
	}
	n, err := st.CountUsers()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		s.setupToken = auth.Token()[:32]
		log.Info("no accounts yet: open the web page and use this one-time setup token", "setup_token", s.setupToken)
	}
	return s, nil
}

// libraryVersion turns the module version v0.317.0 into the release 3.17.0.
func libraryVersion(v string) string {
	p := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	if len(p) != 3 || p[0] != "0" || len(p[1]) != 3 {
		return v
	}
	return p[1][:1] + "." + strings.TrimPrefix(p[1][1:], "0") + "." + p[2]
}

type apiError struct {
	status int
	msg    string
	issues []promcfg.Issue
}

func (e *apiError) Error() string { return e.msg }

func fail(status int, msg string) error { return &apiError{status: status, msg: msg} }

func bad(msg string) error { return fail(http.StatusBadRequest, msg) }

type request struct {
	*http.Request
	user *store.User
	ip   string
	w    http.ResponseWriter
}

func (r *request) decode(v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return fail(http.StatusRequestEntityTooLarge, "the request is too large")
		}
		return bad("the request is not valid JSON")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return bad("the request is not valid JSON")
	}
	return nil
}

type handler func(*request) (any, error)

var rank = map[string]int{"": 0, "viewer": 1, "editor": 2, "admin": 3}

// Handler builds the routes.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	route := func(pattern, role string, h handler) { api.Handle(pattern, s.wrap(role, h)) }

	route("GET /api/session", "", s.getSession)
	route("POST /api/setup", "", s.setup)
	route("POST /api/login", "", s.login)
	route("POST /api/logout", "viewer", s.logout)
	route("POST /api/password", "viewer", s.changePassword)

	route("GET /api/overview", "viewer", s.overview)
	route("GET /api/files", "viewer", s.listFiles)
	route("GET /api/file", "viewer", s.getFile)
	route("GET /api/jobs", "viewer", s.listJobs)
	route("GET /api/rules", "viewer", s.listRules)
	route("GET /api/review", "viewer", s.review)
	route("GET /api/revisions", "viewer", s.revisions)
	route("GET /api/revision", "viewer", s.revisionDiff)

	route("PUT /api/file", "editor", s.putFile)
	route("DELETE /api/file", "editor", s.deleteFile)
	route("PUT /api/job", "editor", s.putJob)
	route("DELETE /api/job", "editor", s.deleteJob)
	route("PUT /api/rule", "editor", s.putRule)
	route("DELETE /api/rule", "editor", s.deleteRule)
	route("POST /api/rule/scope", "editor", s.scopeRule)
	route("POST /api/rule/split", "editor", s.splitRule)
	route("GET /api/metrics", "editor", s.metrics)
	route("POST /api/query", "editor", s.query)
	route("POST /api/draft/discard", "editor", s.discard)
	route("POST /api/draft/rebase", "editor", s.rebase)
	route("POST /api/revision/restore", "editor", s.restore)

	route("POST /api/publish", "admin", s.publish)
	route("GET /api/users", "admin", s.users)
	route("POST /api/users", "admin", s.createUser)
	route("PUT /api/users", "admin", s.updateUser)
	route("DELETE /api/users", "admin", s.deleteUser)
	route("POST /api/users/password", "admin", s.resetPassword)
	route("GET /api/audit", "admin", s.audit)
	api.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})

	mux := http.NewServeMux()
	mux.Handle("/api/", http.NewCrossOriginProtection().Handler(api))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("/", s.static)
	return s.headers(mux)
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if s.https(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) wrap(role string, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if p := recover(); p != nil {
				s.log.Error("request failed", "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error, see the server log"})
			}
		}()
		out, err := s.serve(role, h, w, r)
		if err == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
		var e *apiError
		switch {
		case errors.As(err, &e):
		case errors.Is(err, store.ErrStale):
			e = &apiError{status: http.StatusConflict, msg: err.Error()}
		case errors.Is(err, store.ErrNotFound):
			e = &apiError{status: http.StatusNotFound, msg: err.Error()}
		case errors.Is(err, store.ErrLastAdmin):
			e = &apiError{status: http.StatusBadRequest, msg: err.Error()}
		default:
			s.log.Error("request failed", "path", r.URL.Path, "error", err)
			e = &apiError{status: http.StatusInternalServerError, msg: "internal error, see the server log"}
		}
		writeJSON(w, e.status, map[string]any{"error": e.msg, "issues": e.issues})
	})
}

func (s *Server) serve(role string, h handler, w http.ResponseWriter, r *http.Request) (any, error) {
	req := &request{Request: r, ip: s.clientIP(r), w: w}
	if r.Method != http.MethodGet {
		if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
			return nil, fail(http.StatusUnsupportedMediaType, "send application/json")
		}
		// JSON escapes can make a file longer than it is on disk.
		r.Body = http.MaxBytesReader(w, r.Body, 3*promcfg.MaxFileSize)
	}
	if c, err := r.Cookie(s.cookieName(r)); err == nil {
		u, err := s.store.SessionUser(auth.TokenHash(c.Value))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		req.user = u
	}
	if role != "" {
		switch {
		case req.user == nil:
			return nil, fail(http.StatusUnauthorized, "sign in first")
		case req.user.MustChange && r.URL.Path != "/api/password" && r.URL.Path != "/api/logout":
			return nil, fail(http.StatusForbidden, "change your password first")
		case rank[req.user.Role] < rank[role]:
			return nil, fail(http.StatusForbidden, "your role does not allow this")
		}
	}
	return h(req)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) trusted(r *http.Request) bool {
	a, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a.Addr().Unmap()) {
			return true
		}
	}
	return false
}

// clientIP uses X-Forwarded-For only when a trusted proxy sent it. The last
// address that is not a trusted proxy is the client.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.trusted(r) {
		return host
	}
	list := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
next:
	for i := len(list) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(list[i]))
		if err != nil {
			break
		}
		for _, p := range s.cfg.TrustedProxies {
			if p.Contains(a.Unmap()) {
				continue next
			}
		}
		return a.Unmap().String()
	}
	return host
}

func (s *Server) https(r *http.Request) bool {
	return r.TLS != nil || (s.trusted(r) && r.Header.Get("X-Forwarded-Proto") == "https")
}

func local(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && a.IsLoopback()
}

// cookieName uses the __Host- prefix over HTTPS. The browser then refuses the
// cookie when another site or a plain HTTP page tries to set it.
func (s *Server) cookieName(r *http.Request) string {
	if s.https(r) {
		return "__Host-promdraft"
	}
	return "promdraft"
}

func (s *Server) setCookie(r *request, value string, age int) {
	http.SetCookie(r.w, &http.Cookie{Name: s.cookieName(r.Request), Value: value, Path: "/", MaxAge: age,
		HttpOnly: true, Secure: s.https(r.Request), SameSite: http.SameSiteStrictMode})
}

func (s *Server) audited(r *request, username, action, detail string) {
	if len(detail) > 500 {
		detail = detail[:500]
	}
	if err := s.store.Log(username, r.ip, action, strings.ToValidUTF8(detail, "")); err != nil {
		s.log.Error("audit log", "error", err)
	}
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name != "" && name != "index.html" {
		if f, err := fs.Stat(s.ui, name); err == nil && !f.IsDir() {
			if strings.HasPrefix(name, "app-") { // The name holds a hash of the content.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			http.ServeFileFS(w, r, s.ui, name)
			return
		}
		if strings.Contains(name, ".") {
			http.NotFound(w, r)
			return
		}
	}
	page, err := fs.ReadFile(s.ui, "index.html")
	if err != nil {
		http.Error(w, "The web UI is not built. Run: bun run build", http.StatusNotFound)
		return
	}
	b := make([]byte, 16)
	rand.Read(b)
	nonce := base64.StdEncoding.EncodeToString(b)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'nonce-"+nonce+
		"'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(bytes.ReplaceAll(page, []byte("__NONCE__"), []byte(nonce)))
}

func (s *Server) matchSetup(token string) bool {
	return s.setupToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.setupToken)) == 1
}

// Recover reports a publish that a crash interrupted.
func (s *Server) Recover(context.Context) error {
	revs, err := s.store.Revisions(1)
	if err != nil || len(revs) == 0 || revs[0].Status != store.StatusPending {
		return err
	}
	s.log.Warn("the last publish was interrupted; review the files on disk", "revision", revs[0].ID)
	return s.store.FinishRevision(revs[0].ID, store.StatusFailed, "PromDraft stopped while it wrote the files. Check the files on disk.", 0)
}
