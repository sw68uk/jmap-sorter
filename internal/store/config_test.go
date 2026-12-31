package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMasterKeyAndEncryptedConfig(t *testing.T) {
	dir := t.TempDir()

	key, err := LoadOrCreateMasterKey(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("expected 32-byte key, got %d", len(key))
	}
	info, err := os.Stat(filepath.Join(dir, masterKeyFileName))
	if err != nil {
		t.Fatalf("stat master.key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected master.key mode 0600, got %o", info.Mode().Perm())
	}

	const secret = "API_super_secret_token_1234"
	enc, err := EncryptSecret(key, secret)
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	if strings.Contains(enc, secret) {
		t.Fatalf("ciphertext must not contain plaintext secret")
	}

	dec, err := DecryptSecret(key, enc)
	if err != nil {
		t.Fatalf("DecryptSecret: %v", err)
	}
	if dec != secret {
		t.Fatalf("expected decrypted %q, got %q", secret, dec)
	}

	cfg := AppConfig{
		Initialized:     true,
		JMAPBaseURL:     "https://mail.example.com",
		JMAPSessionURL:  "https://mail.example.com/.well-known/jmap",
		JMAPAccountID:   "acct-1",
		JMAPAccountName: "alice@example.com",
		EncryptedAPIKey: enc,
	}
	if err := SaveAppConfig(dir, cfg); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, configFileName))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("config.json must not contain plaintext API key")
	}
	if cfg.APIKeyHint(key) != "API_...1234" {
		t.Fatalf("unexpected hint: %q", cfg.APIKeyHint(key))
	}

	loaded, exists, err := LoadAppConfig(dir)
	if err != nil || !exists {
		t.Fatalf("LoadAppConfig: exists=%v err=%v", exists, err)
	}
	if loaded.JMAPAccountName != "alice@example.com" {
		t.Fatalf("unexpected loaded account name: %q", loaded.JMAPAccountName)
	}
}
