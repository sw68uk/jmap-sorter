package rules

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMaskVerificationCodes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"zh code after keyword", "【GitHub】您的验证码是 839201，请在10分钟内使用。", "【GitHub】您的验证码是 ***，请在10分钟内使用。"},
		{"zh compact colon", "请输入动态码:9382", "请输入动态码:***"},
		{"en verification code", "Your Google verification code is 482-910.", "Your Google verification code is ***."},
		{"en alphanumeric otp", "Login OTP: X7K9P2, valid for 5 minutes", "Login OTP: ***, valid for 5 minutes"},
		{"en code before keyword", "482910 is your verification code", "*** is your verification code"},
		{"zh code before keyword", "839201 为您的验证码", "*** 为您的验证码"},
		{"bracketed 6 digits", "安全提醒 【123456】", "安全提醒 【***】"},
		{"keep year in normal subject", "Annual Tax Summary 2026", "Annual Tax Summary 2026"},
		{"keep year even in verify subject", "Security verification update 2026", "Security verification update 2026"},
		{"keep currency and order id", "Order #987654 verification receipt $1234.56", "Order #987654 verification receipt $1234.56"},
		{"keep date fragment", "Login notice 2026-12-31 from Chrome", "Login notice 2026-12-31 from Chrome"},
		{"normalize control chars", "Hello\r\n\tWorld   code: 556677", "Hello World code: ***"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MaskVerificationCodes(tc.in)
			if got != tc.want {
				t.Fatalf("MaskVerificationCodes(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeSubjectForHistory(t *testing.T) {
	long := "验证码 123456 " + strings.Repeat("中文", 80)
	got := SanitizeSubjectForHistory(long, 120)
	if strings.Contains(got, "123456") {
		t.Fatalf("expected verification code masked, got %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("expected valid UTF-8 after rune truncation")
	}
	if n := len([]rune(got)); n != 120 {
		t.Fatalf("expected 120 runes, got %d", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected ellipsis suffix on truncated subject, got %q", got)
	}
}
