package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

type RulesFile struct {
	Revision int64        `json:"revision"`
	Rules    []rules.Rule `json:"rules"`
}

type StateFile struct {
	QueryState            string    `json:"queryState"`
	RulesRevision         int64     `json:"rulesRevision"`
	NeedsFullScan         bool      `json:"needsFullScan"`
	LastArchiveTotal      int       `json:"lastArchiveTotal"`
	LastArchiveTotalKnown bool      `json:"lastArchiveTotalKnown"`
	LastScanAt            time.Time `json:"lastScanAt"`
	LastScanDurationMs    int64     `json:"lastScanDurationMs"`
	LastError             string    `json:"lastError"`
}

// HistoryEntry stores metadata only. Never store subject, body, or raw headers.
type HistoryEntry struct {
	Timestamp time.Time `json:"timestamp"`
	RuleID    string    `json:"ruleId"`
	RuleName  string    `json:"ruleName"`
	MatchMode string    `json:"matchMode"`
	Pattern   string    `json:"pattern"`
	From      string    `json:"from"`
	Source    string    `json:"source,omitempty"`
	Target    string    `json:"target"`
	DryRun    bool      `json:"dryRun"`
	Result    string    `json:"result"`
	Error     string    `json:"error,omitempty"`
}

type Store struct {
	mu           sync.RWMutex
	dir          string
	historyLimit int

	rulesFile RulesFile
	stateFile StateFile
	history   []HistoryEntry
}

func Open(dir string, historyLimit int) (*Store, error) {
	if historyLimit <= 0 {
		historyLimit = 200
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir %s: %w", dir, err)
	}
	s := &Store{
		dir:          dir,
		historyLimit: historyLimit,
		rulesFile:    RulesFile{Revision: 1, Rules: []rules.Rule{}},
		history:      []HistoryEntry{},
	}

	if err := readJSONIfExists(s.rulesPath(), &s.rulesFile); err != nil {
		return nil, fmt.Errorf("load rules.json: %w", err)
	}
	if s.rulesFile.Rules == nil {
		s.rulesFile.Rules = []rules.Rule{}
	}
	if s.rulesFile.Revision <= 0 {
		s.rulesFile.Revision = 1
	}

	if err := readJSONIfExists(s.statePath(), &s.stateFile); err != nil {
		return nil, fmt.Errorf("load state.json: %w", err)
	}

	if err := readJSONIfExists(s.historyPath(), &s.history); err != nil {
		return nil, fmt.Errorf("load history.json: %w", err)
	}
	if s.history == nil {
		s.history = []HistoryEntry{}
	}
	if len(s.history) > s.historyLimit {
		s.history = s.history[len(s.history)-s.historyLimit:]
	}

	return s, nil
}

func (s *Store) rulesPath() string   { return filepath.Join(s.dir, "rules.json") }
func (s *Store) statePath() string   { return filepath.Join(s.dir, "state.json") }
func (s *Store) historyPath() string { return filepath.Join(s.dir, "history.json") }

func (s *Store) GetRules() (int64, []rules.Rule) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]rules.Rule, len(s.rulesFile.Rules))
	copy(cp, s.rulesFile.Rules)
	return s.rulesFile.Revision, cp
}

// SaveRules persists rules atomically. Returns the new revision and whether content changed.
func (s *Store) SaveRules(next []rules.Rule) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if rules.Equal(s.rulesFile.Rules, next) {
		return s.rulesFile.Revision, false, nil
	}

	rf := RulesFile{
		Revision: s.rulesFile.Revision + 1,
		Rules:    make([]rules.Rule, len(next)),
	}
	copy(rf.Rules, next)

	data, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return 0, false, fmt.Errorf("marshal rules.json: %w", err)
	}
	if err := WriteFileAtomic(s.rulesPath(), data, 0o600); err != nil {
		return 0, false, fmt.Errorf("write rules.json: %w", err)
	}
	s.rulesFile = rf
	return rf.Revision, true, nil
}

func (s *Store) GetState() StateFile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stateFile
}

func (s *Store) SaveState(st StateFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state.json: %w", err)
	}
	if err := WriteFileAtomic(s.statePath(), data, 0o600); err != nil {
		return fmt.Errorf("write state.json: %w", err)
	}
	s.stateFile = st
	return nil
}

// GetHistory returns entries newest-first.
func (s *Store) GetHistory() []HistoryEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.history)
	out := make([]HistoryEntry, n)
	for i := range n {
		out[i] = s.history[n-1-i]
	}
	return out
}

func (s *Store) AppendHistory(entries []HistoryEntry) error {
	if len(entries) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	combined := make([]HistoryEntry, 0, len(s.history)+len(entries))
	combined = append(combined, s.history...)
	combined = append(combined, entries...)
	if len(combined) > s.historyLimit {
		combined = combined[len(combined)-s.historyLimit:]
	}

	data, err := json.MarshalIndent(combined, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal history.json: %w", err)
	}
	if err := WriteFileAtomic(s.historyPath(), data, 0o600); err != nil {
		return fmt.Errorf("write history.json: %w", err)
	}
	s.history = combined
	return nil
}

func readJSONIfExists(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, dst)
}
