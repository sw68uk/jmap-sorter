package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	configFileName    = "config.json"
	masterKeyFileName = "master.key"
)

// AppConfig holds persistent runtime configuration configured via onboarding or settings.
// Sensitive tokens are encrypted at rest with AES-256-GCM using master.key (mode 0600).
type AppConfig struct {
	Initialized         bool     `json:"initialized"`
	JMAPBaseURL         string   `json:"jmapBaseUrl"`
	JMAPSessionURL      string   `json:"jmapSessionUrl"`
	JMAPAccountID       string   `json:"jmapAccountId"`
	JMAPAccountName     string   `json:"jmapAccountName"`
	EncryptedAPIKey     string   `json:"encryptedApiKey,omitempty"`
	EncryptedAppPass    string   `json:"encryptedAppPass,omitempty"`
	JMAPUsername        string   `json:"jmapUsername,omitempty"`
	ScanInterval        string   `json:"scanInterval"`
	JMAPEventSource     bool     `json:"jmapEventSource"`
	EventSourceDebounce string   `json:"eventSourceDebounce"`
	BatchSize           int      `json:"batchSize,omitempty"`
	BatchSizeConfigured bool     `json:"batchSizeConfigured"`
	BatchPauseMs        int      `json:"batchPauseMs"`
	AllowedTargets      []string `json:"allowedTargets,omitempty"`
	DryRun              bool     `json:"dryRun"`
	MonitoringEnabled   bool     `json:"monitoringEnabled"`
}

func (c AppConfig) APIKeyHint(masterKey []byte) string {
	if c.EncryptedAPIKey == "" {
		return ""
	}
	plain, err := DecryptSecret(masterKey, c.EncryptedAPIKey)
	if err != nil || plain == "" {
		return "已配置"
	}
	if len(plain) <= 8 {
		return "已配置（****）"
	}
	return plain[:4] + "..." + plain[len(plain)-4:]
}

func LoadOrCreateMasterKey(dataDir string) ([]byte, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir %s: %w", dataDir, err)
	}
	path := filepath.Join(dataDir, masterKeyFileName)
	data, err := os.ReadFile(path)
	if err == nil {
		key, decErr := base64.StdEncoding.DecodeString(string(data))
		if decErr != nil || len(key) != 32 {
			return nil, errors.New("invalid master.key: expected base64-encoded 32-byte key")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master.key: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate master.key: %w", err)
	}
	encoded := []byte(base64.StdEncoding.EncodeToString(key))
	if err := WriteFileAtomic(path, encoded, 0o600); err != nil {
		return nil, fmt.Errorf("write master.key: %w", err)
	}
	return key, nil
}

func EncryptSecret(key []byte, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if len(key) != 32 {
		return "", errors.New("invalid encryption key length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func DecryptSecret(key []byte, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if len(key) != 32 {
		return "", errors.New("invalid decryption key length")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce := raw[:gcm.NonceSize()]
	ciphertext := raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plain), nil
}

func LoadAppConfig(dataDir string) (AppConfig, bool, error) {
	path := filepath.Join(dataDir, configFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return defaultAppConfig(), false, nil
		}
		return AppConfig{}, false, fmt.Errorf("read config.json: %w", err)
	}
	cfg := defaultAppConfig()
	if len(data) > 0 {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return AppConfig{}, false, fmt.Errorf("parse config.json: %w", err)
		}
	}
	return cfg, true, nil
}

func SaveAppConfig(dataDir string, cfg AppConfig) error {
	path := filepath.Join(dataDir, configFileName)
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config.json: %w", err)
	}
	return WriteFileAtomic(path, raw, 0o600)
}

func defaultAppConfig() AppConfig {
	return AppConfig{
		ScanInterval:        (5 * time.Minute).String(),
		JMAPEventSource:     true,
		EventSourceDebounce: (3 * time.Second).String(),
		BatchPauseMs:        50,
	}
}
