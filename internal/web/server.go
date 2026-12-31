package web

import (
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

const (
	sessionCookieName = "jmap_sorter_session"
	cspHeaderValue    = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'"
	maxBodyBytes      = 1 << 20 // 1 MiB
)

//go:embed static/*
var staticFS embed.FS

type Server struct {
	auth           *auth.Manager
	store          *store.Store
	sorter         *sorter.Sorter
	allowedTargets []string
	assets         fs.FS
	mux            *http.ServeMux
}

func NewServer(authMgr *auth.Manager, st *store.Store, sr *sorter.Sorter, allowedTargets []string) (*Server, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		auth:           authMgr,
		store:          st,
		sorter:         sr,
		allowedTargets: allowedTargets,
		assets:         sub,
		mux:            http.NewServeMux(),
	}
	s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler {
	return s.withSecurityHeaders(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("GET /login.js", s.serveStatic("login.js", "text/javascript; charset=utf-8"))
	s.mux.HandleFunc("GET /styles.css", s.serveStatic("styles.css", "text/css; charset=utf-8"))
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)

	s.mux.HandleFunc("GET /{$}", s.handleIndexPage)
	s.mux.HandleFunc("GET /app.js", s.requireSessionAsset("app.js", "text/javascript; charset=utf-8"))

	s.mux.HandleFunc("GET /api/status", s.requireSessionAPI(s.handleGetStatus))
	s.mux.HandleFunc("GET /api/rules", s.requireSessionAPI(s.handleGetRules))
	s.mux.HandleFunc("PUT /api/rules", s.requireSessionAPI(s.requireSameOrigin(s.handlePutRules)))
	s.mux.HandleFunc("POST /api/scan", s.requireSessionAPI(s.requireSameOrigin(s.handleTriggerScan)))
	s.mux.HandleFunc("GET /api/history", s.requireSessionAPI(s.handleGetHistory))
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", cspHeaderValue)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) serveStatic(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(s.assets, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	}
}

func (s *Server) requireSessionAsset(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.currentSessionUser(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		s.serveStatic(name, contentType)(w, r)
	}
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSessionUser(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.serveStatic("login.html", "text/html; charset=utf-8")(w, r)
}

func (s *Server) handleIndexPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSessionUser(r); !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	s.serveStatic("index.html", "text/html; charset=utf-8")(w, r)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !checkSameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request blocked"})
		return
	}

	clientIP := remoteIP(r)
	if !s.auth.AllowLogin(clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed login attempts, please wait a minute"})
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if !s.auth.Verify(req.Username, req.Password) {
		s.auth.RecordLoginFailure(clientIP)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid username or password"})
		return
	}

	s.auth.ClearLoginFailures(clientIP)
	token, err := s.auth.CreateSession(s.auth.Username())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create session"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.auth.CookieSecure() || r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": s.auth.Username()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !checkSameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request blocked"})
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		s.auth.RevokeSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.auth.CookieSecure() || r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetStatus(w http.ResponseWriter, r *http.Request) {
	user, _ := s.currentSessionUser(r)
	writeJSON(w, http.StatusOK, struct {
		Username string `json:"username"`
		sorter.Status
	}{
		Username: user,
		Status:   s.sorter.Status(),
	})
}

func (s *Server) handleGetRules(w http.ResponseWriter, _ *http.Request) {
	rev, list := s.store.GetRules()
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":       rev,
		"rules":          list,
		"allowedTargets": s.allowedTargets,
	})
}

func (s *Server) handlePutRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules []rules.Rule `json:"rules"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Rules == nil {
		req.Rules = []rules.Rule{}
	}

	normalized, err := rules.NormalizeAndValidateAll(req.Rules, s.allowedTargets)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	rev, changed, err := s.store.SaveRules(normalized)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save rules"})
		return
	}
	if changed {
		s.sorter.NotifyRulesChanged()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"revision":  rev,
		"changed":   changed,
		"rules":     normalized,
		"restarted": changed,
	})
}

func (s *Server) handleTriggerScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode       string `json:"mode"`
		DryRun     bool   `json:"dryRun"`
		SourcePath string `json:"sourcePath"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
	}
	mode := sorter.ModeAuto
	switch req.Mode {
	case "", sorter.ModeAuto:
		mode = sorter.ModeAuto
	case sorter.ModeFull:
		mode = sorter.ModeFull
	case sorter.ModeReorganize:
		mode = sorter.ModeReorganize
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported scan mode"})
		return
	}

	sourcePath := strings.TrimSpace(req.SourcePath)
	if mode == sorter.ModeReorganize && sourcePath != "" && sourcePath != "Archive" {
		if _, err := rules.ValidateTarget(sourcePath, nil); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid reorganize scope: " + err.Error()})
			return
		}
	}
	if mode != sorter.ModeReorganize {
		sourcePath = ""
	}

	started := s.sorter.TriggerWithScope(mode, req.DryRun, sourcePath)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted":   true,
		"started":    started,
		"mode":       mode,
		"dryRun":     req.DryRun,
		"sourcePath": sourcePath,
	})
}

func (s *Server) handleGetHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": s.store.GetHistory(),
	})
}

func (s *Server) requireSessionAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.currentSessionUser(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) requireSameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !checkSameOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request blocked"})
			return
		}
		next(w, r)
	}
}

func (s *Server) currentSessionUser(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	return s.auth.ValidateSession(c.Value)
}

func checkSameOrigin(r *http.Request) bool {
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
		return true
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

func decodeJSONBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
