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
}

type Credentials struct {
	Username  string
	Password  string
	Generated bool
}

type Manager struct {
	auth         AuthFile
	saltBytes    []byte
	hashBytes    []byte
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
		m, err := newManager(af, cookieSecure)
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

	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, Credentials{}, fmt.Errorf("generate salt: %w", err)
	}

	hash, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return nil, Credentials{}, fmt.Errorf("derive password hash: %w", err)
	}

	af := AuthFile{
		Username:   username,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Hash:       base64.StdEncoding.EncodeToString(hash),
		Iterations: pbkdf2Iterations,
		Algorithm:  pbkdf2Algorithm,
	}
	raw, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return nil, Credentials{}, fmt.Errorf("marshal auth.json: %w", err)
	}
	if err := store.WriteFileAtomic(path, raw, 0o600); err != nil {
		return nil, Credentials{}, fmt.Errorf("write auth.json: %w", err)
	}

	m, err := newManager(af, cookieSecure)
	if err != nil {
		return nil, Credentials{}, err
	}
	return m, Credentials{
		Username:  username,
		Password:  password,
		Generated: true,
	}, nil
}

func newManager(af AuthFile, cookieSecure bool) (*Manager, error) {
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
		auth:         af,
		saltBytes:    salt,
		hashBytes:    hash,
		sessions:     make(map[string]sessionEntry),
		loginFails:   make(map[string][]time.Time),
		now:          time.Now,
		cookieSecure: cookieSecure,
	}, nil
}

func (m *Manager) CookieSecure() bool { return m.cookieSecure }
func (m *Manager) Username() string     { return m.auth.Username }

// Verify checks credentials in constant time.
func (m *Manager) Verify(username, password string) bool {
	userMatch := subtle.ConstantTimeCompare([]byte(username), []byte(m.auth.Username)) == 1
	derived, err := pbkdf2.Key(sha256.New, password, m.saltBytes, m.auth.Iterations, len(m.hashBytes))
	if err != nil {
		return false
	}
	passMatch := subtle.ConstantTimeCompare(derived, m.hashBytes) == 1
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
