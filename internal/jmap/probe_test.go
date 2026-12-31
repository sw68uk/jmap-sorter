package jmap

import (
	"testing"
)

func TestValidateExternalURLAndDialerControl(t *testing.T) {
	if _, err := ValidateExternalURL("https://user:pass@mail.example.com"); err == nil {
		t.Fatalf("expected error for embedded userinfo")
	}
	if _, err := ValidateExternalURL("https://mail.example.com/.well-known/jmap#frag"); err == nil {
		t.Fatalf("expected error for fragment")
	}
	if _, err := ValidateExternalURL("file:///etc/passwd"); err == nil {
		t.Fatalf("expected error for file scheme")
	}
	u, err := ValidateExternalURL("https://mail.example.com:8443/.well-known/jmap")
	if err != nil || u.String() != "https://mail.example.com:8443/.well-known/jmap" {
		t.Fatalf("unexpected valid URL result: %v err=%v", u, err)
	}

	d := newHardenedDialer()
	if err := d.Control("tcp4", "169.254.169.254:80", nil); err == nil {
		t.Fatalf("expected link-local metadata IP to be blocked")
	}
	if err := d.Control("tcp6", "[fe80::1]:443", nil); err == nil {
		t.Fatalf("expected IPv6 link-local to be blocked")
	}
	if err := d.Control("tcp4", "192.168.1.50:443", nil); err != nil {
		t.Fatalf("expected LAN Stalwart IP to be allowed, got %v", err)
	}
}

func TestNormalizeSessionCandidates(t *testing.T) {
	base, cands, err := NormalizeSessionCandidates("https://mail.example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base != "https://mail.example.com" {
		t.Fatalf("unexpected base: %q", base)
	}
	if len(cands) == 0 || cands[0] != "https://mail.example.com/.well-known/jmap" {
		t.Fatalf("unexpected candidates: %v", cands)
	}

	base2, cands2, err := NormalizeSessionCandidates("https://mail.example.com/.well-known/jmap")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base2 != "https://mail.example.com" || len(cands2) != 1 || cands2[0] != "https://mail.example.com/.well-known/jmap" {
		t.Fatalf("unexpected explicit session url result: base=%q cands=%v", base2, cands2)
	}

	if _, _, err := NormalizeSessionCandidates("ftp://mail.example.com"); err == nil {
		t.Fatalf("expected error for invalid scheme")
	}
}

func TestFindArchiveFallbackForSharedAccount(t *testing.T) {
	mbs := []Mailbox{
		{ID: "arch-shared", Name: "Archive", ParentID: "virtual-parent"},
	}
	got, err := FindArchive(mbs)
	if err != nil {
		t.Fatalf("FindArchive: %v", err)
	}
	if got.ID != "arch-shared" {
		t.Fatalf("expected arch-shared, got %q", got.ID)
	}
}
