package rules

import (
	"testing"
)

func TestNormalizeAndValidate(t *testing.T) {
	t.Run("default matchMode is domain_and_subdomains", func(t *testing.T) {
		r, err := NormalizeAndValidate(Rule{
			Pattern: "  Example.COM ",
			Target:  "Archive/Finance/Bills",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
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
		{"target is Archive root", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/"}, nil},
		{"target path traversal", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A/../B"}, nil},
		{"target backslash", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: `Archive/A\B`}, nil},
		{"target empty segment", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A//B"}, nil},
		{"target trailing slash", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A/"}, nil},
		{"target control char", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/A\nB"}, nil},
		{"target not in ALLOWED_TARGETS", Rule{MatchMode: MatchExact, Pattern: "a@b.com", Target: "Archive/Other"}, []string{"GitHub", "Finance/Bills"}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NormalizeAndValidate(tc.rule, tc.allowed); err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
		})
	}
}

func TestMatcherModesAndPriority(t *testing.T) {
	list := []Rule{
		{ID: "disabled", Enabled: false, MatchMode: MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/Disabled"},
		{ID: "exact", Enabled: true, MatchMode: MatchExact, Pattern: "noreply@github.com", Target: "Archive/GitHub/NoReply"},
		{ID: "sub", Enabled: true, MatchMode: MatchSubdomain, Pattern: "*.alerts.example.com", Target: "Archive/AlertsSub"},
		{ID: "apex", Enabled: true, MatchMode: MatchDomain, Pattern: "onlyroot.org", Target: "Archive/Root"},
		{ID: "both", Enabled: true, MatchMode: MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	}
	m := NewMatcher(list)

	cases := []struct {
		name   string
		from   []string
		wantID string
		wantOK bool
	}{
		{"exact beats both", []string{"NoReply@GitHub.com"}, "exact", true},
		{"both matches apex", []string{"support@github.com"}, "both", true},
		{"both matches nested subdomain", []string{"bot@ci.actions.github.com"}, "both", true},
		{"lookalike domain rejected", []string{"user@notgithub.com"}, "", false},
		{"subdomain matches child", []string{"a@mail.alerts.example.com"}, "sub", true},
		{"subdomain rejects bare domain", []string{"a@alerts.example.com"}, "", false},
		{"domain matches bare", []string{"hi@onlyroot.org"}, "apex", true},
		{"domain rejects subdomain", []string{"hi@sub.onlyroot.org"}, "", false},
		{"multi-from picks highest priority rule", []string{"bot@ci.github.com", "noreply@github.com"}, "exact", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, ok := m.Match(tc.from)
			if ok != tc.wantOK {
				t.Fatalf("expected ok=%v, got %v (rule=%s)", tc.wantOK, ok, got.ID)
			}
			if ok && got.ID != tc.wantID {
				t.Fatalf("expected rule %q, got %q", tc.wantID, got.ID)
			}
		})
	}
}
