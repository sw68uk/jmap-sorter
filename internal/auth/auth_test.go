package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInitAndPersistence(t *testing.T) {
	dir := t.TempDir()

	mgr, creds, err := Init(dir, false)
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if !creds.Generated || creds.Username == "" || len(creds.Password) < 24 {
		t.Fatalf("expected generated strong credentials, got %+v", creds)
	}

	info, err := os.Stat(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatalf("stat auth.json: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected auth.json mode 0600, got %o", info.Mode().Perm())
	}

	if !mgr.Verify(creds.Username, creds.Password) {
		t.Fatalf("expected Verify to succeed with generated credentials")
	}
	if mgr.Verify(creds.Username, "wrong-password") {
		t.Fatalf("expected Verify to fail with wrong password")
	}

	// Re-initializing must reuse existing auth.json without regenerating.
	mgr2, creds2, err := Init(dir, false)
	if err != nil {
		t.Fatalf("second Init failed: %v", err)
	}
	if creds2.Generated {
		t.Fatalf("expected existing auth.json to be reused")
	}
	if !mgr2.Verify(creds.Username, creds.Password) {
		t.Fatalf("expected reused manager to verify original credentials")
	}
}

func TestSessionsAndRateLimiter(t *testing.T) {
	dir := t.TempDir()
	mgr, creds, err := Init(dir, false)
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	now := time.Now()
	mgr.now = func() time.Time { return now }

	token, err := mgr.CreateSession(creds.Username)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if u, ok := mgr.ValidateSession(token); !ok || u != creds.Username {
		t.Fatalf("expected valid session for %q, got %q ok=%v", creds.Username, u, ok)
	}

	// Idle expiration.
	now = now.Add(sessionIdleTTL + time.Second)
	if _, ok := mgr.ValidateSession(token); ok {
		t.Fatalf("expected session to expire after idle TTL")
	}

	// Revocation.
	token2, err := mgr.CreateSession(creds.Username)
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	mgr.RevokeSession(token2)
	if _, ok := mgr.ValidateSession(token2); ok {
		t.Fatalf("expected revoked session to be invalid")
	}

	// Rate limiting.
	now = time.Now()
	ip := "127.0.0.1"
	for range maxLoginFailures {
		if !mgr.AllowLogin(ip) {
			t.Fatalf("expected login allowed before hitting limit")
		}
		mgr.RecordLoginFailure(ip)
	}
	if mgr.AllowLogin(ip) {
		t.Fatalf("expected login blocked after %d failures", maxLoginFailures)
	}
	now = now.Add(loginWindow + time.Second)
	if !mgr.AllowLogin(ip) {
		t.Fatalf("expected login allowed again after window elapsed")
	}
}
