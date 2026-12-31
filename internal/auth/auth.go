package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/store"
)

const (
	pbkdf2Algorithm  = "pbkdf2-sha256"
	pbkdf2Iterations = 600000
	pbkdf2KeyLen     = 32
	saltLen          = 16

	sessionIdleTTL = 24 * time.Hour
	sessionMaxTTL  = 7 * 24 * time.Hour

	loginWindow      = time.Minute
	maxLoginFailures = 5
)

type AuthFile struct {
	Username   string `json:"username"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	Iterations int    `json:"iterations"`
	Algorithm  string `json:"algorithm"`
	Configured *bool  `json:"configured,omitempty"`
}

type Credentials struct {
	Username  string
	Password  string
	Generated bool
}

const MinPasswordLength = 10

type Manager struct {
	authPath     string
	mu           sync.RWMutex
	auth         AuthFile
	saltBytes    []byte
	hashBytes    []byte
	bootstrapMu  sync.Mutex
	bootstrapUsr string
	bootstrapPwd string
	sessionsMu   sync.Mutex
	sessions     map[string]sessionEntry
	limiterMu    sync.Mutex
	loginFails   map[string][]time.Time
	now          func() time.Time
	cookieSecure bool
}

type sessionEntry struct {
	username  string
	createdAt time.Time
	lastSeen  time.Time
}

func Init(dataDir string, cookieSecure bool) (*Manager, Credentials, error) {
	path := filepath.Join(dataDir, "auth.json")
	data, err := os.ReadFile(path)
	if err == nil {
		var af AuthFile
		if err := json.Unmarshal(data, &af); err != nil {
			return nil, Credentials{}, fmt.Errorf("parse auth.json: %w", err)
		}
		m, err := newManager(path, af, cookieSecure)
		if err != nil {
			return nil, Credentials{}, err
		}
		return m, Credentials{Username: af.Username, Generated: false}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, Credentials{}, fmt.Errorf("read auth.json: %w", err)
	}

	userSuffix := make([]byte, 3)
	if _, err := rand.Read(userSuffix); err != nil {
		return nil, Credentials{}, fmt.Errorf("generate username: %w", err)
	}
	username := "admin-" + hex.EncodeToString(userSuffix)

	pwBytes := make([]byte, 24)
	if _, err := rand.Read(pwBytes); err != nil {
		return nil, Credentials{}, fmt.Errorf("generate password: %w", err)
	}
	password := base64.RawURLEncoding.EncodeToString(pwBytes)

	af, err := buildAuthFile(username, password, false)
	if err != nil {
		return nil, Credentials{}, err
	}
	raw, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return nil, Credentials{}, fmt.Errorf("marshal auth.json: %w", err)
	}
	if err := store.WriteFileAtomic(path, raw, 0o600); err != nil {
		return nil, Credentials{}, fmt.Errorf("write auth.json: %w", err)
	}

	m, err := newManager(path, af, cookieSecure)
	if err != nil {
		return nil, Credentials{}, err
	}
	m.bootstrapUsr = username
	m.bootstrapPwd = password
	return m, Credentials{
		Username:  username,
		Password:  password,
		Generated: true,
	}, nil
}

func buildAuthFile(username, password string, configured bool) (AuthFile, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return AuthFile{}, fmt.Errorf("generate salt: %w", err)
	}
	hash, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return AuthFile{}, fmt.Errorf("derive password hash: %w", err)
	}
	return AuthFile{
		Username:   username,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Hash:       base64.StdEncoding.EncodeToString(hash),
		Iterations: pbkdf2Iterations,
		Algorithm:  pbkdf2Algorithm,
		Configured: &configured,
	}, nil
}

// NeedsSetup returns true when auth.json was auto-generated and has not yet been confirmed by the user.
func (m *Manager) NeedsSetup() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.auth.Configured == nil {
		// Backward compatibility: pre-existing auth.json files without the field are treated as configured.
		return false
	}
	return !*m.auth.Configured
}

func newManager(authPath string, af AuthFile, cookieSecure bool) (*Manager, error) {
	if af.Algorithm != pbkdf2Algorithm {
		return nil, fmt.Errorf("unsupported auth algorithm %q", af.Algorithm)
	}
	if af.Username == "" || af.Iterations <= 0 {
		return nil, errors.New("invalid auth.json: missing username or iterations")
	}
	salt, err := base64.StdEncoding.DecodeString(af.Salt)
	if err != nil || len(salt) < 8 {
		return nil, errors.New("invalid auth.json: bad salt")
	}
	hash, err := base64.StdEncoding.DecodeString(af.Hash)
	if err != nil || len(hash) < 16 {
		return nil, errors.New("invalid auth.json: bad hash")
	}
	return &Manager{
		authPath:     authPath,
		auth:         af,
		saltBytes:    salt,
		hashBytes:    hash,
		sessions:     make(map[string]sessionEntry),
		loginFails:   make(map[string][]time.Time),
		now:          time.Now,
		cookieSecure: cookieSecure,
	}, nil
}

// BootstrapCredentials returns the generated plaintext credentials strictly before onboarding sets them.
func (m *Manager) BootstrapCredentials() (string, string, bool) {
	m.bootstrapMu.Lock()
	defer m.bootstrapMu.Unlock()
	if m.bootstrapPwd == "" {
		return m.Username(), "", false
	}
	return m.bootstrapUsr, m.bootstrapPwd, true
}

// ClearBootstrapCredentials wipes any plaintext generated password from memory.
func (m *Manager) ClearBootstrapCredentials() {
	m.bootstrapMu.Lock()
	defer m.bootstrapMu.Unlock()
	m.bootstrapUsr = ""
	m.bootstrapPwd = ""
}

// SetCredentialsOnboarding sets admin credentials during initial onboarding (before initialized=true)
// and immediately wipes any plaintext bootstrap password from memory.
func (m *Manager) SetCredentialsOnboarding(username, password string) error {
	username, password, err := validateCredentialsInput(username, password)
	if err != nil {
		return err
	}
	if err := m.persistCredentials(username, password); err != nil {
		return err
	}
	m.ClearBootstrapCredentials()
	m.RevokeAllSessions()
	return nil
}

// UpdateCredentials verifies the current password before changing username and/or password.
func (m *Manager) UpdateCredentials(currentPassword, newUsername, newPassword string) error {
	if !m.Verify(m.Username(), currentPassword) {
		return errors.New("当前密码不正确")
	}
	newUsername = strings.TrimSpace(newUsername)
	if newUsername == "" {
		newUsername = m.Username()
	}
	if newPassword == "" {
		newPassword = currentPassword
	}
	newUsername, newPassword, err := validateCredentialsInput(newUsername, newPassword)
	if err != nil {
		return err
	}
	if err := m.persistCredentials(newUsername, newPassword); err != nil {
		return err
	}
	m.ClearBootstrapCredentials()
	return nil
}

func validateCredentialsInput(username, password string) (string, string, error) {
	username = strings.TrimSpace(username)
	if len(username) < 3 || len(username) > 64 {
		return "", "", errors.New("用户名长度需在 3 到 64 个字符之间")
	}
	if len(password) < MinPasswordLength {
		return "", "", fmt.Errorf("密码长度至少需要 %d 个字符", MinPasswordLength)
	}
	return username, password, nil
}

func (m *Manager) persistCredentials(username, password string) error {
	af, err := buildAuthFile(username, password, true)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal auth.json: %w", err)
	}
	if err := store.WriteFileAtomic(m.authPath, raw, 0o600); err != nil {
		return fmt.Errorf("write auth.json: %w", err)
	}
	salt, _ := base64.StdEncoding.DecodeString(af.Salt)
	hash, _ := base64.StdEncoding.DecodeString(af.Hash)

	m.mu.Lock()
	m.auth = af
	m.saltBytes = salt
	m.hashBytes = hash
	m.mu.Unlock()
	return nil
}

func (m *Manager) CookieSecure() bool { return m.cookieSecure }
func (m *Manager) Username() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.auth.Username
}

// Verify checks credentials in constant time.
func (m *Manager) Verify(username, password string) bool {
	m.mu.RLock()
	expectedUser := m.auth.Username
	salt := m.saltBytes
	expectedHash := m.hashBytes
	iters := m.auth.Iterations
	m.mu.RUnlock()

	userMatch := subtle.ConstantTimeCompare([]byte(username), []byte(expectedUser)) == 1
	derived, err := pbkdf2.Key(sha256.New, password, salt, iters, len(expectedHash))
	if err != nil {
		return false
	}
	passMatch := subtle.ConstantTimeCompare(derived, expectedHash) == 1
	return userMatch && passMatch
}

func (m *Manager) AllowLogin(clientIP string) bool {
	m.limiterMu.Lock()
	defer m.limiterMu.Unlock()
	now := m.now()
	cutoff := now.Add(-loginWindow)
	if len(m.loginFails) > 1024 {
		for ip, ts := range m.loginFails {
			kept := filterAfter(ts, cutoff)
			if len(kept) == 0 {
				delete(m.loginFails, ip)
			} else {
				m.loginFails[ip] = kept
			}
		}
	}
	kept := filterAfter(m.loginFails[clientIP], cutoff)
	if len(kept) == 0 {
		delete(m.loginFails, clientIP)
		return true
	}
	m.loginFails[clientIP] = kept
	return len(kept) < maxLoginFailures
}

func (m *Manager) RecordLoginFailure(clientIP string) {
	m.limiterMu.Lock()
	defer m.limiterMu.Unlock()
	now := m.now()
	cutoff := now.Add(-loginWindow)
	kept := filterAfter(m.loginFails[clientIP], cutoff)
	m.loginFails[clientIP] = append(kept, now)
}

func (m *Manager) ClearLoginFailures(clientIP string) {
	m.limiterMu.Lock()
	defer m.limiterMu.Unlock()
	delete(m.loginFails, clientIP)
}

func (m *Manager) CreateSession(username string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	digest := tokenDigest(token)
	now := m.now()

	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	m.pruneSessionsLocked(now)
	m.sessions[digest] = sessionEntry{
		username:  username,
		createdAt: now,
		lastSeen:  now,
	}
	return token, nil
}

func (m *Manager) ValidateSession(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	digest := tokenDigest(token)
	now := m.now()

	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	m.pruneSessionsLocked(now)
	entry, ok := m.sessions[digest]
	if !ok {
		return "", false
	}
	if now.Sub(entry.lastSeen) > sessionIdleTTL || now.Sub(entry.createdAt) > sessionMaxTTL {
		delete(m.sessions, digest)
		return "", false
	}
	entry.lastSeen = now
	m.sessions[digest] = entry
	return entry.username, true
}

func (m *Manager) RevokeSession(token string) {
	if token == "" {
		return
	}
	digest := tokenDigest(token)
	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	delete(m.sessions, digest)
}

func (m *Manager) RevokeAllSessions() {
	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	clear(m.sessions)
}

func (m *Manager) RevokeOtherSessions(keepToken string) {
	keepDigest := tokenDigest(keepToken)
	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	for k := range m.sessions {
		if k != keepDigest {
			delete(m.sessions, k)
		}
	}
}

func (m *Manager) pruneSessionsLocked(now time.Time) {
	for k, e := range m.sessions {
		if now.Sub(e.lastSeen) > sessionIdleTTL || now.Sub(e.createdAt) > sessionMaxTTL {
			delete(m.sessions, k)
		}
	}
}

func tokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func filterAfter(list []time.Time, cutoff time.Time) []time.Time {
	var out []time.Time
	for _, t := range list {
		if t.After(cutoff) {
			out = append(out, t)
		}
	}
	return out
}
