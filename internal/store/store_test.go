package store

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

func TestOpenUpgradesV1RulesAndBacksUpOnFirstSave(t *testing.T) {
	dir := t.TempDir()
	v1JSON := `{
  "revision": 7,
  "rules": [
    {
      "id": "r1",
      "name": "Bank",
      "enabled": true,
      "matchMode": "domain_and_subdomains",
      "pattern": "bank.example",
      "target": "Archive/Bank"
    },
    {
      "id": "r2",
      "name": "GitHub",
      "enabled": true,
      "matchMode": "exact",
      "pattern": "noreply@github.com",
      "target": "Archive/GitHub"
    },
    {
      "id": "r3",
      "name": "Bank2",
      "enabled": true,
      "matchMode": "domain",
      "pattern": "otherbank.example",
      "target": "Archive/Bank"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(v1JSON), 0o600); err != nil {
		t.Fatalf("write v1 rules.json: %v", err)
	}

	st, err := Open(dir, 50)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	rev, list, order := st.GetRuleSet()
	if rev != 7 {
		t.Fatalf("expected revision preserved at 7, got %d", rev)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 rules, got %d", len(list))
	}
	for i, r := range list {
		if r.Field != rules.FieldFrom || r.Action != rules.ActionMove || r.Negate {
			t.Fatalf("rule %d not upgraded cleanly: %+v", i, r)
		}
	}
	if !slices.Equal(order, []string{"Archive/Bank", "Archive/GitHub"}) {
		t.Fatalf("expected groupOrder from first appearance, got %v", order)
	}

	// Backup file should not exist yet until first v2 persist.
	bakPath := filepath.Join(dir, "rules.v1.bak.json")
	if _, err := os.Stat(bakPath); !os.IsNotExist(err) {
		t.Fatalf("expected no backup before first save, got err=%v", err)
	}

	// Adding a new subfolder rule inserts Archive/Bank/HSBC above Archive/Bank and creates v1 backup.
	next := append(list, rules.Rule{
		ID:        "r4",
		Name:      "HSBC",
		Enabled:   true,
		Field:     rules.FieldFrom,
		MatchMode: rules.MatchDomainAndSubdomains,
		Pattern:   "hsbc.com",
		Action:    rules.ActionMove,
		Target:    "Archive/Bank/HSBC",
	})
	newRev, changed, err := st.SaveRules(next)
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}
	if !changed || newRev != 8 {
		t.Fatalf("expected changed=true newRev=8, got changed=%v rev=%d", changed, newRev)
	}

	info, err := os.Stat(bakPath)
	if err != nil {
		t.Fatalf("expected rules.v1.bak.json created: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected backup mode 0600, got %o", info.Mode().Perm())
	}
	bakBytes, err := os.ReadFile(bakPath)
	if err != nil || string(bakBytes) != v1JSON {
		t.Fatalf("backup contents mismatch: err=%v", err)
	}

	// Re-open confirms v2 persistence and subfolder ordering above parent.
	st2, err := Open(dir, 50)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	rev2, _, order2 := st2.GetRuleSet()
	if rev2 != 8 {
		t.Fatalf("expected revision 8 after reload, got %d", rev2)
	}
	wantOrder := []string{"Archive/Bank/HSBC", "Archive/Bank", "Archive/GitHub"}
	if !slices.Equal(order2, wantOrder) {
		t.Fatalf("expected groupOrder %v, got %v", wantOrder, order2)
	}

	// Saving identical rules & order returns changed=false.
	_, changed2, err := st2.SaveRuleSet(next, wantOrder)
	if err != nil || changed2 {
		t.Fatalf("expected no-op SaveRuleSet: changed=%v err=%v", changed2, err)
	}
}
