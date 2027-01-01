package web

import (
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
	"github.com/sw68uk/jmap-sorter/internal/suggest"
)

const (
	sessionCookieName = "jmap_sorter_session"
	cspHeaderValue    = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'"
	maxBodyBytes      = 1 << 20 // 1 MiB
)

//go:embed static/*
var staticFS embed.FS

type Server struct {
	auth         *auth.Manager
	store        *store.Store
	sorter       *sorter.Sorter
	suggest      *suggest.Manager
	dataDir      string
	masterKey    []byte
	baseCfg      config.Config
	assets       fs.FS
	mux          *http.ServeMux
	mu           sync.RWMutex
	appCfg       store.AppConfig
	step1Done    bool
	allowedCache []string
}

type ServerOptions struct {
	DataDir   string
	MasterKey []byte
	AppConfig store.AppConfig
	BaseCfg   config.Config
	Auth      *auth.Manager
	Store     *store.Store
	Sorter    *sorter.Sorter
}

func NewServerWithOptions(opts ServerOptions) (*Server, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	allowed := append([]string(nil), opts.AppConfig.AllowedTargets...)
	if !opts.AppConfig.Initialized && len(allowed) == 0 && len(opts.BaseCfg.AllowedTargets) > 0 {
		allowed = append([]string(nil), opts.BaseCfg.AllowedTargets...)
	}
	s := &Server{
		auth:         opts.Auth,
		store:        opts.Store,
		sorter:       opts.Sorter,
		suggest:      suggest.NewManager(suggest.DefaultTTL),
		dataDir:      opts.DataDir,
		masterKey:    opts.MasterKey,
		baseCfg:      opts.BaseCfg,
		appCfg:       opts.AppConfig,
		step1Done:    opts.AppConfig.Initialized && !opts.Auth.NeedsSetup(),
		allowedCache: allowed,
		assets:       sub,
		mux:          http.NewServeMux(),
	}
	s.routes()
	return s, nil
}

// NewServer builds a pre-initialized Server (kept concise for tests).
func NewServer(authMgr *auth.Manager, st *store.Store, sr *sorter.Sorter, allowedTargets []string) (*Server, error) {
	return NewServerWithOptions(ServerOptions{
		Auth:   authMgr,
		Store:  st,
		Sorter: sr,
		AppConfig: store.AppConfig{
			Initialized:    true,
			AllowedTargets: allowedTargets,
		},
		BaseCfg: config.Config{
			AllowedTargets: allowedTargets,
			BatchSize:      config.DefaultBatchSizeFallback,
			HistoryLimit:   config.DefaultHistoryLimit,
		},
	})
}

func (s *Server) Handler() http.Handler {
	return s.withSecurityHeaders(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /styles.css", s.serveStatic("styles.css", "text/css; charset=utf-8"))

	// Onboarding
	s.mux.HandleFunc("GET /onboarding", s.handleOnboardingPage)
	s.mux.HandleFunc("GET /onboarding.js", s.serveStatic("onboarding.js", "text/javascript; charset=utf-8"))
	s.mux.HandleFunc("GET /api/onboarding/state", s.handleOnboardingState)
	s.mux.HandleFunc("POST /api/onboarding/credentials", s.requireSameOrigin(s.handleOnboardingCredentials))
	s.mux.HandleFunc("POST /api/onboarding/complete", s.requireSessionAPI(s.requireSameOrigin(s.handleOnboardingComplete)))

	// Auth
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("GET /login.js", s.serveStatic("login.js", "text/javascript; charset=utf-8"))
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)

	// Shared setup discovery / permission probe (requires authenticated session)
	s.mux.HandleFunc("POST /api/setup/discover", s.requireSessionAPI(s.requireSameOrigin(s.handleSetupDiscover)))
	s.mux.HandleFunc("POST /api/setup/verify", s.requireSessionAPI(s.requireSameOrigin(s.handleSetupVerify)))

	// Main dashboard
	s.mux.HandleFunc("GET /{$}", s.handleIndexPage)
	s.mux.HandleFunc("GET /app.js", s.requireSessionAsset("app.js", "text/javascript; charset=utf-8"))
	s.mux.HandleFunc("GET /suggestions.js", s.requireSessionAsset("suggestions.js", "text/javascript; charset=utf-8"))

	// Settings
	s.mux.HandleFunc("GET /settings", s.handleSettingsPage)
	s.mux.HandleFunc("GET /settings.js", s.requireSessionAsset("settings.js", "text/javascript; charset=utf-8"))
	s.mux.HandleFunc("GET /api/settings", s.requireSessionAPI(s.handleGetSettings))
	s.mux.HandleFunc("PUT /api/settings", s.requireSessionAPI(s.requireSameOrigin(s.handlePutSettings)))
	s.mux.HandleFunc("PUT /api/settings/credentials", s.requireSessionAPI(s.requireSameOrigin(s.handlePutCredentials)))

	// Runtime APIs
	s.mux.HandleFunc("GET /api/status", s.requireSessionAPI(s.handleGetStatus))
	s.mux.HandleFunc("POST /api/monitor", s.requireSessionAPI(s.requireSameOrigin(s.handleSetMonitor)))
	s.mux.HandleFunc("POST /api/mailboxes/refresh", s.requireSessionAPI(s.requireSameOrigin(s.handleRefreshMailboxes)))
	s.mux.HandleFunc("POST /api/mailboxes/create-shared", s.requireSessionAPI(s.requireSameOrigin(s.handleCreateSharedMailbox)))
	s.mux.HandleFunc("GET /api/rules", s.requireSessionAPI(s.handleGetRules))
	s.mux.HandleFunc("PUT /api/rules", s.requireSessionAPI(s.requireSameOrigin(s.handlePutRules)))
	s.mux.HandleFunc("POST /api/scan", s.requireSessionAPI(s.requireSameOrigin(s.handleTriggerScan)))
	s.mux.HandleFunc("GET /api/history", s.requireSessionAPI(s.handleGetHistory))

	// Rule suggestions (in-memory TTL session, never persisted)
	s.mux.HandleFunc("POST /api/suggestions/session", s.requireSessionAPI(s.requireSameOrigin(s.handleSuggestionSession)))
	s.mux.HandleFunc("POST /api/suggestions/query", s.requireSessionAPI(s.requireSameOrigin(s.handleSuggestionQuery)))
	s.mux.HandleFunc("POST /api/suggestions/preview", s.requireSessionAPI(s.requireSameOrigin(s.handleSuggestionPreview)))
	s.mux.HandleFunc("POST /api/suggestions/save", s.requireSessionAPI(s.requireSameOrigin(s.handleSuggestionSave)))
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

func (s *Server) isInitialized() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.appCfg.Initialized
}

func (s *Server) getAllowedTargets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.allowedCache...)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "initialized": s.isInitialized()})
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

func (s *Server) needsOnboarding() bool {
	return !s.isInitialized() || s.auth.NeedsSetup()
}

func (s *Server) handleOnboardingPage(w http.ResponseWriter, r *http.Request) {
	if !s.needsOnboarding() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.serveStatic("onboarding.html", "text/html; charset=utf-8")(w, r)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.needsOnboarding() {
		http.Redirect(w, r, "/onboarding", http.StatusFound)
		return
	}
	if _, ok := s.currentSessionUser(r); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.serveStatic("login.html", "text/html; charset=utf-8")(w, r)
}

func (s *Server) handleIndexPage(w http.ResponseWriter, r *http.Request) {
	if s.needsOnboarding() {
		http.Redirect(w, r, "/onboarding", http.StatusFound)
		return
	}
	if _, ok := s.currentSessionUser(r); !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	s.serveStatic("index.html", "text/html; charset=utf-8")(w, r)
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	if s.needsOnboarding() {
		http.Redirect(w, r, "/onboarding", http.StatusFound)
		return
	}
	if _, ok := s.currentSessionUser(r); !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	s.serveStatic("settings.html", "text/html; charset=utf-8")(w, r)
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

	s.setSessionCookie(w, r, token)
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
	s.mu.RLock()
	acctName := s.appCfg.JMAPAccountName
	acctID := s.appCfg.JMAPAccountID
	initialized := s.appCfg.Initialized
	s.mu.RUnlock()

	writeJSON(w, http.StatusOK, struct {
		Username        string `json:"username"`
		Initialized     bool   `json:"initialized"`
		SelectedAccount string `json:"selectedAccount"`
		sorter.Status
	}{
		Username:        user,
		Initialized:     initialized,
		SelectedAccount: firstNonEmpty(acctName, acctID),
		Status:          s.sorter.Status(),
	})
}

func (s *Server) handleSetMonitor(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "尚未完成初始化配置"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Enabled {
		if err := s.sorter.StartMonitor(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	} else {
		s.sorter.StopMonitor()
	}

	if err := s.persistMonitorFlag(req.Enabled); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "监控状态已切换，但持久化 config.json 失败: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"monitoringEnabled": s.sorter.IsMonitoring(),
	})
}

func (s *Server) persistMonitorFlag(enabled bool) error {
	s.mu.Lock()
	s.appCfg.MonitoringEnabled = enabled
	cfgCopy := s.appCfg
	dataDir := s.dataDir
	s.mu.Unlock()
	if dataDir != "" {
		return store.SaveAppConfig(dataDir, cfgCopy)
	}
	return nil
}

func (s *Server) handleGetRules(w http.ResponseWriter, _ *http.Request) {
	rev, list, groupOrder := s.store.GetRuleSet()
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":          rev,
		"rules":             list,
		"groupOrder":        groupOrder,
		"allowedTargets":    s.getAllowedTargets(),
		"monitoringEnabled": s.sorter.IsMonitoring(),
	})
}

func validateWritableRecursive(list []rules.Rule, writable []string) string {
	for _, rule := range list {
		if rule.Action != rules.ActionSkip {
			if rule.Target != rules.ArchiveRoot && !slices.Contains(writable, rule.Target) {
				return rule.Target
			}
		}
		if len(rule.Children) > 0 {
			if bad := validateWritableRecursive(rule.Children, writable); bad != "" {
				return bad
			}
		}
	}
	return ""
}

func (s *Server) handlePutRules(w http.ResponseWriter, r *http.Request) {
	if s.sorter.IsMonitoring() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": sorter.ErrMonitorRunning.Error()})
		return
	}

	var req struct {
		Rules      []rules.Rule `json:"rules"`
		GroupOrder []string     `json:"groupOrder"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Rules == nil {
		req.Rules = []rules.Rule{}
	}

	normalized, err := rules.NormalizeAndValidateAll(req.Rules, s.getAllowedTargets())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if s.sorter.MailboxesSynced() {
		writable := s.sorter.WritableFolders()
		if bad := validateWritableRecursive(normalized, writable); bad != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "目标文件夹 " + bad + " 不存在或缺少 mayAddItems 写入权限，请先在页面下方创建并共享该目录",
			})
			return
		}
	}

	var (
		rev     int64
		changed bool
	)
	if req.GroupOrder != nil {
		rev, changed, err = s.store.SaveRuleSet(normalized, req.GroupOrder)
	} else {
		rev, changed, err = s.store.SaveRules(normalized)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save rules"})
		return
	}
	if changed {
		s.sorter.NotifyRulesChanged()
	}

	_, _, savedOrder := s.store.GetRuleSet()
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":          rev,
		"changed":           changed,
		"rules":             normalized,
		"groupOrder":        savedOrder,
		"monitoringEnabled": s.sorter.IsMonitoring(),
		"enabledRuleCount":  s.sorter.EnabledRuleCount(),
	})
}

func (s *Server) handleTriggerScan(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": sorter.ErrNotConfigured.Error()})
		return
	}
	if s.sorter.EnabledRuleCount() == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": sorter.ErrNoEnabledRules.Error()})
		return
	}

	var req struct {
		Mode       string `json:"mode"`
		DryRun     bool   `json:"dryRun"`
		SourcePath string `json:"sourcePath"`
		Recursive  *bool  `json:"recursive"`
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
	recursive := true
	if req.Recursive != nil {
		recursive = *req.Recursive
	}
	if mode == sorter.ModeReorganize && sourcePath != "" && sourcePath != "Archive" {
		if _, err := rules.ValidateTarget(sourcePath, nil); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid reorganize scope: " + err.Error()})
			return
		}
	}
	if mode != sorter.ModeReorganize {
		sourcePath = ""
		recursive = false
	}

	started := s.sorter.TriggerWithOptions(mode, req.DryRun, sourcePath, recursive)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted":   true,
		"started":    started,
		"mode":       mode,
		"dryRun":     req.DryRun,
		"sourcePath": sourcePath,
		"recursive":  recursive,
	})
}

func (s *Server) handleRefreshMailboxes(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": sorter.ErrNotConfigured.Error()})
		return
	}
	if err := s.sorter.RefreshMailboxes(r.Context()); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "刷新目录失败: " + err.Error()})
		return
	}
	st := s.sorter.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      true,
		"writableFolders":         st.WritableFolders,
		"folderDetails":           st.FolderDetails,
		"archiveFolders":          st.ArchiveFolders,
		"archiveSharedRestricted": st.ArchiveSharedRestricted,
	})
}

func (s *Server) handleCreateSharedMailbox(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": sorter.ErrNotConfigured.Error()})
		return
	}

	var req struct {
		OwnerAPIKey       string `json:"ownerApiKey"`
		TargetPath        string `json:"targetPath"`
		ShareePrincipalID string `json:"shareePrincipalId"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	// Normalize relative path (allow omitting Archive/) and validate against traversal & ALLOWED_TARGETS.
	normRule, err := rules.NormalizeAndValidate(rules.Rule{
		MatchMode: rules.MatchDomainAndSubdomains,
		Pattern:   "example.com",
		Target:    req.TargetPath,
	}, s.getAllowedTargets())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if normRule.Target == rules.ArchiveRoot {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "must specify a subfolder under 'Archive/'"})
		return
	}

	s.mu.RLock()
	sessionURL := s.appCfg.JMAPSessionURL
	ownerAccountID := s.appCfg.JMAPAccountID
	s.mu.RUnlock()

	if !s.sorter.MailboxesSynced() {
		_ = s.sorter.RefreshMailboxes(r.Context())
	}
	servicePrincipalID := s.sorter.Status().ServicePrincipalID

	res, err := jmap.CreateAndShareArchivePath(
		r.Context(),
		sessionURL,
		req.OwnerAPIKey,
		ownerAccountID,
		servicePrincipalID,
		normRule.Target,
		req.ShareePrincipalID,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if err := s.sorter.RefreshMailboxes(r.Context()); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "目录已创建并共享，但刷新服务账号目录列表失败: " + err.Error()})
		return
	}

	st := s.sorter.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"result":            res,
		"writableFolders":   st.WritableFolders,
		"folderDetails":     st.FolderDetails,
		"archiveFolders":    st.ArchiveFolders,
	})
}

func (s *Server) handleGetHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": s.store.GetHistory(),
	})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.auth.CookieSecure() || r.TLS != nil,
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
	return dec.Decode(dst)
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

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// BuildRuntimeConfig merges base environment config with persisted AppConfig (decrypting secrets via masterKey).
func BuildRuntimeConfig(base config.Config, app store.AppConfig, masterKey []byte) (config.Config, *jmap.Client, error) {
	cfg := base
	cfg.JMAPSessionURL = app.JMAPSessionURL
	cfg.JMAPAccountID = app.JMAPAccountID
	cfg.JMAPUsername = app.JMAPUsername
	cfg.JMAPEventSource = app.JMAPEventSource
	cfg.BatchPause = max(0, base.BatchPause)
	cfg.DryRun = app.DryRun
	cfg.AllowedTargets = append([]string(nil), app.AllowedTargets...)

	if app.ScanInterval != "" {
		d, err := configParseDurationPositive(app.ScanInterval)
		if err == nil {
			cfg.ScanInterval = d
		}
	}
	if app.EventSourceDebounce != "" {
		d, err := configParseDurationNonNeg(app.EventSourceDebounce)
		if err == nil {
			cfg.EventSourceDebounce = d
		}
	}
	if app.BatchSizeConfigured && app.BatchSize > 0 {
		cfg.BatchSize = app.BatchSize
		cfg.BatchSizeConfigured = true
	} else {
		cfg.BatchSize = config.DefaultBatchSizeFallback
		cfg.BatchSizeConfigured = false
	}
	if app.BatchPauseMs >= 0 {
		cfg.BatchPause = parseMillis(app.BatchPauseMs)
	}

	if app.EncryptedAPIKey != "" {
		plain, err := store.DecryptSecret(masterKey, app.EncryptedAPIKey)
		if err != nil {
			return config.Config{}, nil, err
		}
		cfg.JMAPBearerToken = plain
	}
	if app.EncryptedAppPass != "" {
		plain, err := store.DecryptSecret(masterKey, app.EncryptedAppPass)
		if err != nil {
			return config.Config{}, nil, err
		}
		cfg.JMAPAppPassword = plain
	}

	if !cfg.HasJMAP() {
		return cfg, nil, nil
	}
	client := jmap.NewClient(cfg.JMAPSessionURL, cfg.JMAPAccountID, jmap.AuthOptions{
		BearerToken: cfg.JMAPBearerToken,
		Username:    cfg.JMAPUsername,
		AppPassword: cfg.JMAPAppPassword,
	})
	return cfg, client, nil
}
