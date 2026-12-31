package jmap

import (
	"testing"
)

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
