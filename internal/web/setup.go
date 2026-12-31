package web

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

func (s *Server) handleOnboardingState(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	initialized := s.appCfg.Initialized
	step1Done := s.step1Done
	s.mu.RUnlock()

	if initialized && !s.auth.NeedsSetup() {
		writeJSON(w, http.StatusOK, map[string]any{"initialized": true})
		return
	}

	_, loggedIn := s.currentSessionUser(r)
	resp := map[string]any{
		"initialized": false,
		"jmapReady":   initialized,
		"step1Done":   step1Done && loggedIn,
		"username":    s.auth.Username(),
	}
	// Only expose generated bootstrap password BEFORE Step 1 completes!
	if !step1Done {
		if u, p, ok := s.auth.BootstrapCredentials(); ok {
			resp["username"] = u
			resp["password"] = p
			resp["generated"] = true
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOnboardingCredentials(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	initialized := s.appCfg.Initialized
	step1Done := s.step1Done
	s.mu.RUnlock()
	if (initialized && !s.auth.NeedsSetup()) || step1Done {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "管理员账号已初始化，请在系统设置中修改"})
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
	if err := s.auth.SetCredentialsOnboarding(req.Username, req.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	token, err := s.auth.CreateSession(s.auth.Username())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create session"})
		return
	}

	s.mu.Lock()
	s.step1Done = true
	s.mu.Unlock()

	s.setSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"username":    s.auth.Username(),
		"initialized": initialized,
	})
}

func (s *Server) handleSetupDiscover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL string `json:"baseUrl"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	res, err := jmap.DiscoverPublic(r.Context(), req.BaseURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSetupVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionURL string `json:"sessionUrl"`
		APIKey     string `json:"apiKey"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	sessionURL := strings.TrimSpace(req.SessionURL)
	apiKey := strings.TrimSpace(req.APIKey)

	if sessionURL == "" {
		s.mu.RLock()
		sessionURL = s.appCfg.JMAPSessionURL
		s.mu.RUnlock()
	}
	if apiKey == "" {
		s.mu.RLock()
		enc := s.appCfg.EncryptedAPIKey
		s.mu.RUnlock()
		if enc != "" {
			plain, err := store.DecryptSecret(s.masterKey, enc)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取已保存 API Key 失败"})
				return
			}
			apiKey = plain
		}
	}

	res, err := jmap.VerifyAPIKeyAndProbeAccounts(r.Context(), sessionURL, apiKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type settingsPayload struct {
	BaseURL             string   `json:"baseUrl"`
	SessionURL          string   `json:"sessionUrl"`
	APIKey              string   `json:"apiKey"`
	AccountID           string   `json:"accountId"`
	AccountName         string   `json:"accountName"`
	AllowedTargets      []string `json:"allowedTargets"`
	ScanInterval        string   `json:"scanInterval"`
	JMAPEventSource     bool     `json:"jmapEventSource"`
	EventSourceDebounce string   `json:"eventSourceDebounce"`
	BatchSize           *int     `json:"batchSize"`
	BatchPauseMs        int      `json:"batchPauseMs"`
	DryRun              bool     `json:"dryRun"`
}

func (s *Server) handleOnboardingComplete(w http.ResponseWriter, r *http.Request) {
	if s.isInitialized() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "已完成初始化"})
		return
	}
	var req settingsPayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	req.APIKey = strings.TrimSpace(req.APIKey)
	if req.APIKey == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请填写 API Key"})
		return
	}

	next, err := s.validateAndBuildAppConfig(r, req, "")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	next.Initialized = true
	next.MonitoringEnabled = false // Always start stopped until user adds rules and starts monitoring.

	if err := s.saveAndApplyAppConfig(next, false); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	s.auth.ClearBootstrapCredentials()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "initialized": true})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	cfg := s.appCfg
	s.mu.RUnlock()

	var batchSize *int
	if cfg.BatchSizeConfigured && cfg.BatchSize > 0 {
		v := cfg.BatchSize
		batchSize = &v
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"username":            s.auth.Username(),
		"baseUrl":             cfg.JMAPBaseURL,
		"sessionUrl":          cfg.JMAPSessionURL,
		"hasApiKey":           cfg.EncryptedAPIKey != "",
		"apiKeyHint":          cfg.APIKeyHint(s.masterKey),
		"accountId":           cfg.JMAPAccountID,
		"accountName":         cfg.JMAPAccountName,
		"allowedTargets":      cfg.AllowedTargets,
		"scanInterval":        firstNonEmpty(cfg.ScanInterval, config.DefaultScanInterval.String()),
		"jmapEventSource":     cfg.JMAPEventSource,
		"eventSourceDebounce": firstNonEmpty(cfg.EventSourceDebounce, config.DefaultEventSourceDebounce.String()),
		"batchSize":           batchSize,
		"batchPauseMs":        cfg.BatchPauseMs,
		"dryRun":              cfg.DryRun,
		"monitoringEnabled":   s.sorter.IsMonitoring(),
	})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if !s.isInitialized() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "尚未完成初始化"})
		return
	}
	var req settingsPayload
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	s.mu.RLock()
	prev := s.appCfg
	s.mu.RUnlock()

	next, err := s.validateAndBuildAppConfig(r, req, prev.EncryptedAPIKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	next.Initialized = true
	wasMonitoring := s.sorter.IsMonitoring()
	next.MonitoringEnabled = wasMonitoring

	if err := s.saveAndApplyAppConfig(next, wasMonitoring); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"apiKeyHint":        next.APIKeyHint(s.masterKey),
		"monitoringEnabled": s.sorter.IsMonitoring(),
	})
}

func (s *Server) handlePutCredentials(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewUsername     string `json:"newUsername"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := s.auth.UpdateCredentials(req.CurrentPassword, req.NewUsername, req.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil {
		s.auth.RevokeOtherSessions(c.Value)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": s.auth.Username()})
}

func (s *Server) validateAndBuildAppConfig(r *http.Request, req settingsPayload, prevEncryptedKey string) (store.AppConfig, error) {
	sessionURL := strings.TrimSpace(req.SessionURL)
	baseURL := strings.TrimSpace(req.BaseURL)
	if sessionURL == "" && baseURL != "" {
		res, err := jmap.DiscoverPublic(r.Context(), baseURL)
		if err != nil {
			return store.AppConfig{}, err
		}
		baseURL = res.BaseURL
		sessionURL = res.SessionURL
	}
	if err := config.ValidateSessionURL(sessionURL); err != nil {
		return store.AppConfig{}, err
	}

	var plainAPIKey string
	var encAPIKey string
	if trimmed := strings.TrimSpace(req.APIKey); trimmed != "" {
		plainAPIKey = trimmed
		enc, err := store.EncryptSecret(s.masterKey, trimmed)
		if err != nil {
			return store.AppConfig{}, fmt.Errorf("加密 API Key 失败: %w", err)
		}
		encAPIKey = enc
	} else if prevEncryptedKey != "" {
		encAPIKey = prevEncryptedKey
		plain, err := store.DecryptSecret(s.masterKey, prevEncryptedKey)
		if err != nil {
			return store.AppConfig{}, fmt.Errorf("读取已保存 API Key 失败: %w", err)
		}
		plainAPIKey = plain
	} else {
		return store.AppConfig{}, fmt.Errorf("请填写 API Key")
	}

	accountID := strings.TrimSpace(req.AccountID)
	if accountID == "" {
		return store.AppConfig{}, fmt.Errorf("请选择要管理归档的账号")
	}

	// Re-verify API Key permissions server-side for the selected account!
	verify, err := jmap.VerifyAPIKeyAndProbeAccounts(r.Context(), sessionURL, plainAPIKey)
	if err != nil {
		return store.AppConfig{}, err
	}
	var matched *jmap.AccountProbe
	for i := range verify.Accounts {
		if verify.Accounts[i].ID == accountID {
			matched = &verify.Accounts[i]
			break
		}
	}
	if matched == nil {
		return store.AppConfig{}, fmt.Errorf("所选账号不存在于当前 API Key 可见范围内")
	}
	if !matched.HasRequiredPerm {
		return store.AppConfig{}, fmt.Errorf("所选账号 %q 缺少必要 JMAP 权限或未找到 Archive 目录，请先补齐权限", matched.Name)
	}

	allowed, err := config.ParseAllowedTargetsList(req.AllowedTargets)
	if err != nil {
		return store.AppConfig{}, err
	}

	scanInterval := strings.TrimSpace(req.ScanInterval)
	if scanInterval == "" {
		scanInterval = config.DefaultScanInterval.String()
	}
	if _, err := configParseDurationPositive(scanInterval); err != nil {
		return store.AppConfig{}, fmt.Errorf("SCAN_INTERVAL 无效：%w", err)
	}

	debounce := strings.TrimSpace(req.EventSourceDebounce)
	if debounce == "" {
		debounce = config.DefaultEventSourceDebounce.String()
	}
	if _, err := configParseDurationNonNeg(debounce); err != nil {
		return store.AppConfig{}, fmt.Errorf("EVENTSOURCE_DEBOUNCE 无效：%w", err)
	}

	if req.BatchPauseMs < 0 {
		return store.AppConfig{}, fmt.Errorf("BATCH_PAUSE_MS 不能为负数")
	}

	var batchSize int
	var batchConfigured bool
	if req.BatchSize != nil && *req.BatchSize > 0 {
		batchSize = *req.BatchSize
		batchConfigured = true
	}

	acctName := strings.TrimSpace(req.AccountName)
	if acctName == "" {
		acctName = matched.Name
	}

	return store.AppConfig{
		JMAPBaseURL:         baseURL,
		JMAPSessionURL:      sessionURL,
		JMAPAccountID:       accountID,
		JMAPAccountName:     acctName,
		EncryptedAPIKey:     encAPIKey,
		AllowedTargets:      allowed,
		ScanInterval:        scanInterval,
		JMAPEventSource:     req.JMAPEventSource,
		EventSourceDebounce: debounce,
		BatchSize:           batchSize,
		BatchSizeConfigured: batchConfigured,
		BatchPauseMs:        req.BatchPauseMs,
		DryRun:              req.DryRun,
	}, nil
}

func (s *Server) saveAndApplyAppConfig(next store.AppConfig, restartMonitor bool) error {
	runtimeCfg, client, err := BuildRuntimeConfig(s.baseCfg, next, s.masterKey)
	if err != nil {
		return fmt.Errorf("构建运行配置失败: %w", err)
	}
	if s.dataDir != "" {
		if err := store.SaveAppConfig(s.dataDir, next); err != nil {
			return fmt.Errorf("保存 config.json 失败: %w", err)
		}
	}

	s.mu.Lock()
	s.appCfg = next
	s.allowedCache = append([]string(nil), next.AllowedTargets...)
	s.mu.Unlock()

	s.sorter.Reconfigure(runtimeCfg, client)
	if restartMonitor && s.sorter.EnabledRuleCount() > 0 {
		_ = s.sorter.StartMonitor()
	} else if restartMonitor {
		s.persistMonitorFlag(false)
	}
	return nil
}

func configParseDurationPositive(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("必须为正的 Go 时间间隔（如 5m）")
	}
	return d, nil
}

func configParseDurationNonNeg(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("必须为非负的 Go 时间间隔（如 3s）")
	}
	return d, nil
}

func parseMillis(ms int) time.Duration {
	return time.Duration(ms) * time.Millisecond
}
