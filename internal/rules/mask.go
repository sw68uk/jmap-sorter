package rules

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	DefaultMaxHistorySubjectRunes = 120
	maskedCodePlaceholder         = "***"
)

// Two-tier deterministic OTP/verification-code masking inspired by open-source
// context-aware detectors (no third-party dependencies).
var (
	// Tier 1a: keyword before code (EN + ZH), allowing short connector text before digits/alphanumeric code.
	reCodeAfterKeyword = regexp.MustCompile(
		`(?i)(?:验证码|校验码|动态码|动态口令|安全码|一次性密码|登录码|确认码|口令|` +
			`verification\s+code|verify\s+code|security\s+code|login\s+code|sign[\s-]?in\s+code|` +
			`one[\s-]?time\s+(?:code|password|passcode)|auth(?:entication)?\s+code|` +
			`confirmation\s+code|access\s+code|passcode|otp|2fa|mfa|pin|token|code)` +
			`(?:[:：\s#为是\-]|is|your|for)*` +
			`([0-9]{3}[\s-][0-9]{3}|[0-9a-zA-Z]{4,8})`,
	)

	// Tier 1b: code before keyword (common English & Chinese phrasing).
	reCodeBeforeKeyword = regexp.MustCompile(
		`(?i)([0-9]{3}[\s-][0-9]{3}|[0-9]{4,8})` +
			`\s*(?:is\s+your|as\s+your|为您的|是您的|是你的|为你的)?\s*` +
			`(?:verification\s+code|security\s+code|login\s+code|sign[\s-]?in\s+code|` +
			`one[\s-]?time\s+(?:code|password|passcode)|auth(?:entication)?\s+code|` +
			`confirmation\s+code|passcode|otp|2fa|mfa|pin|code|验证码|校验码|动态码|安全码|口令)`,
	)

	// Tier 1c: explicit bracketed 6-digit code (e.g. 【123456】, [123456], 「123456」).
	reBracketedSixDigits = regexp.MustCompile(`([【\[「])([0-9]{6})([】\]」])`)

	// Tier 2: standalone numeric tokens used only when the subject has verification intent.
	reStandaloneCode = regexp.MustCompile(`[0-9]{3}[\s-][0-9]{3}|[0-9]{4,8}`)

	// Subject-level intent indicator for Tier 2 fallback.
	reVerificationIntent = regexp.MustCompile(
		`(?i)verif|otp|passcode|2fa|mfa|pin|token|sign[\s-]?in|login|auth|one[\s-]?time|` +
			`验证|校验码|动态码|安全码|口令|登录|一次性`,
	)

	// Prefix tokens right before a standalone number that indicate money/order/reference IDs rather than OTPs.
	reNonOTPPrefix = regexp.MustCompile(`(?i)(?:[$€£¥￥#]|order\s*(?:no\.?|id|#)?\s*|invoice\s*(?:no\.?|id|#)?\s*|no\.\s*|id[:\s#]+|ref[:\s#]+)$`)

	// Date check: skip YYYY-MM-DD / YYYY/MM/DD fragments.
	reDateBefore = regexp.MustCompile(`[0-9]{4}[-/]$`)
	reDateAfter  = regexp.MustCompile(`^[-/][0-9]{1,2}[-/][0-9]{1,2}`)
)

// MaskVerificationCodes normalizes control characters to spaces and replaces detected
// OTP / verification codes with a fixed placeholder ("***") so length is not leaked.
func MaskVerificationCodes(subject string) string {
	s := normalizeControlChars(subject)
	if s == "" {
		return ""
	}

	// Tier 1a: keyword before code.
	s = replaceSubmatchGroup1(s, reCodeAfterKeyword, func(code string) bool {
		return looksLikeCode(code)
	})

	// Tier 1b: code before keyword.
	s = replaceSubmatchGroup1(s, reCodeBeforeKeyword, func(code string) bool {
		return looksLikeCode(code)
	})

	// Tier 1c: explicit bracketed 6-digit codes.
	s = reBracketedSixDigits.ReplaceAllString(s, "${1}"+maskedCodePlaceholder+"${3}")

	// Tier 2: standalone fallback only when subject carries verification/login intent.
	if reVerificationIntent.MatchString(s) {
		matches := reStandaloneCode.FindAllStringIndex(s, -1)
		if len(matches) > 0 {
			var b strings.Builder
			b.Grow(len(s))
			last := 0
			for _, loc := range matches {
				start, end := loc[0], loc[1]
				tok := s[start:end]
				if shouldMaskStandalone(s, start, end, tok) {
					b.WriteString(s[last:start])
					b.WriteString(maskedCodePlaceholder)
					last = end
				}
			}
			b.WriteString(s[last:])
			s = b.String()
		}
	}

	return strings.TrimSpace(s)
}

// SanitizeSubjectForHistory masks verification codes and truncates cleanly by rune count.
func SanitizeSubjectForHistory(subject string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxHistorySubjectRunes
	}
	masked := MaskVerificationCodes(subject)
	if masked == "" {
		return ""
	}
	runes := []rune(masked)
	if len(runes) <= maxRunes {
		return masked
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func normalizeControlChars(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func replaceSubmatchGroup1(s string, re *regexp.Regexp, accept func(string) bool) string {
	locs := re.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range locs {
		if len(loc) < 4 || loc[2] < 0 || loc[3] < 0 {
			continue
		}
		start, end := loc[2], loc[3]
		code := s[start:end]
		if !accept(code) {
			continue
		}
		// Ensure alphanumeric tokens are not embedded in the middle of a longer word/number.
		if isASCIIAlnum(prevByte(s, start)) || isASCIIAlnum(nextByte(s, end)) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(maskedCodePlaceholder)
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

func looksLikeCode(tok string) bool {
	if tok == "" {
		return false
	}
	hasDigit := false
	for i := range len(tok) {
		if tok[i] >= '0' && tok[i] <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return false
	}
	// Avoid masking plain years (e.g. "code 2026").
	if len(tok) == 4 && isYear(tok) {
		return false
	}
	return true
}

func shouldMaskStandalone(s string, start, end int, tok string) bool {
	// Skip embedded runs of digits/letters (e.g. URLs, hashes, phone numbers).
	if isASCIIAlnum(prevByte(s, start)) || isASCIIAlnum(nextByte(s, end)) {
		return false
	}
	if prevByte(s, start) == '.' || nextByte(s, end) == '.' && isASCIIDigit(nextByte(s, end+1)) {
		return false
	}
	// Skip years like 1999, 2026, 2027.
	if len(tok) == 4 && isYear(tok) {
		return false
	}
	// Skip date fragments (YYYY-MM-DD / YYYY/MM/DD).
	before := s[:start]
	after := s[end:]
	if reDateBefore.MatchString(before) || reDateAfter.MatchString(after) {
		return false
	}
	// Skip currency amounts, order IDs, invoice numbers, etc.
	if reNonOTPPrefix.MatchString(before) {
		return false
	}
	return true
}

func isYear(s string) bool {
	n, err := strconv.Atoi(s)
	if err != nil {
		return false
	}
	return n >= 1900 && n <= 2099
}

func prevByte(s string, i int) byte {
	if i <= 0 || i > len(s) {
		return 0
	}
	return s[i-1]
}

func nextByte(s string, i int) byte {
	if i < 0 || i >= len(s) {
		return 0
	}
	return s[i]
}

func isASCIIAlnum(c byte) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
