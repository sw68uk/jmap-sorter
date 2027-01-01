package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

const CurrentRulesVersion = 2

type RulesFile struct {
	Version    int          `json:"version"`
	Revision   int64        `json:"revision"`
	GroupOrder []string     `json:"groupOrder,omitempty"`
	Rules      []rules.Rule `json:"rules"`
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

// HistoryEntry stores classification metadata. Never store body, HTML, attachments, or raw headers.
// Subject (when enabled via HISTORY_INCLUDE_SUBJECT) is OTP-masked and truncated before persistence.
type HistoryEntry struct {
	Timestamp    time.Time `json:"timestamp"`
	RuleID       string    `json:"ruleId"`
	RuleName     string    `json:"ruleName"`
	Field        string    `json:"field,omitempty"`
	MatchMode    string    `json:"matchMode"`
	Negate       bool      `json:"negate,omitempty"`
	Pattern      string    `json:"pattern"`
	From         string    `json:"from"`
	MatchedValue string    `json:"matchedValue,omitempty"`
	Subject      string    `json:"subject,omitempty"`
	Source       string    `json:"source,omitempty"`
	Target       string    `json:"target"`
	DryRun       bool      `json:"dryRun"`
	Result       string    `json:"result"`
	Error        string    `json:"error,omitempty"`
}

type Store struct {
	mu           sync.RWMutex
	dir          string
	historyLimit int

	rulesFile      RulesFile
	pendingV1Raw   []byte
	stateFile      StateFile
	history        []HistoryEntry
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
		rulesFile: RulesFile{
			Version:    CurrentRulesVersion,
			Revision:   1,
			GroupOrder: []string{},
			Rules:      []rules.Rule{},
		},
		history: []HistoryEntry{},
	}

	if rawRules, err := readBytesIfExists(s.rulesPath()); err != nil {
		return nil, fmt.Errorf("load rules.json: %w", err)
	} else if len(rawRules) > 0 {
		var rf RulesFile
		if err := json.Unmarshal(rawRules, &rf); err != nil {
			return nil, fmt.Errorf("load rules.json: %w", err)
		}
		if rf.Rules == nil {
			rf.Rules = []rules.Rule{}
		}
		if rf.Revision <= 0 {
			rf.Revision = 1
		}
		if rf.Version < CurrentRulesVersion {
			// Lossless in-memory upgrade from v1 -> v2; keep revision unchanged so upgrading
			// does not spuriously trigger a full rescan.
			s.pendingV1Raw = rawRules
			upgraded := make([]rules.Rule, len(rf.Rules))
			var firstOrder []string
			seenGroup := make(map[string]bool)
			for i, r := range rf.Rules {
				ur := rules.UpgradeV1Rule(r)
				upgraded[i] = ur
				k := rules.GroupKey(ur)
				if !seenGroup[k] {
					seenGroup[k] = true
					firstOrder = append(firstOrder, k)
				}
			}
			rf.Version = CurrentRulesVersion
			rf.Rules = upgraded
			rf.GroupOrder = firstOrder
		} else {
			rf.GroupOrder = rules.NormalizeGroupOrder(rf.Rules, rf.GroupOrder)
		}
		s.rulesFile = rf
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

func (s *Store) rulesPath() string      { return filepath.Join(s.dir, "rules.json") }
func (s *Store) rulesV1BakPath() string { return filepath.Join(s.dir, "rules.v1.bak.json") }
func (s *Store) statePath() string      { return filepath.Join(s.dir, "state.json") }
func (s *Store) historyPath() string    { return filepath.Join(s.dir, "history.json") }

// GetRules returns a deep clone of the stored rules and their revision.
func (s *Store) GetRules() (int64, []rules.Rule) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rulesFile.Revision, rules.Clone(s.rulesFile.Rules)
}

// GetRuleSet returns the revision, deep-cloned rules, and normalized groupOrder.
func (s *Store) GetRuleSet() (int64, []rules.Rule, []string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	order := slices.Clone(s.rulesFile.GroupOrder)
	if order == nil {
		order = []string{}
	}
	return s.rulesFile.Revision, rules.Clone(s.rulesFile.Rules), order
}

// SaveRules persists rules atomically while preserving existing groupOrder
// (newly introduced subfolder groups are inserted above their parent group).
func (s *Store) SaveRules(next []rules.Rule) (int64, bool, error) {
	s.mu.RLock()
	currentOrder := slices.Clone(s.rulesFile.GroupOrder)
	s.mu.RUnlock()
	return s.SaveRuleSet(next, currentOrder)
}

// SaveRuleSet persists rules and groupOrder atomically. Returns the new revision and whether content changed.
func (s *Store) SaveRuleSet(next []rules.Rule, groupOrder []string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	normOrder := rules.NormalizeGroupOrder(next, groupOrder)
	if rules.Equal(s.rulesFile.Rules, next) && slices.Equal(s.rulesFile.GroupOrder, normOrder) {
		return s.rulesFile.Revision, false, nil
	}

	if len(s.pendingV1Raw) > 0 {
		if _, err := os.Stat(s.rulesV1BakPath()); errors.Is(err, os.ErrNotExist) {
			if err := WriteFileAtomic(s.rulesV1BakPath(), s.pendingV1Raw, 0o600); err != nil {
				return 0, false, fmt.Errorf("backup rules.v1.bak.json: %w", err)
			}
		}
		s.pendingV1Raw = nil
	}

	cloned := rules.Clone(next)
	if cloned == nil {
		cloned = []rules.Rule{}
	}
	rf := RulesFile{
		Version:    CurrentRulesVersion,
		Revision:   s.rulesFile.Revision + 1,
		GroupOrder: normOrder,
		Rules:      cloned,
	}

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

func readBytesIfExists(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return data, nil
}

func readJSONIfExists(path string, dst any) error {
	data, err := readBytesIfExists(path)
	if err != nil || len(data) == 0 {
		return err
	}
	return json.Unmarshal(data, dst)
}
