package rules

import (
	"slices"
	"testing"
)

func TestNormalizeAndValidate(t *testing.T) {
	t.Run("default field, action, and matchMode", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Pattern: "  Example.COM ",
			Target:  "Archive/Finance/Bills",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.Field != FieldFrom {
			t.Fatalf("expected default field %q, got %q", FieldFrom, r.Field)
		}
		if r.Action != ActionMove {
			t.Fatalf("expected default action %q, got %q", ActionMove, r.Action)
		}
		if r.MatchMode != MatchDomainAndSubdomains {
			t.Fatalf("expected default mode %q, got %q", MatchDomainAndSubdomains, r.MatchMode)
		}
		if r.Pattern != "example.com" {
			t.Fatalf("expected normalized pattern example.com, got %q", r.Pattern)
		}
		if r.ID == "" {
			t.Fatalf("expected generated rule ID")
		}
	})

	t.Run("omitting Archive/ prefix normalizes to Archive/<subfolder>", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Pattern: "github.com",
			Target:  "Dev/GitHub",
		}, []string{"Dev/GitHub"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.Target != "Archive/Dev/GitHub" {
			t.Fatalf("expected Archive/Dev/GitHub, got %q", r.Target)
		}
	})

	t.Run("Archive root allowed as target", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Pattern: "github.com",
			Target:  "Archive",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.Target != ArchiveRoot {
			t.Fatalf("expected %q, got %q", ArchiveRoot, r.Target)
		}
		if segs := TargetSegments(r.Target); len(segs) != 0 {
			t.Fatalf("expected empty segments for Archive root, got %v", segs)
		}
	})

	t.Run("exact_with_subaddress strips +tag", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Field:     FieldTo,
			MatchMode: MatchExactWithSubaddress,
			Pattern:   "Alice+News@Example.COM",
			Target:    "Archive/News",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.Pattern != "alice@example.com" {
			t.Fatalf("expected stripped pattern alice@example.com, got %q", r.Pattern)
		}
	})

	t.Run("skip action allowed with children and empty target", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Field:     FieldFrom,
			MatchMode: MatchDomainAndSubdomains,
			Pattern:   "bank.example",
			Action:    ActionSkip,
			Children: []Rule{
				{
					Field:     FieldSubject,
					MatchMode: MatchSubjectPrefix,
					Pattern:   "Statement",
					Negate:    true,
					Target:    "Archive/Bank/Other",
				},
			},
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.Action != ActionSkip || r.Target != "" {
			t.Fatalf("expected skip action with empty target, got action=%q target=%q", r.Action, r.Target)
		}
		if r.Children[0].Pattern != "statement" {
			t.Fatalf("expected lowercased child pattern, got %q", r.Children[0].Pattern)
		}
	})

	invalidCases := []struct {
		name    string
		rule    Rule
		allowed []string
	}{
		{"exact missing at", Rule{MatchMode: MatchExact, Pattern: "example.com", Target: "Archive/A"}, nil},
		{"domain with wildcard", Rule{MatchMode: MatchDomain, Pattern: "*.example.com", Target: "Archive/A"}, nil},
		{"domain_and_subdomains with wildcard", Rule{MatchMode: MatchDomainAndSubdomains, Pattern: "*.example.com", Target: "Archive/A"}, nil},
		{"subdomain missing wildcard", Rule{MatchMode: MatchSubdomain, Pattern: "example.com", Target: "Archive/A"}, nil},
		{"target not under Archive", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "INBOX/Sub"}, nil},
		{"target Archive trailing slash", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/"}, nil},
		{"target path traversal", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A/../B"}, nil},
		{"target backslash", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: `Archive/A\B`}, nil},
		{"target empty segment", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A//B"}, nil},
		{"target trailing slash", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A/"}, nil},
		{"target control char", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A\nB"}, nil},
		{"target not in ALLOWED_TARGETS", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/Other"}, []string{"GitHub", "Finance/Bills"}},
		{"Archive root not in ALLOWED_TARGETS", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive"}, []string{"GitHub"}},
		{"top-level negate forbidden", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Negate: true, Target: "Archive/A"}, nil},
		{"subject mode on from forbidden", Rule{Field: FieldFrom, MatchMode: MatchSubjectContains, Pattern: "hi", Target: "Archive/A"}, nil},
		{"address mode on subject forbidden", Rule{Field: FieldSubject, MatchMode: MatchDomain, Pattern: "example.com", Target: "Archive/A"}, nil},
		{"empty subject pattern", Rule{Field: FieldSubject, MatchMode: MatchSubjectExact, Pattern: "   ", Target: "Archive/A"}, nil},
		{"skip without children", Rule{Pattern: "example.com", Action: ActionSkip}, nil},
		{"skip with non-empty target", Rule{Pattern: "example.com", Action: ActionSkip, Target: "Archive/A", Children: []Rule{{Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "x", Target: "Archive/B"}}}, nil},
		{"move with empty target", Rule{Pattern: "example.com", Action: ActionMove}, nil},
		{"unsupported action", Rule{Pattern: "example.com", Action: "delete", Target: "Archive/A"}, nil},
		{"depth exceeds max 4", Rule{
			ID: "d1", Pattern: "a.com", Target: "Archive/A",
			Children: []Rule{{
				ID: "d2", Pattern: "b.com", Target: "Archive/B",
				Children: []Rule{{
					ID: "d3", Field: FieldSubject, MatchMode: MatchSubjectPrefix, Pattern: "c", Target: "Archive/C",
					Children: []Rule{{
						ID: "d4", Field: FieldSubject, MatchMode: MatchSubjectSuffix, Pattern: "d", Target: "Archive/D",
						Children: []Rule{{
							ID: "d5", Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "e", Target: "Archive/E",
						}},
					}},
				}},
			}},
		}, nil},
		{"duplicate id across parent and child", Rule{
			ID: "dup", Pattern: "a.com", Target: "Archive/A",
			Children: []Rule{{ID: "dup", Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "x", Target: "Archive/B"}},
		}, nil},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NormalizeAndValidate(tc.rule, tc.allowed); err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
		})
	}
}

func TestNormalizeGroupOrder(t *testing.T) {
	list := []Rule{
		{ID: "r1", Target: "Archive/Bank", Action: ActionMove},
		{ID: "r2", Target: "Archive", Action: ActionMove},
		{ID: "r3", Target: "Archive/Bank/HSBC", Action: ActionMove},
		{ID: "r4", Target: "Archive/Bank/HSBC/Statements", Action: ActionMove},
		{ID: "r5", Target: "Archive/GitHub", Action: ActionMove},
		{ID: "r6", Action: ActionSkip},
	}

	// Start with existing parent order [Archive/Bank, Archive].
	order := NormalizeGroupOrder(list, []string{"Archive/Bank", "Archive"})
	want := []string{
		"Archive/Bank/HSBC/Statements",
		"Archive/Bank/HSBC",
		"Archive/Bank",
		"Archive/GitHub",
		"Archive",
		SkipGroupKey,
	}
	if !slices.Equal(order, want) {
		t.Fatalf("unexpected group order:\n got: %v\nwant: %v", order, want)
	}

	// Removing Archive/GitHub cleans it up while keeping user order.
	trimmed := NormalizeGroupOrder(list[:4], []string{"Archive/GitHub", "Archive", "Archive/Bank", "Archive/Bank/HSBC"})
	wantTrimmed := []string{"Archive", "Archive/Bank", "Archive/Bank/HSBC/Statements", "Archive/Bank/HSBC"}
	if !slices.Equal(trimmed, wantTrimmed) {
		t.Fatalf("unexpected trimmed group order:\n got: %v\nwant: %v", trimmed, wantTrimmed)
	}
}

func TestMatcherSortingAndFields(t *testing.T) {
	// Deliberately provide rules in unsorted order inside the same group.
	list := []Rule{
		{ID: "subj-contains", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "alert", Target: "Archive/G"},
		{ID: "subj-suffix", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectSuffix, Pattern: "alert", Target: "Archive/G"},
		{ID: "subj-prefix", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectPrefix, Pattern: "alert", Target: "Archive/G"},
		{ID: "subj-exact", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectExact, Pattern: "alert", Target: "Archive/G"},
		{ID: "to-exact", Enabled: true, Field: FieldTo, MatchMode: MatchExact, Pattern: "me@home.example", Target: "Archive/G"},
		{ID: "from-both-short", Enabled: true, Field: FieldFrom, MatchMode: MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/G"},
		{ID: "from-both-long", Enabled: true, Field: FieldFrom, MatchMode: MatchDomainAndSubdomains, Pattern: "ci.github.com", Target: "Archive/G"},
		{ID: "from-sub", Enabled: true, Field: FieldFrom, MatchMode: MatchSubdomain, Pattern: "*.alerts.example.com", Target: "Archive/G"},
		{ID: "from-apex", Enabled: true, Field: FieldFrom, MatchMode: MatchDomain, Pattern: "onlyroot.org", Target: "Archive/G"},
		{ID: "from-subaddr", Enabled: true, Field: FieldFrom, MatchMode: MatchExactWithSubaddress, Pattern: "alice@example.com", Target: "Archive/G"},
		{ID: "from-exact", Enabled: true, Field: FieldFrom, MatchMode: MatchExact, Pattern: "alice@example.com", Target: "Archive/G"},
		{ID: "disabled", Enabled: false, Field: FieldFrom, MatchMode: MatchExact, Pattern: "disabled@example.com", Target: "Archive/G"},
	}
	m := NewGroupedMatcher(list, []string{"Archive/G"})

	cases := []struct {
		name   string
		email  EmailMeta
		wantID string
		wantOK bool
	}{
		{"exact beats subaddress", EmailMeta{From: []string{"alice@example.com"}}, "from-exact", true},
		{"subaddress matches +tag", EmailMeta{From: []string{"alice+github@example.com"}}, "from-subaddr", true},
		{"longer domain_and_subdomains wins", EmailMeta{From: []string{"bot@ci.github.com"}}, "from-both-long", true},
		{"short domain_and_subdomains matches apex", EmailMeta{From: []string{"noreply@github.com"}}, "from-both-short", true},
		{"subdomain matches child", EmailMeta{From: []string{"a@m.alerts.example.com"}}, "from-sub", true},
		{"subdomain rejects bare", EmailMeta{From: []string{"a@alerts.example.com"}}, "", false},
		{"domain matches bare", EmailMeta{From: []string{"hi@onlyroot.org"}}, "from-apex", true},
		{"domain rejects sub", EmailMeta{From: []string{"hi@sub.onlyroot.org"}}, "", false},
		{"from beats to and subject", EmailMeta{From: []string{"alice@example.com"}, To: []string{"me@home.example"}, Subject: "alert"}, "from-exact", true},
		{"to beats subject", EmailMeta{To: []string{"me@home.example"}, Subject: "alert"}, "to-exact", true},
		{"subject exact beats prefix/suffix/contains", EmailMeta{Subject: "ALERT"}, "subj-exact", true},
		{"subject prefix beats suffix/contains", EmailMeta{Subject: "alert today"}, "subj-prefix", true},
		{"subject suffix beats contains", EmailMeta{Subject: "critical alert"}, "subj-suffix", true},
		{"subject contains matches middle", EmailMeta{Subject: "new alert arrived"}, "subj-contains", true},
		{"disabled rule ignored", EmailMeta{From: []string{"disabled@example.com"}}, "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, ok := m.MatchEmail(tc.email)
			if ok != tc.wantOK {
				t.Fatalf("expected ok=%v, got %v (rule=%s)", tc.wantOK, ok, res.Rule.ID)
			}
			if ok && res.Rule.ID != tc.wantID {
				t.Fatalf("expected rule %q, got %q", tc.wantID, res.Rule.ID)
			}
		})
	}
}

func TestMatcherNestingSkipNegateAndEmptyField(t *testing.T) {
	list := []Rule{
		{
			ID: "skip-parent", Enabled: true, Field: FieldFrom, MatchMode: MatchDomainAndSubdomains, Pattern: "github.com",
			Action: ActionSkip,
			Children: []Rule{
				{
					ID: "gh-urgent", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "urgent",
					Action: ActionMove, Target: "Archive/GitHub/Urgent",
				},
			},
		},
		{
			ID: "fallback-group", Enabled: true, Field: FieldFrom, MatchMode: MatchDomainAndSubdomains, Pattern: "github.com",
			Action: ActionMove, Target: "Archive/GitHub/General",
			Children: []Rule{
				{
					ID: "not-to-work", Enabled: true, Field: FieldTo, MatchMode: MatchExactWithSubaddress, Pattern: "work@example.com",
					Negate: true, Action: ActionMove, Target: "Archive/GitHub/Personal",
				},
			},
		},
		{
			ID: "bank-parent", Enabled: true, Field: FieldFrom, MatchMode: MatchDomainAndSubdomains, Pattern: "bank.example",
			Action: ActionMove, Target: "Archive/Bank",
			Children: []Rule{
				{
					ID: "bank-stmt", Enabled: true, Field: FieldSubject, MatchMode: MatchSubjectPrefix, Pattern: "statement",
					Action: ActionMove, Target: "Archive/Bank/Statements",
				},
			},
		},
	}

	m := NewGroupedMatcher(list, []string{SkipGroupKey, "Archive/GitHub/General", "Archive/Bank"})

	// Skip parent matches child -> Urgent.
	res, ok := m.MatchEmail(EmailMeta{From: []string{"noreply@github.com"}, Subject: "URGENT security notice"})
	if !ok || res.Target != "Archive/GitHub/Urgent" || res.Rule.ID != "gh-urgent" {
		t.Fatalf("expected Archive/GitHub/Urgent, got ok=%v res=%+v", ok, res)
	}

	// Skip parent misses child -> falls through to next group -> negated child matches non-empty non-work To.
	res, ok = m.MatchEmail(EmailMeta{From: []string{"noreply@github.com"}, To: []string{"me@example.com"}, Subject: "digest"})
	if !ok || res.Target != "Archive/GitHub/Personal" || res.Rule.ID != "not-to-work" {
		t.Fatalf("expected Archive/GitHub/Personal, got ok=%v res=%+v", ok, res)
	}

	// Empty To field must NOT match negated To rule -> falls back to parent target Archive/GitHub/General.
	res, ok = m.MatchEmail(EmailMeta{From: []string{"noreply@github.com"}, To: nil, Subject: "digest"})
	if !ok || res.Target != "Archive/GitHub/General" || res.Rule.ID != "fallback-group" {
		t.Fatalf("expected Archive/GitHub/General when To is empty, got ok=%v res=%+v", ok, res)
	}

	// Negated To rule does NOT match when To matches pattern (including +tag).
	res, ok = m.MatchEmail(EmailMeta{From: []string{"noreply@github.com"}, To: []string{"work+ci@example.com"}, Subject: "digest"})
	if !ok || res.Target != "Archive/GitHub/General" || res.Rule.ID != "fallback-group" {
		t.Fatalf("expected Archive/GitHub/General when To matches negated pattern, got ok=%v res=%+v", ok, res)
	}

	// Move parent with child that misses -> returns parent target.
	res, ok = m.MatchEmail(EmailMeta{From: []string{"alerts@bank.example"}, Subject: "Welcome"})
	if !ok || res.Target != "Archive/Bank" || res.Rule.ID != "bank-parent" {
		t.Fatalf("expected Archive/Bank fallback, got ok=%v res=%+v", ok, res)
	}
}

func TestHasEnabledRulesAndSubject(t *testing.T) {
	skipWithDisabledChild := []Rule{
		{
			ID: "s1", Enabled: true, Field: FieldFrom, MatchMode: MatchDomain, Pattern: "a.com", Action: ActionSkip,
			Children: []Rule{{ID: "c1", Enabled: false, Field: FieldSubject, MatchMode: MatchSubjectContains, Pattern: "hi", Target: "Archive/A"}},
		},
	}
	if HasEnabledRules(skipWithDisabledChild) {
		t.Fatalf("expected skip rule with only disabled children to report HasEnabledRules=false")
	}
	if HasEnabledSubjectRule(skipWithDisabledChild) {
		t.Fatalf("expected disabled child subject rule to report HasEnabledSubjectRule=false")
	}
}
