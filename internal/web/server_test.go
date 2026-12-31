package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

func TestWebAuthCSRFAndCSP(t *testing.T) {
	dir := t.TempDir()
	authMgr, creds, err := auth.Init(dir, false)
	if err != nil {
		t.Fatalf("auth.Init: %v", err)
	}
	st, err := store.Open(dir, 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	client := jmap.NewClient("http://127.0.0.1:1/session", "a1", jmap.AuthOptions{BearerToken: "x"})
	sr := sorter.New(config.Config{BatchSize: 200, HistoryLimit: 50}, client, st, nil)
	t.Cleanup(func() { _ = sr.Wait(context.Background()) })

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

	// Same-origin valid target accepted (200).
	req = httptest.NewRequest(http.MethodPut, "http://example.local/api/rules", strings.NewReader(rulesPayload))
	req.Host = "example.local"
	req.Header.Set("Origin", "http://example.local")
	req.AddCookie(sc)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid PUT /api/rules, got %d: %s", rec.Code, rec.Body.String())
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
