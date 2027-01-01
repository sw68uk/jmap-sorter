package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

func TestWebAuthCSRFAndCSP(t *testing.T) {
	dir := t.TempDir()
	authMgr, creds, err := auth.Init(dir, false)
	if err != nil {
		t.Fatalf("auth.Init: %v", err)
	}
	if err := authMgr.SetCredentialsOnboarding(creds.Username, creds.Password); err != nil {
		t.Fatalf("SetCredentialsOnboarding: %v", err)
	}

	st, err := store.Open(dir, 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	client := jmap.NewClient("http://127.0.0.1:1/session", "a1", jmap.AuthOptions{BearerToken: "x"})
	sr := sorter.New(config.Config{BatchSize: 200, HistoryLimit: 50}, client, st, nil)
	t.Cleanup(func() {
		sr.StopMonitor()
		_ = sr.Wait(context.Background())
	})

	srv, err := NewServer(authMgr, st, sr, []string{"GitHub", "Finance/Bills"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Public healthz.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rec.Code)
	}

	// Unauthenticated / redirects to /login with strict CSP.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected 302 -> /login, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("missing strict CSP header: %q", csp)
	}

	// Unauthenticated API returns 401.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/status, got %d", rec.Code)
	}

	// Login with wrong password -> 401.
	badBody, _ := json.Marshal(map[string]string{"username": creds.Username, "password": "wrong"})
	req := httptest.NewRequest(http.MethodPost, "http://example.local/api/login", bytes.NewReader(badBody))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad password, got %d", rec.Code)
	}

	// Login with valid credentials -> 200 + HttpOnly SameSite=Strict cookie.
	goodBody, _ := json.Marshal(map[string]string{"username": creds.Username, "password": creds.Password})
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/login", bytes.NewReader(goodBody))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid login, got %d: %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie")
	}
	sc := cookies[0]
	if !sc.HttpOnly || sc.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly + SameSite=Strict cookie, got %+v", sc)
	}

	// Empty rules block scan (400) and monitor start (400).
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/scan", strings.NewReader(`{"mode":"auto"}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for scan with empty rules, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/monitor", strings.NewReader(`{"enabled":true}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for start monitor with empty rules, got %d", rec.Code)
	}

	// Cross-origin PUT /api/rules must be blocked (403).
	rulesPayload := `{"rules":[{"name":"GH","enabled":true,"matchMode":"domain_and_subdomains","pattern":"github.com","target":"Archive/GitHub"}]}`
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(rulesPayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin PUT /api/rules, got %d", rec.Code)
	}

	// Same-origin disallowed target rejected (400).
	badTargetPayload := `{"rules":[{"name":"Bad","enabled":true,"matchMode":"domain_and_subdomains","pattern":"github.com","target":"Archive/Disallowed"}]}`
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(badTargetPayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for disallowed target, got %d", rec.Code)
	}

	// When mailboxes are synced, saving a rule targeting an unshared/non-writable folder MUST be rejected (400).
	sr.SetKnownMailboxesForTest([]string{"Archive/GitHub"})
	unwritablePayload := `{"rules":[{"name":"Unshared","enabled":true,"matchMode":"domain_and_subdomains","pattern":"bank.example","target":"Archive/Bank"}]}`
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(unwritablePayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-writable target folder, got %d", rec.Code)
	}

	// Same-origin valid writable target accepted (200) while monitoring is stopped.
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(rulesPayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid PUT /api/rules, got %d: %s", rec.Code, rec.Body.String())
	}

	// Start monitoring succeeds once rules exist.
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/monitor", strings.NewReader(`{"enabled":true}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 to start monitoring, got %d: %s", rec.Code, rec.Body.String())
	}

	// Editing rules while monitoring is active MUST return 409 Conflict.
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(rulesPayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing rules while monitoring active, got %d", rec.Code)
	}

	// Stop monitoring.
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/monitor", strings.NewReader(`{"enabled":false}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 to stop monitoring, got %d", rec.Code)
	}

	// Invalid reorganize scope rejected (400).
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/scan", strings.NewReader(`{"mode":"reorganize","sourcePath":"INBOX"}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-Archive reorganize scope, got %d", rec.Code)
	}

	// Valid reorganize scope accepted (202).
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/scan", strings.NewReader(`{"mode":"reorganize","dryRun":true,"sourcePath":"Archive/Bank"}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for valid reorganize request, got %d: %s", rec.Code, rec.Body.String())
	}

	// Update credentials verifies current password and updates username/password.
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/settings/credentials", strings.NewReader(`{"currentPassword":"wrong","newUsername":"bob","newPassword":"new-strong-password-123"}`))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong current password, got %d", rec.Code)
	}

	credUpdateBody, _ := json.Marshal(map[string]string{
		"currentPassword": creds.Password,
		"newUsername":     "alice-admin",
		"newPassword":     "NewStrongPass!2026",
	})
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/settings/credentials", bytes.NewReader(credUpdateBody))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 updating credentials, got %d: %s", rec.Code, rec.Body.String())
	}
	if !authMgr.Verify("alice-admin", "NewStrongPass!2026") {
		t.Fatalf("expected updated credentials to verify")
	}

	// Logout invalidates session.
	req = httptest.NewRequest(http.MethodPost, "http://example.local/api/logout", nil)
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://example.local/api/status", nil)
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", rec.Code)
	}
}

func TestOnboardingFlowRedirectsAndWipesBootstrapPassword(t *testing.T) {
	dir := t.TempDir()
	masterKey, err := store.LoadOrCreateMasterKey(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey: %v", err)
	}
	authMgr, creds, err := auth.Init(dir, false)
	if err != nil {
		t.Fatalf("auth.Init: %v", err)
	}
	st, err := store.Open(dir, 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	sr := sorter.New(config.Config{BatchSize: 200, HistoryLimit: 50}, nil, st, nil)
	srv, err := NewServerWithOptions(ServerOptions{
		DataDir:   dir,
		MasterKey: masterKey,
		AppConfig: store.AppConfig{Initialized: false},
		BaseCfg:   config.Config{BatchSize: 200, HistoryLimit: 50},
		Auth:      authMgr,
		Store:     st,
		Sorter:    sr,
	})
	if err != nil {
		t.Fatalf("NewServerWithOptions: %v", err)
	}
	h := srv.Handler()

	// Uninitialized / and /login redirect to /onboarding.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/onboarding" {
		t.Fatalf("expected / -> /onboarding, got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// Onboarding state exposes bootstrap plaintext password BEFORE step 1.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/onboarding/state", nil))
	var stateResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &stateResp)
	if stateResp["password"] != creds.Password {
		t.Fatalf("expected bootstrap password prefilled in step 1")
	}

	// Step 1 saves custom credentials, sets session cookie, and wipes plaintext bootstrap password.
	step1Body, _ := json.Marshal(map[string]string{"username": "owner", "password": "MyCustomPassword123!"})
	req := httptest.NewRequest(http.MethodPost, "http://example.local/api/onboarding/credentials", bytes.NewReader(step1Body))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("step 1 failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatalf("expected session cookie after step 1")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/onboarding/state", nil))
	var afterResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &afterResp)
	if _, leaked := afterResp["password"]; leaked {
		t.Fatalf("bootstrap password MUST be wiped immediately after step 1")
	}
}

func TestPutRulesV2GroupOrderAndSkip(t *testing.T) {
	dir := t.TempDir()
	authMgr, creds, err := auth.Init(dir, false)
	if err != nil {
		t.Fatalf("auth.Init: %v", err)
	}
	if err := authMgr.SetCredentialsOnboarding(creds.Username, creds.Password); err != nil {
		t.Fatalf("SetCredentialsOnboarding: %v", err)
	}
	st, err := store.Open(dir, 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	sr := sorter.New(config.Config{BatchSize: 200, HistoryLimit: 50}, nil, st, nil)
	srv, err := NewServer(authMgr, st, sr, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Login
	loginBody, _ := json.Marshal(map[string]string{"username": creds.Username, "password": creds.Password})
	loginReq := httptest.NewRequest(http.MethodPost, "http://example.local/api/login", bytes.NewReader(loginBody))
	loginReq.Host = "example.local"
	loginReq.Header.Set("Origin", "http://example.local")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	sc := loginRec.Result().Cookies()[0]

	// Save v2 nested rule with action: "skip", negated child, Archive root target, and explicit groupOrder.
	payload := map[string]any{
		"groupOrder": []string{rules.SkipGroupKey, "Archive"},
		"rules": []map[string]any{
			{
				"id":        "skip-root",
				"name":      "Filter",
				"enabled":   true,
				"field":     "from",
				"matchMode": "domain_and_subdomains",
				"pattern":   "github.com",
				"action":    "skip",
				"children": []map[string]any{
					{
						"id":        "child-1",
						"enabled":   true,
						"field":     "subject",
						"matchMode": "subject_contains",
						"pattern":   "digest",
						"negate":    true,
						"action":    "move",
						"target":    "Archive/Security",
					},
				},
			},
			{
				"id":        "keep-archive",
				"enabled":   true,
				"field":     "to",
				"matchMode": "exact_with_subaddress",
				"pattern":   "alice+news@example.com",
				"action":    "move",
				"target":    "Archive",
			},
		},
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", bytes.NewReader(body))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/rules failed: %d %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		GroupOrder []string     `json:"groupOrder"`
		Rules      []rules.Rule `json:"rules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !slices.Equal(resp.GroupOrder, []string{rules.SkipGroupKey, "Archive"}) {
		t.Fatalf("unexpected groupOrder: %v", resp.GroupOrder)
	}
	if resp.Rules[1].Pattern != "alice@example.com" {
		t.Fatalf("expected +tag stripped in saved rule, got %q", resp.Rules[1].Pattern)
	}

	// Ensure GET /api/rules returns groupOrder too.
	getReq := httptest.NewRequest(http.MethodGet, "http://example.local/api/rules", nil)
	getReq.AddCookie(sc)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/rules failed: %d", getRec.Code)
	}
	if !strings.Contains(getRec.Body.String(), `"groupOrder"`) {
		t.Fatalf("expected groupOrder in GET /api/rules response: %s", getRec.Body.String())
	}
}

func TestStaticAppJSNoInnerHTML(t *testing.T) {
	for _, name := range []string{"static/app.js", "static/suggestions.js"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(data), "innerHTML") {
			t.Fatalf("%s MUST NOT use innerHTML", name)
		}
	}
}
