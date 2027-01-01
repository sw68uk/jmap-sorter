package rules

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	ArchiveRoot   = "Archive"
	ArchivePrefix = "Archive/"
	SkipGroupKey  = "__skip__"
	MaxDepth      = 4
)

type Field string

const (
	FieldFrom    Field = "from"
	FieldTo      Field = "to"
	FieldSubject Field = "subject"
)

type Action string

const (
	ActionMove Action = "move"
	ActionSkip Action = "skip"
)

type MatchMode string

const (
	MatchDomainAndSubdomains MatchMode = "domain_and_subdomains"
	MatchExact               MatchMode = "exact"
	MatchExactWithSubaddress MatchMode = "exact_with_subaddress"
	MatchDomain              MatchMode = "domain"
	MatchSubdomain           MatchMode = "subdomain"

	MatchSubjectExact    MatchMode = "subject_exact"
	MatchSubjectPrefix   MatchMode = "subject_prefix"
	MatchSubjectSuffix   MatchMode = "subject_suffix"
	MatchSubjectContains MatchMode = "subject_contains"
)

type Rule struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	Field     Field     `json:"field,omitempty"`
	MatchMode MatchMode `json:"matchMode"`
	Pattern   string    `json:"pattern"`
	Negate    bool      `json:"negate,omitempty"`
	Action    Action    `json:"action,omitempty"`
	Target    string    `json:"target,omitempty"`
	Children  []Rule    `json:"children,omitempty"`
}

// EmailMeta carries the headers inspected during rule evaluation.
// Body, HTML, and attachments are never fetched or stored here.
type EmailMeta struct {
	From    []string
	To      []string
	Subject string
}

// MatchResult describes a successful rule evaluation.
type MatchResult struct {
	Rule         Rule
	MatchedField Field
	MatchedValue string
	Target       string
}

// RuleGroup groups top-level rules sharing the same destination target (or SkipGroupKey).
type RuleGroup struct {
	Key   string `json:"key"`
	Rules []Rule `json:"rules"`
}

// NormalizeAndValidate validates and normalizes a single rule tree starting at depth 1.
func NormalizeAndValidate(in Rule, allowedTargets []string) (Rule, error) {
	seenIDs := make(map[string]struct{})
	return normalizeAndValidateAtDepth(in, 1, allowedTargets, seenIDs)
}

// NormalizeAndValidateAll validates and normalizes a slice of top-level rule trees.
func NormalizeAndValidateAll(list []Rule, allowedTargets []string) ([]Rule, error) {
	out := make([]Rule, len(list))
	seenIDs := make(map[string]struct{}, len(list))
	for i, r := range list {
		norm, err := normalizeAndValidateAtDepth(r, 1, allowedTargets, seenIDs)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		out[i] = norm
	}
	return out, nil
}

func normalizeAndValidateAtDepth(in Rule, depth int, allowedTargets []string, seenIDs map[string]struct{}) (Rule, error) {
	if depth > MaxDepth {
		return Rule{}, fmt.Errorf("nesting depth exceeds maximum of %d", MaxDepth)
	}

	r := in
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = generateID()
	}
	if _, dup := seenIDs[r.ID]; dup {
		return Rule{}, fmt.Errorf("duplicate rule id %q", r.ID)
	}
	seenIDs[r.ID] = struct{}{}

	r.Name = strings.TrimSpace(r.Name)
	if r.Field == "" {
		r.Field = FieldFrom
	}
	switch r.Field {
	case FieldFrom, FieldTo, FieldSubject:
	default:
		return Rule{}, fmt.Errorf("unsupported field %q", r.Field)
	}

	if depth == 1 && r.Negate {
		return Rule{}, errors.New("negate is only allowed on nested child rules (depth >= 2)")
	}

	r.Pattern = strings.ToLower(strings.TrimSpace(r.Pattern))
	if r.Field == FieldSubject {
		if r.MatchMode == "" {
			r.MatchMode = MatchSubjectContains
		}
		switch r.MatchMode {
		case MatchSubjectExact, MatchSubjectPrefix, MatchSubjectSuffix, MatchSubjectContains:
			if r.Pattern == "" {
				return Rule{}, fmt.Errorf("subject pattern must not be empty for matchMode %q", r.MatchMode)
			}
		default:
			return Rule{}, fmt.Errorf("matchMode %q is not valid for field %q", r.MatchMode, r.Field)
		}
	} else {
		if r.MatchMode == "" {
			r.MatchMode = MatchDomainAndSubdomains
		}
		switch r.MatchMode {
		case MatchExact:
			if err := validateExactEmail(r.Pattern); err != nil {
				return Rule{}, fmt.Errorf("invalid exact email pattern %q: %w", r.Pattern, err)
			}
		case MatchExactWithSubaddress:
			if err := validateExactEmail(r.Pattern); err != nil {
				return Rule{}, fmt.Errorf("invalid email pattern %q: %w", r.Pattern, err)
			}
			r.Pattern, _ = NormalizeSubaddress(r.Pattern)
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
			return Rule{}, fmt.Errorf("matchMode %q is not valid for field %q", r.MatchMode, r.Field)
		}
	}

	if len(in.Children) > 0 {
		children := make([]Rule, len(in.Children))
		for i, ch := range in.Children {
			normChild, err := normalizeAndValidateAtDepth(ch, depth+1, allowedTargets, seenIDs)
			if err != nil {
				return Rule{}, fmt.Errorf("child %d: %w", i+1, err)
			}
			children[i] = normChild
		}
		r.Children = children
	} else {
		r.Children = nil
	}

	if r.Action == "" {
		r.Action = ActionMove
	}
	r.Target = strings.TrimSpace(r.Target)

	switch r.Action {
	case ActionSkip:
		if r.Target != "" {
			return Rule{}, fmt.Errorf("target must be empty when action is %q", ActionSkip)
		}
		if len(r.Children) == 0 {
			return Rule{}, fmt.Errorf("rule with action %q must have at least one child rule", ActionSkip)
		}
	case ActionMove:
		normTarget, err := NormalizeTarget(r.Target, allowedTargets)
		if err != nil {
			return Rule{}, fmt.Errorf("invalid target %q: %w", r.Target, err)
		}
		r.Target = normTarget
	default:
		return Rule{}, fmt.Errorf("unsupported action %q", r.Action)
	}

	return r, nil
}

// NormalizeTarget accepts "Archive", "Archive/<subpath>", or "<subpath>" (with Archive/ omitted)
// while rejecting non-Archive system roots, traversal, and paths outside allowedTargets.
func NormalizeTarget(raw string, allowedTargets []string) (string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", errors.New("target is required when action is 'move'")
	}
	if target == ArchiveRoot {
		if len(allowedTargets) > 0 && !slices.Contains(allowedTargets, ArchiveRoot) {
			return "", fmt.Errorf("target %q is not in ALLOWED_TARGETS whitelist", ArchiveRoot)
		}
		return ArchiveRoot, nil
	}
	if !strings.HasPrefix(target, ArchivePrefix) {
		firstSeg, _, _ := strings.Cut(strings.TrimPrefix(target, "/"), "/")
		switch strings.ToLower(firstSeg) {
		case "inbox", "sent", "drafts", "junk", "trash", "archive":
			return "", errors.New("must be 'Archive' or under 'Archive/'")
		default:
			if !strings.HasPrefix(target, "/") && !strings.ContainsRune(target, '\\') {
				target = ArchivePrefix + target
			}
		}
	}
	rel, err := ValidateTarget(target, allowedTargets)
	if err != nil {
		return "", err
	}
	if rel == "" {
		return ArchiveRoot, nil
	}
	return ArchivePrefix + rel, nil
}

// ValidateTarget verifies target is "Archive" itself or a safe multi-level Archive/<subfolder> path
// and checks allowedTargets if non-empty. For "Archive" root it returns rel == "".
func ValidateTarget(target string, allowedTargets []string) (string, error) {
	if target == ArchiveRoot {
		if len(allowedTargets) > 0 && !slices.Contains(allowedTargets, ArchiveRoot) {
			return "", fmt.Errorf("target %q is not in ALLOWED_TARGETS whitelist", ArchiveRoot)
		}
		return "", nil
	}
	if !strings.HasPrefix(target, ArchivePrefix) {
		return "", errors.New("must be 'Archive' or start with 'Archive/'")
	}
	rel := strings.TrimPrefix(target, ArchivePrefix)
	if rel == "" {
		return "", errors.New("must specify a subfolder under 'Archive/' (or use 'Archive')")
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
// For "Archive" itself, it returns nil.
func TargetSegments(target string) []string {
	if target == ArchiveRoot {
		return nil
	}
	rel := strings.TrimPrefix(target, ArchivePrefix)
	if rel == "" {
		return nil
	}
	return strings.Split(rel, "/")
}

// NormalizeSubaddress strips a "+tag" suffix from the local part of an email address (RFC 5233).
// It assumes addr is already trimmed and lowercased.
func NormalizeSubaddress(addr string) (string, bool) {
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return addr, false
	}
	local := addr[:at]
	domain := addr[at+1:]
	plus := strings.IndexByte(local, '+')
	if plus <= 0 {
		return addr, false
	}
	return local[:plus] + "@" + domain, true
}

// FieldPriority returns the match priority rank for a field (lower wins).
func FieldPriority(f Field) int {
	switch f {
	case "", FieldFrom:
		return 1
	case FieldTo:
		return 2
	case FieldSubject:
		return 3
	default:
		return 99
	}
}

// ModePriority returns the precision rank for a match mode within its field (lower wins).
func ModePriority(m MatchMode) int {
	switch m {
	case MatchExact:
		return 1
	case MatchExactWithSubaddress:
		return 2
	case MatchDomain:
		return 3
	case MatchSubdomain:
		return 4
	case MatchDomainAndSubdomains:
		return 5
	case MatchSubjectExact:
		return 1
	case MatchSubjectPrefix:
		return 2
	case MatchSubjectSuffix:
		return 3
	case MatchSubjectContains:
		return 4
	default:
		return 99
	}
}

// CompareRules defines the deterministic priority ordering among sibling rules.
func CompareRules(a, b Rule) int {
	fa, fb := FieldPriority(a.Field), FieldPriority(b.Field)
	if fa != fb {
		return fa - fb
	}
	ma, mb := ModePriority(a.MatchMode), ModePriority(b.MatchMode)
	if ma != mb {
		return ma - mb
	}
	if len(a.Pattern) != len(b.Pattern) {
		return len(b.Pattern) - len(a.Pattern)
	}
	if a.Negate != b.Negate {
		if !a.Negate {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

// SortSiblings returns a deep-cloned slice with rules and nested children sorted by CompareRules.
func SortSiblings(list []Rule) []Rule {
	if len(list) == 0 {
		return nil
	}
	cp := Clone(list)
	sortSiblingsInPlace(cp)
	return cp
}

func sortSiblingsInPlace(list []Rule) {
	slices.SortStableFunc(list, CompareRules)
	for i := range list {
		if len(list[i].Children) > 0 {
			sortSiblingsInPlace(list[i].Children)
		}
	}
}

// GroupKey returns the grouping key for a top-level rule.
func GroupKey(r Rule) string {
	if r.Action == ActionSkip {
		return SkipGroupKey
	}
	if r.Target == "" {
		return SkipGroupKey
	}
	return r.Target
}

// NormalizeGroupOrder reconciles the desired groupOrder with the set of groups present in list:
//   - Existing groups still present keep their relative order.
//   - Newly appearing subfolder groups are inserted directly above their deepest matching ancestor group.
//   - Other new groups (e.g. root Archive or SkipGroupKey) are appended.
func NormalizeGroupOrder(list []Rule, currentOrder []string) []string {
	present := make(map[string]bool)
	var discovered []string
	for _, r := range list {
		k := GroupKey(r)
		if !present[k] {
			present[k] = true
			discovered = append(discovered, k)
		}
	}
	if len(discovered) == 0 {
		return []string{}
	}

	out := make([]string, 0, len(discovered))
	placed := make(map[string]bool, len(discovered))
	for _, k := range currentOrder {
		if present[k] && !placed[k] {
			out = append(out, k)
			placed[k] = true
		}
	}
	for _, k := range discovered {
		if placed[k] {
			continue
		}
		insertIdx := findDeepestAncestorIndex(out, k)
		if insertIdx >= 0 {
			out = slices.Insert(out, insertIdx, k)
		} else {
			out = append(out, k)
		}
		placed[k] = true
	}
	return out
}

func findDeepestAncestorIndex(order []string, candidate string) int {
	if candidate == "" || candidate == SkipGroupKey || candidate == ArchiveRoot {
		return -1
	}
	bestIdx := -1
	bestLen := -1
	for i, existing := range order {
		if isStrictAncestor(existing, candidate) && len(existing) > bestLen {
			bestIdx = i
			bestLen = len(existing)
		}
	}
	return bestIdx
}

func isStrictAncestor(ancestor, path string) bool {
	if ancestor == "" || ancestor == SkipGroupKey || path == "" || path == SkipGroupKey {
		return false
	}
	if ancestor == ArchiveRoot {
		return strings.HasPrefix(path, ArchivePrefix)
	}
	return strings.HasPrefix(path, ancestor+"/")
}

// GroupByTarget returns ordered RuleGroups with each group's rules sorted by CompareRules.
func GroupByTarget(list []Rule, groupOrder []string) []RuleGroup {
	order := NormalizeGroupOrder(list, groupOrder)
	if len(order) == 0 {
		return nil
	}
	buckets := make(map[string][]Rule, len(order))
	for _, r := range list {
		k := GroupKey(r)
		buckets[k] = append(buckets[k], CloneRule(r))
	}
	groups := make([]RuleGroup, 0, len(order))
	for _, k := range order {
		rs := buckets[k]
		sortSiblingsInPlace(rs)
		groups = append(groups, RuleGroup{Key: k, Rules: rs})
	}
	return groups
}

// UpgradeV1Rule migrates a legacy v1 rule struct to v2 defaults without changing semantics.
func UpgradeV1Rule(r Rule) Rule {
	if r.Field == "" {
		r.Field = FieldFrom
	}
	if r.Action == "" {
		r.Action = ActionMove
	}
	if len(r.Children) > 0 {
		children := make([]Rule, len(r.Children))
		for i, ch := range r.Children {
			children[i] = UpgradeV1Rule(ch)
		}
		r.Children = children
	}
	return r
}

// Clone returns a deep copy of a rule slice.
func Clone(list []Rule) []Rule {
	if list == nil {
		return nil
	}
	out := make([]Rule, len(list))
	for i, r := range list {
		out[i] = CloneRule(r)
	}
	return out
}

// CloneRule returns a deep copy of a single rule tree.
func CloneRule(r Rule) Rule {
	cp := r
	if r.Children != nil {
		cp.Children = Clone(r.Children)
	}
	return cp
}

// Equal performs deep equality comparison across two rule slices (including children).
func Equal(a, b []Rule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalRule(a[i], b[i]) {
			return false
		}
	}
	return true
}

func equalRule(a, b Rule) bool {
	if a.ID != b.ID ||
		a.Name != b.Name ||
		a.Enabled != b.Enabled ||
		a.Field != b.Field ||
		a.MatchMode != b.MatchMode ||
		a.Pattern != b.Pattern ||
		a.Negate != b.Negate ||
		a.Action != b.Action ||
		a.Target != b.Target {
		return false
	}
	return Equal(a.Children, b.Children)
}

// HasEnabledRules returns true if there is at least one enabled path that can resolve to ActionMove.
func HasEnabledRules(list []Rule) bool {
	for _, r := range list {
		if !r.Enabled {
			continue
		}
		if r.Action == ActionSkip {
			if HasEnabledRules(r.Children) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

// HasEnabledSubjectRule reports whether any enabled rule in the tree inspects the subject field.
func HasEnabledSubjectRule(list []Rule) bool {
	for _, r := range list {
		if !r.Enabled {
			continue
		}
		if r.Field == FieldSubject || HasEnabledSubjectRule(r.Children) {
			return true
		}
	}
	return false
}

type Matcher struct {
	groups []RuleGroup
}

// NewMatcher builds a matcher using default group ordering derived from list.
func NewMatcher(list []Rule) *Matcher {
	return NewGroupedMatcher(list, nil)
}

// NewGroupedMatcher builds a matcher using the given groupOrder and sorted sibling rules.
func NewGroupedMatcher(list []Rule, groupOrder []string) *Matcher {
	groups := GroupByTarget(list, groupOrder)
	return &Matcher{groups: groups}
}

// Match applies rules in priority order against the normalized from addresses.
// Kept for compatibility with callers that only inspect From headers.
func (m *Matcher) Match(fromAddrs []string) (Rule, string, bool) {
	res, ok := m.MatchEmail(EmailMeta{From: fromAddrs})
	if !ok {
		return Rule{}, "", false
	}
	return res.Rule, res.MatchedValue, true
}

// MatchEmail evaluates grouped rules in groupOrder, with sorted siblings and recursive nesting.
func (m *Matcher) MatchEmail(email EmailMeta) (MatchResult, bool) {
	if len(m.groups) == 0 {
		return MatchResult{}, false
	}

	normFrom := normalizeAddresses(email.From)
	normTo := normalizeAddresses(email.To)
	normSubject := strings.ToLower(strings.TrimSpace(email.Subject))

	for _, g := range m.groups {
		for _, r := range g.Rules {
			if !r.Enabled {
				continue
			}
			if res, ok := matchRuleTree(r, normFrom, normTo, normSubject); ok {
				return res, true
			}
		}
	}
	return MatchResult{}, false
}

func matchRuleTree(r Rule, normFrom, normTo []string, normSubject string) (MatchResult, bool) {
	matchedValue, ok := evalCondition(r, normFrom, normTo, normSubject)
	if !ok {
		return MatchResult{}, false
	}

	for _, ch := range r.Children {
		if !ch.Enabled {
			continue
		}
		if res, childOK := matchRuleTree(ch, normFrom, normTo, normSubject); childOK {
			return res, true
		}
	}

	if r.Action == ActionSkip {
		return MatchResult{}, false
	}
	field := r.Field
	if field == "" {
		field = FieldFrom
	}
	return MatchResult{
		Rule:         r,
		MatchedField: field,
		MatchedValue: matchedValue,
		Target:       r.Target,
	}, true
}

// evalCondition checks a single rule condition.
// Empty fields never match — neither positive nor negated rules.
func evalCondition(r Rule, normFrom, normTo []string, normSubject string) (string, bool) {
	field := r.Field
	if field == "" {
		field = FieldFrom
	}

	switch field {
	case FieldFrom:
		return evalAddressList(r, normFrom)
	case FieldTo:
		return evalAddressList(r, normTo)
	case FieldSubject:
		if normSubject == "" {
			return "", false
		}
		hit := matchSubject(r, normSubject)
		if r.Negate {
			if hit {
				return "", false
			}
			return normSubject, true
		}
		if hit {
			return normSubject, true
		}
		return "", false
	default:
		return "", false
	}
}

func evalAddressList(r Rule, addrs []string) (string, bool) {
	if len(addrs) == 0 {
		return "", false
	}
	for _, addr := range addrs {
		if matchAddress(r, addr) {
			if r.Negate {
				return "", false
			}
			return addr, true
		}
	}
	if r.Negate {
		return addrs[0], true
	}
	return "", false
}

func matchAddress(r Rule, addr string) bool {
	switch r.MatchMode {
	case MatchExact:
		return addr == r.Pattern
	case MatchExactWithSubaddress:
		base, _ := NormalizeSubaddress(addr)
		return base == r.Pattern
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

func matchSubject(r Rule, normSubject string) bool {
	switch r.MatchMode {
	case MatchSubjectExact:
		return normSubject == r.Pattern
	case MatchSubjectPrefix:
		return strings.HasPrefix(normSubject, r.Pattern)
	case MatchSubjectSuffix:
		return strings.HasSuffix(normSubject, r.Pattern)
	case MatchSubjectContains:
		return strings.Contains(normSubject, r.Pattern)
	default:
		return false
	}
}

func normalizeAddresses(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		addr := strings.ToLower(strings.TrimSpace(s))
		if addr != "" {
			out = append(out, addr)
		}
	}
	return out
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
