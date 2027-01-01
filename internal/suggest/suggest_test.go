package suggest

import (
	"slices"
	"strings"
	"testing"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

func TestSuggestDedupKeepsHighestPrecisionAndPagination(t *testing.T) {
	mgr := NewManager(DefaultTTL)
	emails := []Email{
		{ID: "e1", From: []string{"noreply@github.com"}, To: []string{"alice+gh@example.com"}, Subject: "GitHub Security alert 123456"},
		{ID: "e2", From: []string{"noreply@github.com"}, To: []string{"alice+ci@example.com"}, Subject: "GitHub Security alert 654321"},
		{ID: "e3", From: []string{"noreply@github.com"}, To: []string{"alice@example.com"}, Subject: "GitHub Weekly digest"},
		{ID: "e4", From: []string{"alerts@bank.example"}, To: []string{"alice@example.com"}, Subject: "Monthly Statement Jan"},
		{ID: "e5", From: []string{"notices@mail.bank.example"}, To: []string{"alice@example.com"}, Subject: "Monthly Statement Feb"},
		{ID: "e6", From: []string{"billing@cloud.example"}, To: []string{"bob@example.com"}, Subject: "Invoice #999"},
	}

	sid, count, _ := mgr.Create("Archive", true, emails, false)
	if count != len(emails) {
		t.Fatalf("expected count=%d, got %d", len(emails), count)
	}

	// Page 1 (top 3): all 3 github emails share exact sender noreply@github.com,
	// so dedup must keep "exact" over "domain" / "domain_and_subdomains".
	res, err := mgr.Query(sid, nil, rules.FieldFrom, 0, 3)
	if err != nil {
		t.Fatalf("Query page 1: %v", err)
	}
	if len(res.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(res.Candidates))
	}
	if res.Candidates[0].MatchMode != rules.MatchExact || res.Candidates[0].Pattern != "noreply@github.com" || res.Candidates[0].Count != 3 {
		t.Fatalf("expected exact noreply@github.com (count=3) first, got %+v", res.Candidates[0])
	}
	if res.Candidates[1].MatchMode != rules.MatchDomainAndSubdomains || res.Candidates[1].Pattern != "bank.example" || res.Candidates[1].Count != 2 {
		t.Fatalf("expected domain_and_subdomains bank.example (count=2) second, got %+v", res.Candidates[1])
	}

	// Page 2 (next 3): pagination works cleanly.
	res2, err := mgr.Query(sid, nil, rules.FieldFrom, 3, 3)
	if err != nil {
		t.Fatalf("Query page 2: %v", err)
	}
	if len(res2.Candidates) == 0 {
		t.Fatalf("expected additional candidates on page 2")
	}
}

func TestSuggestNestedAllowedFieldsSubjectPrefixAndMasking(t *testing.T) {
	mgr := NewManager(DefaultTTL)
	emails := []Email{
		{ID: "e1", From: []string{"noreply@github.com"}, To: []string{"alice+gh@example.com"}, Subject: "Your verification code is 111222"},
		{ID: "e2", From: []string{"noreply@github.com"}, To: []string{"alice+gh@example.com"}, Subject: "Your verification code is 333444"},
		{ID: "e3", From: []string{"noreply@github.com"}, To: []string{"alice+work@example.com"}, Subject: "Re: noisy thread 1"},
		{ID: "e4", From: []string{"noreply@github.com"}, To: []string{"alice+work@example.com"}, Subject: "Re: noisy thread 2"},
	}
	sid, _, _ := mgr.Create("Archive", true, emails, false)

	// Depth 2 after "from": only "to" and "subject" allowed.
	chain1 := []Condition{{Field: rules.FieldFrom, MatchMode: rules.MatchExact, Pattern: "noreply@github.com"}}
	if got := AllowedNextFields(chain1); !slices.Equal(got, []rules.Field{rules.FieldTo, rules.FieldSubject}) {
		t.Fatalf("unexpected allowed fields after from: %v", got)
	}
	if _, err := mgr.Query(sid, chain1, rules.FieldFrom, 0, 3); err != ErrFieldAlreadyUsed {
		t.Fatalf("expected ErrFieldAlreadyUsed for repeated from, got %v", err)
	}

	// Subject suggestion extracts common prefix (skipping "re:" noise!) and supports repeating subject multiple levels.
	subRes, err := mgr.Query(sid, chain1, rules.FieldSubject, 0, 3)
	if err != nil {
		t.Fatalf("Query subject: %v", err)
	}
	if len(subRes.Candidates) == 0 {
		t.Fatalf("expected subject prefix candidate")
	}
	if subRes.Candidates[0].MatchMode != rules.MatchSubjectPrefix || !strings.HasPrefix(subRes.Candidates[0].Pattern, "your verification code is") {
		t.Fatalf("expected 'your verification code is' prefix, got %+v", subRes.Candidates[0])
	}

	// Preview masks OTP verification codes in returned subjects!
	prev, err := mgr.Preview(sid, chain1, Condition{
		Field:     rules.FieldSubject,
		MatchMode: rules.MatchSubjectPrefix,
		Pattern:   "your verification code is",
	}, 50)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.TotalMatched != 2 || len(prev.Items) != 2 {
		t.Fatalf("expected 2 matched items, got %+v", prev)
	}
	for _, it := range prev.Items {
		if strings.Contains(it.Subject, "111222") || strings.Contains(it.Subject, "333444") || !strings.Contains(it.Subject, "***") {
			t.Fatalf("expected OTP masked in preview subject, got %q", it.Subject)
		}
	}

	// Depth 4 allowed; depth 5 rejected with ErrMaxDepthReached.
	chain4 := []Condition{
		{Field: rules.FieldFrom, MatchMode: rules.MatchExact, Pattern: "noreply@github.com"},
		{Field: rules.FieldTo, MatchMode: rules.MatchExactWithSubaddress, Pattern: "alice@example.com"},
		{Field: rules.FieldSubject, MatchMode: rules.MatchSubjectContains, Pattern: "code"},
		{Field: rules.FieldSubject, MatchMode: rules.MatchSubjectPrefix, Pattern: "your"},
	}
	if _, err := mgr.Query(sid, chain4, rules.FieldSubject, 0, 3); err != ErrMaxDepthReached {
		t.Fatalf("expected ErrMaxDepthReached at depth 5, got %v", err)
	}
}

func TestSuggestIgnoresMultiLabelPublicSuffixes(t *testing.T) {
	mgr := NewManager(DefaultTTL)
	emails := []Email{
		{ID: "e1", From: []string{"alerts@mail.hsbc.com.cn"}},
		{ID: "e2", From: []string{"notice@service.cmbchina.com.cn"}},
		{ID: "e3", From: []string{"noreply@mail.bank.com.hk"}},
		{ID: "e4", From: []string{"noreply@sub.bank.com.hk"}},
		{ID: "e5", From: []string{"info@shop.co.uk"}},
		{ID: "e6", From: []string{"info@news.shop.co.uk"}},
		{ID: "e7", From: []string{"hi@portal.sh.cn"}},
		{ID: "e8", From: []string{"hi@foo.eu.org"}},
		{ID: "e9", From: []string{"hi@bar.eu.org"}},
	}
	sid, _, _ := mgr.Create("Archive", true, emails, false)

	res, err := mgr.Query(sid, nil, rules.FieldFrom, 0, 50)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}

	forbidden := map[string]bool{
		"com.cn": true, "*.com.cn": true,
		"com.hk": true, "*.com.hk": true,
		"co.uk": true, "*.co.uk": true,
		"sh.cn": true, "*.sh.cn": true,
		"eu.org": true, "*.eu.org": true,
	}
	for _, c := range res.Candidates {
		if forbidden[c.Pattern] {
			t.Fatalf("must NOT suggest public suffix candidate: %+v", c)
		}
	}

	// Ensure real registrable domains/subdomains are still suggested (e.g. bank.com.hk and shop.co.uk).
	var sawBankHK, sawShopUK bool
	for _, c := range res.Candidates {
		if c.Pattern == "*.bank.com.hk" || c.Pattern == "bank.com.hk" {
			sawBankHK = true
		}
		if c.Pattern == "shop.co.uk" {
			sawShopUK = true
		}
	}
	if !sawBankHK || !sawShopUK {
		t.Fatalf("expected registrable domains bank.com.hk and shop.co.uk to still appear, got %+v", res.Candidates)
	}
}
