package rules

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const ArchivePrefix = "Archive/"

type MatchMode string

const (
	MatchDomainAndSubdomains MatchMode = "domain_and_subdomains"
	MatchExact               MatchMode = "exact"
	MatchDomain              MatchMode = "domain"
	MatchSubdomain           MatchMode = "subdomain"
)

type Rule struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	MatchMode MatchMode `json:"matchMode"`
	Pattern   string    `json:"pattern"`
	Target    string    `json:"target"`
}

func NormalizeAndValidate(in Rule, allowedTargets []string) (Rule, error) {
	r := in
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = generateID()
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Pattern = strings.ToLower(strings.TrimSpace(r.Pattern))
	r.Target = strings.TrimSpace(r.Target)

	if r.MatchMode == "" {
		r.MatchMode = MatchDomainAndSubdomains
	}

	switch r.MatchMode {
	case MatchExact:
		if err := validateExactEmail(r.Pattern); err != nil {
			return Rule{}, fmt.Errorf("invalid exact email pattern %q: %w", r.Pattern, err)
		}
	case MatchDomainAndSubdomains, MatchDomain:
		if strings.HasPrefix(r.Pattern, "*.") {
			return Rule{}, fmt.Errorf("pattern %q must not start with '*.' for matchMode %q", r.Pattern, r.MatchMode)
		}
		if err := validateDomain(r.Pattern); err != nil {
			return Rule{}, fmt.Errorf("invalid domain pattern %q: %w", r.Pattern, err)
		}
	case MatchSubdomain:
		if !strings.HasPrefix(r.Pattern, "*.") {
			return Rule{}, fmt.Errorf("subdomain pattern %q must start with '*.'", r.Pattern)
		}
		if err := validateDomain(strings.TrimPrefix(r.Pattern, "*.")); err != nil {
			return Rule{}, fmt.Errorf("invalid subdomain pattern %q: %w", r.Pattern, err)
		}
	default:
		return Rule{}, fmt.Errorf("unsupported matchMode %q", r.MatchMode)
	}

	if r.Target != "" && !strings.HasPrefix(r.Target, ArchivePrefix) {
		firstSeg, _, _ := strings.Cut(strings.TrimPrefix(r.Target, "/"), "/")
		switch strings.ToLower(firstSeg) {
		case "inbox", "sent", "drafts", "junk", "trash", "archive":
			return Rule{}, fmt.Errorf("invalid target %q: must be under 'Archive/'", r.Target)
		default:
			if !strings.HasPrefix(r.Target, "/") && !strings.ContainsRune(r.Target, '\\') {
				r.Target = ArchivePrefix + r.Target
			}
		}
	}

	rel, err := ValidateTarget(r.Target, allowedTargets)
	if err != nil {
		return Rule{}, fmt.Errorf("invalid target %q: %w", r.Target, err)
	}
	r.Target = ArchivePrefix + rel
	return r, nil
}

func NormalizeAndValidateAll(list []Rule, allowedTargets []string) ([]Rule, error) {
	out := make([]Rule, len(list))
	seenIDs := make(map[string]struct{}, len(list))
	for i, r := range list {
		norm, err := NormalizeAndValidate(r, allowedTargets)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if _, dup := seenIDs[norm.ID]; dup {
			return nil, fmt.Errorf("rule %d: duplicate rule id %q", i+1, norm.ID)
		}
		seenIDs[norm.ID] = struct{}{}
		out[i] = norm
	}
	return out, nil
}

// ValidateTarget verifies target is a safe multi-level Archive/<subfolder> path and checks allowedTargets if non-empty.
func ValidateTarget(target string, allowedTargets []string) (string, error) {
	if !strings.HasPrefix(target, ArchivePrefix) {
		return "", errors.New("must start with 'Archive/'")
	}
	rel := strings.TrimPrefix(target, ArchivePrefix)
	if rel == "" {
		return "", errors.New("must specify a subfolder under 'Archive/'")
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return "", errors.New("must not have leading or trailing '/'")
	}
	if strings.ContainsRune(rel, '\\') {
		return "", errors.New("must not contain backslashes")
	}
	for _, ch := range rel {
		if ch < 0x20 || ch == 0x7f {
			return "", errors.New("must not contain control characters")
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("must not contain empty, '.' or '..' segments")
		}
	}
	if len(allowedTargets) > 0 && !slices.Contains(allowedTargets, rel) {
		return "", fmt.Errorf("target %q is not in ALLOWED_TARGETS whitelist", rel)
	}
	return rel, nil
}

// TargetSegments returns the nested folder segments under Archive/.
func TargetSegments(target string) []string {
	rel := strings.TrimPrefix(target, ArchivePrefix)
	if rel == "" {
		return nil
	}
	return strings.Split(rel, "/")
}

// Equal returns true if two rule slices are identical in order and content.
func Equal(a, b []Rule) bool {
	return slices.Equal(a, b)
}

type Matcher struct {
	rules []Rule
}

func NewMatcher(list []Rule) *Matcher {
	enabled := make([]Rule, 0, len(list))
	for _, r := range list {
		if r.Enabled {
			enabled = append(enabled, r)
		}
	}
	return &Matcher{rules: enabled}
}

// Match applies rules in order (First-Match-Wins) against the normalized from addresses.
func (m *Matcher) Match(fromAddrs []string) (Rule, string, bool) {
	if len(m.rules) == 0 || len(fromAddrs) == 0 {
		return Rule{}, "", false
	}

	normalized := make([]string, 0, len(fromAddrs))
	for _, raw := range fromAddrs {
		addr := strings.ToLower(strings.TrimSpace(raw))
		if addr != "" {
			normalized = append(normalized, addr)
		}
	}
	if len(normalized) == 0 {
		return Rule{}, "", false
	}

	for _, r := range m.rules {
		for _, addr := range normalized {
			if matchAddress(r, addr) {
				return r, addr, true
			}
		}
	}
	return Rule{}, "", false
}

func matchAddress(r Rule, addr string) bool {
	if r.MatchMode == MatchExact {
		return addr == r.Pattern
	}

	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return false
	}
	domain := addr[at+1:]

	switch r.MatchMode {
	case MatchDomain:
		return domain == r.Pattern
	case MatchSubdomain:
		base := strings.TrimPrefix(r.Pattern, "*.")
		return strings.HasSuffix(domain, "."+base)
	case MatchDomainAndSubdomains:
		return domain == r.Pattern || strings.HasSuffix(domain, "."+r.Pattern)
	default:
		return false
	}
}

func validateExactEmail(addr string) error {
	if addr == "" || strings.ContainsAny(addr, " \t\r\n") {
		return errors.New("must be a non-empty email without whitespace")
	}
	parts := strings.Split(addr, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return errors.New("must contain exactly one '@' separating local and domain parts")
	}
	return validateDomain(parts[1])
}

func validateDomain(domain string) error {
	if domain == "" || len(domain) > 253 {
		return errors.New("invalid domain length")
	}
	if strings.ContainsAny(domain, " \t\r\n/@*") {
		return errors.New("domain contains invalid characters")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return errors.New("domain must contain at least one dot")
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return errors.New("invalid domain label length")
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return errors.New("domain label must not start or end with '-'")
		}
		for i := range len(lbl) {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("domain label contains invalid character %q", c)
			}
		}
	}
	return nil
}

func generateID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
