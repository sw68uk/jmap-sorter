package suggest

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sw68uk/jmap-sorter/internal/rules"
)

const (
	DefaultTTL         = 15 * time.Minute
	MaxSessions        = 2
	DefaultLimit       = 3
	DefaultPreviewMax  = 50
	MaxPreviewLimit    = 200
	MinSubjectPrefix   = 4
	MaxPreviewRunes    = rules.DefaultMaxHistorySubjectRunes
)

var (
	ErrSessionNotFound  = errors.New("建议会话不存在或已过期，请重新加载目录样本")
	ErrMaxDepthReached  = fmt.Errorf("嵌套层数已达上限（最多 %d 层）", rules.MaxDepth)
	ErrFieldAlreadyUsed = errors.New("地址字段在上层规则中已使用，内层只能选择未使用的地址字段或 subject")
)

// Email stores compact in-memory metadata for suggestion sessions.
// Never persisted to disk and never contains body, HTML, or attachments.
type Email struct {
	ID         string
	MailboxID  string
	SourcePath string
	From       []string
	To         []string
	Subject    string
}

// Condition represents one matching step in a suggestion ancestor chain or edited candidate.
type Condition struct {
	Field     rules.Field     `json:"field"`
	MatchMode rules.MatchMode `json:"matchMode"`
	Pattern   string          `json:"pattern"`
	Negate    bool            `json:"negate,omitempty"`
}

// Candidate is a suggested rule condition along with its matched count.
type Candidate struct {
	Field     rules.Field     `json:"field"`
	MatchMode rules.MatchMode `json:"matchMode"`
	Pattern   string          `json:"pattern"`
	Negate    bool            `json:"negate,omitempty"`
	Count     int             `json:"count"`
}

// QueryResult returns paginated top candidates and metadata for the current depth.
type QueryResult struct {
	SessionID       string        `json:"sessionId"`
	Depth           int           `json:"depth"`
	SubsetCount     int           `json:"subsetCount"`
	TotalCandidates int           `json:"totalCandidates"`
	Offset          int           `json:"offset"`
	Limit           int           `json:"limit"`
	AllowedFields   []rules.Field `json:"allowedFields"`
	Candidates      []Candidate   `json:"candidates"`
}

// PreviewItem represents one email preview with OTP-masked subject.
type PreviewItem struct {
	From    []string `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
}

// PreviewResult returns the count and masked preview sample for a candidate condition.
type PreviewResult struct {
	TotalMatched int           `json:"totalMatched"`
	Items        []PreviewItem `json:"items"`
}

type session struct {
	id         string
	sourcePath string
	recursive  bool
	truncated  bool
	emails     []Email
	createdAt  time.Time
	expiresAt  time.Time
}

// Manager holds ephemeral in-memory suggestion sessions with TTL eviction.
type Manager struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]*session
	order    []string
}

func NewManager(ttl time.Duration) *Manager {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Manager{
		ttl:      ttl,
		sessions: make(map[string]*session),
	}
}

func (m *Manager) Create(sourcePath string, recursive bool, emails []Email, truncated bool) (id string, count int, expiresAt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evictExpiredLocked(time.Now())

	id = randomID()
	now := time.Now()
	expiresAt = now.Add(m.ttl)
	cp := make([]Email, len(emails))
	copy(cp, emails)

	s := &session{
		id:         id,
		sourcePath: sourcePath,
		recursive:  recursive,
		truncated:  truncated,
		emails:     cp,
		createdAt:  now,
		expiresAt:  expiresAt,
	}
	m.sessions[id] = s
	m.order = append(m.order, id)
	for len(m.order) > MaxSessions {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.sessions, oldest)
	}
	return id, len(cp), expiresAt
}

func (m *Manager) getLocked(id string) (*session, error) {
	m.evictExpiredLocked(time.Now())
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrSessionNotFound
	}
	s.expiresAt = time.Now().Add(m.ttl)
	return s, nil
}

func (m *Manager) evictExpiredLocked(now time.Time) {
	kept := m.order[:0]
	for _, id := range m.order {
		s, ok := m.sessions[id]
		if !ok || now.After(s.expiresAt) {
			delete(m.sessions, id)
			continue
		}
		kept = append(kept, id)
	}
	m.order = kept
}

// AllowedNextFields returns selectable fields for the next rule level given ancestor conditions.
// Address fields (from, to) may each appear at most once in a chain; subject may repeat freely.
func AllowedNextFields(chain []Condition) []rules.Field {
	usedFrom := false
	usedTo := false
	for _, c := range chain {
		switch normalizeField(c.Field) {
		case rules.FieldFrom:
			usedFrom = true
		case rules.FieldTo:
			usedTo = true
		}
	}
	var out []rules.Field
	if !usedFrom {
		out = append(out, rules.FieldFrom)
	}
	if !usedTo {
		out = append(out, rules.FieldTo)
	}
	out = append(out, rules.FieldSubject)
	return out
}

// Query computes deduplicated top candidates for field within the subset matched by chain.
func (m *Manager) Query(sessionID string, chain []Condition, field rules.Field, offset, limit int) (QueryResult, error) {
	if len(chain) >= rules.MaxDepth {
		return QueryResult{}, ErrMaxDepthReached
	}
	m.mu.Lock()
	s, err := m.getLocked(sessionID)
	var emails []Email
	if err == nil {
		emails = s.emails
	}
	m.mu.Unlock()
	if err != nil {
		return QueryResult{}, err
	}

	depth := len(chain) + 1
	allowed := AllowedNextFields(chain)
	if field == "" {
		field = allowed[0]
	}
	field = normalizeField(field)
	if !slices.Contains(allowed, field) {
		return QueryResult{}, ErrFieldAlreadyUsed
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = DefaultLimit
	}

	subset, err := filterByChain(emails, chain)
	if err != nil {
		return QueryResult{}, err
	}

	var candidates []Candidate
	if field == rules.FieldSubject {
		candidates = suggestSubjectPrefixes(subset)
	} else {
		candidates = suggestAddressModes(subset, field)
	}

	total := len(candidates)
	var page []Candidate
	if offset < total {
		end := min(offset+limit, total)
		page = candidates[offset:end]
	} else {
		page = []Candidate{}
	}

	return QueryResult{
		SessionID:       sessionID,
		Depth:           depth,
		SubsetCount:     len(subset),
		TotalCandidates: total,
		Offset:          offset,
		Limit:           limit,
		AllowedFields:   allowed,
		Candidates:      page,
	}, nil
}

// Preview evaluates chain + candidate and returns the matched count and OTP-masked sample items.
func (m *Manager) Preview(sessionID string, chain []Condition, cand Condition, limit int) (PreviewResult, error) {
	m.mu.Lock()
	s, err := m.getLocked(sessionID)
	var emails []Email
	if err == nil {
		emails = s.emails
	}
	m.mu.Unlock()
	if err != nil {
		return PreviewResult{}, err
	}

	if limit <= 0 {
		limit = DefaultPreviewMax
	}
	if limit > MaxPreviewLimit {
		limit = MaxPreviewLimit
	}

	depth := len(chain) + 1
	normCand, err := normalizeCondition(cand, depth)
	if err != nil {
		return PreviewResult{}, err
	}

	fullChain := make([]Condition, 0, len(chain)+1)
	fullChain = append(fullChain, chain...)
	fullChain = append(fullChain, normCand)

	matched, err := filterByChain(emails, fullChain)
	if err != nil {
		return PreviewResult{}, err
	}

	items := []PreviewItem{}
	for i := 0; i < len(matched) && i < limit && i < MaxPreviewLimit; i++ {
		em := matched[i]
		items = append(items, PreviewItem{
			From:    append([]string(nil), em.From...),
			To:      append([]string(nil), em.To...),
			Subject: rules.SanitizeSubjectForHistory(em.Subject, MaxPreviewRunes),
		})
	}
	return PreviewResult{
		TotalMatched: len(matched),
		Items:        items,
	}, nil
}

func filterByChain(emails []Email, chain []Condition) ([]Email, error) {
	if len(chain) == 0 {
		return emails, nil
	}
	compiled := make([]rules.Rule, len(chain))
	for i, c := range chain {
		norm, err := normalizeCondition(c, i+1)
		if err != nil {
			return nil, fmt.Errorf("chain condition %d: %w", i+1, err)
		}
		compiled[i] = rules.Rule{
			ID:        fmt.Sprintf("c%d", i+1),
			Enabled:   true,
			Field:     norm.Field,
			MatchMode: norm.MatchMode,
			Pattern:   norm.Pattern,
			Negate:    norm.Negate,
			Action:    rules.ActionMove,
			Target:    rules.ArchiveRoot,
		}
	}

	out := make([]Email, 0, len(emails))
	for _, em := range emails {
		meta := rules.EmailMeta{From: em.From, To: em.To, Subject: em.Subject}
		allHit := true
		for _, r := range compiled {
			m := rules.NewMatcher([]rules.Rule{r})
			if _, ok := m.MatchEmail(meta); !ok {
				allHit = false
				break
			}
		}
		if allHit {
			out = append(out, em)
		}
	}
	return out, nil
}

func normalizeCondition(c Condition, depth int) (Condition, error) {
	field := normalizeField(c.Field)
	r := rules.Rule{
		ID:        "tmp",
		Enabled:   true,
		Field:     field,
		MatchMode: c.MatchMode,
		Pattern:   c.Pattern,
		Negate:    depth >= 2 && c.Negate,
		Action:    rules.ActionMove,
		Target:    rules.ArchiveRoot,
	}
	// If depth == 1 and caller explicitly passed negate: true, reject cleanly.
	if depth == 1 && c.Negate {
		return Condition{}, errors.New("negate is only allowed on nested child rules (depth >= 2)")
	}
	norm, err := rules.NormalizeAndValidate(r, nil)
	if err != nil {
		return Condition{}, err
	}
	return Condition{
		Field:     norm.Field,
		MatchMode: norm.MatchMode,
		Pattern:   norm.Pattern,
		Negate:    norm.Negate,
	}, nil
}

func normalizeField(f rules.Field) rules.Field {
	if f == "" {
		return rules.FieldFrom
	}
	return f
}

type candKey struct {
	mode    rules.MatchMode
	pattern string
}

type candEntry struct {
	cand   Candidate
	sig    string
	count  int
}

func suggestAddressModes(emails []Email, field rules.Field) []Candidate {
	if len(emails) == 0 {
		return []Candidate{}
	}

	// Build match sets (list of email indices) for every candidate (mode, pattern).
	sets := make(map[candKey][]int)
	addHit := func(mode rules.MatchMode, pattern string, emailIdx int) {
		k := candKey{mode: mode, pattern: pattern}
		lst := sets[k]
		if len(lst) == 0 || lst[len(lst)-1] != emailIdx {
			sets[k] = append(lst, emailIdx)
		}
	}

	for idx, em := range emails {
		var addrs []string
		if field == rules.FieldTo {
			addrs = em.To
		} else {
			addrs = em.From
		}
		for _, raw := range addrs {
			addr := strings.ToLower(strings.TrimSpace(raw))
			at := strings.LastIndexByte(addr, '@')
			if at <= 0 || at == len(addr)-1 {
				continue
			}
			domain := addr[at+1:]
			if !strings.ContainsRune(domain, '.') {
				continue
			}

			addHit(rules.MatchExact, addr, idx)
			if base, stripped := rules.NormalizeSubaddress(addr); stripped {
				addHit(rules.MatchExactWithSubaddress, base, idx)
			} else {
				addHit(rules.MatchExactWithSubaddress, addr, idx)
			}
			addHit(rules.MatchDomain, domain, idx)

			// Emit domain_and_subdomains and subdomain for every registrable parent domain (skip public suffixes like com.cn, com.hk, co.uk).
			labels := strings.Split(domain, ".")
			for i := 0; i <= len(labels)-2; i++ {
				parent := strings.Join(labels[i:], ".")
				if isMultiLabelPublicSuffix(parent) {
					break
				}
				addHit(rules.MatchDomainAndSubdomains, parent, idx)
				if i > 0 {
					addHit(rules.MatchSubdomain, "*."+parent, idx)
				}
			}
		}
	}

	// Deduplicate candidates matching the exact same email ID set: keep HIGHEST precision rule!
	bestBySet := make(map[string]candEntry, len(sets))
	for k, idxs := range sets {
		sig := encodeIndexSet(idxs)
		cand := Candidate{
			Field:     field,
			MatchMode: k.mode,
			Pattern:   k.pattern,
			Count:     len(idxs),
		}
		cur, exists := bestBySet[sig]
		if !exists || isBetterDedupCandidate(cand, cur.cand) {
			bestBySet[sig] = candEntry{cand: cand, sig: sig, count: len(idxs)}
		}
	}

	out := make([]Candidate, 0, len(bestBySet))
	for _, entry := range bestBySet {
		out = append(out, entry.cand)
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		pa, pb := rules.ModePriority(a.MatchMode), rules.ModePriority(b.MatchMode)
		if pa != pb {
			return pa - pb
		}
		if len(a.Pattern) != len(b.Pattern) {
			return len(b.Pattern) - len(a.Pattern)
		}
		return strings.Compare(a.Pattern, b.Pattern)
	})
	return out
}

func isBetterDedupCandidate(a, b Candidate) bool {
	pa, pb := rules.ModePriority(a.MatchMode), rules.ModePriority(b.MatchMode)
	if pa != pb {
		return pa < pb
	}
	if len(a.Pattern) != len(b.Pattern) {
		return len(a.Pattern) > len(b.Pattern)
	}
	return a.Pattern < b.Pattern
}

var publicSuffixSLDs = map[string]bool{
	"ac": true, "ad": true, "biz": true, "co": true, "com": true,
	"ed": true, "edu": true, "go": true, "gov": true, "gr": true,
	"idv": true, "info": true, "lg": true, "ltd": true, "me": true,
	"mil": true, "ne": true, "net": true, "nic": true, "or": true,
	"org": true, "plc": true, "sch": true,
}

var publicSuffixCCs = map[string]bool{
	"ae": true, "ar": true, "au": true, "bd": true, "bh": true, "br": true,
	"cl": true, "cn": true, "dz": true, "ec": true, "eg": true, "es": true,
	"fr": true, "gh": true, "gr": true, "hk": true, "hu": true, "id": true,
	"il": true, "in": true, "it": true, "jo": true, "jp": true, "ke": true,
	"kr": true, "kw": true, "lb": true, "lk": true, "ma": true, "mo": true,
	"mx": true, "my": true, "ng": true, "nz": true, "om": true, "pe": true,
	"ph": true, "pk": true, "pl": true, "pt": true, "qa": true, "ro": true,
	"ru": true, "sa": true, "sg": true, "th": true, "tn": true, "tr": true,
	"tw": true, "tz": true, "ua": true, "uk": true, "uy": true, "ve": true,
	"vn": true, "za": true, "zw": true,
}

var cnRegionalSuffixes = map[string]bool{
	"ah": true, "bj": true, "cq": true, "fj": true, "gd": true, "gs": true,
	"gx": true, "gz": true, "ha": true, "hb": true, "he": true, "hi": true,
	"hk": true, "hl": true, "hn": true, "jl": true, "js": true, "jx": true,
	"ln": true, "mo": true, "nm": true, "nx": true, "qh": true, "sc": true,
	"sd": true, "sh": true, "sn": true, "sx": true, "tj": true, "tw": true,
	"xj": true, "xz": true, "yn": true, "zj": true,
}

var extraPublicSuffixes = map[string]bool{
	"eu.org": true,
}

// isMultiLabelPublicSuffix reports whether a two-label domain is a common ccTLD
// or well-known public suffix (e.g. com.cn, com.hk, co.uk, co.jp, sh.cn, eu.org)
// that must never be suggested as a matchable domain or *.subdomain rule.
func isMultiLabelPublicSuffix(domain string) bool {
	if extraPublicSuffixes[domain] {
		return true
	}
	sld, cc, ok := strings.Cut(domain, ".")
	if !ok || strings.ContainsRune(cc, '.') {
		return false
	}
	if publicSuffixSLDs[sld] && publicSuffixCCs[cc] {
		return true
	}
	if cc == "cn" && cnRegionalSuffixes[sld] {
		return true
	}
	return false
}

// suggestSubjectPrefixes extracts ONLY high-frequency common prefixes (no word segmentation).
// Noise prefixes like "re:" / "fwd:" / "回复:" / "转发:" are skipped during extraction.
func suggestSubjectPrefixes(emails []Email) []Candidate {
	type normSubj struct {
		idx  int
		text string
	}
	var items []normSubj
	for idx, em := range emails {
		t := normalizeSubjectForPrefix(em.Subject)
		if t == "" || isNoiseSubjectPrefix(t) {
			continue
		}
		items = append(items, normSubj{idx: idx, text: t})
	}
	if len(items) < 2 {
		return []Candidate{}
	}

	slices.SortFunc(items, func(a, b normSubj) int {
		return strings.Compare(a.text, b.text)
	})

	// Collect candidate prefixes from adjacent sorted pairs (covers every maximal LCP in sorted order).
	prefixSet := make(map[string]struct{})
	for i := 0; i < len(items)-1; i++ {
		lcp := commonPrefixRunes(items[i].text, items[i+1].text)
		lcp = strings.TrimRightFunc(lcp, unicode.IsSpace)
		if utf8.RuneCountInString(lcp) < MinSubjectPrefix {
			continue
		}
		if isNoiseSubjectPrefix(lcp) {
			continue
		}
		prefixSet[lcp] = struct{}{}
	}

	// Count actual matched email indices for each prefix (matching rules.MatchSubjectPrefix semantics).
	bestBySet := make(map[string]Candidate)
	for pfx := range prefixSet {
		var idxs []int
		for _, it := range items {
			if strings.HasPrefix(it.text, pfx) {
				idxs = append(idxs, it.idx)
			}
		}
		if len(idxs) < 2 {
			continue
		}
		slices.Sort(idxs)
		sig := encodeIndexSet(idxs)
		cand := Candidate{
			Field:     rules.FieldSubject,
			MatchMode: rules.MatchSubjectPrefix,
			Pattern:   pfx,
			Count:     len(idxs),
		}
		cur, exists := bestBySet[sig]
		// For identical matched sets, keep the LONGEST (most specific) prefix.
		if !exists || len(cand.Pattern) > len(cur.Pattern) {
			bestBySet[sig] = cand
		}
	}

	out := make([]Candidate, 0, len(bestBySet))
	for _, c := range bestBySet {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		if len(a.Pattern) != len(b.Pattern) {
			return len(b.Pattern) - len(a.Pattern)
		}
		return strings.Compare(a.Pattern, b.Pattern)
	})
	return out
}

func normalizeSubjectForPrefix(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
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

func isNoiseSubjectPrefix(s string) bool {
	trimmed := strings.TrimSpace(s)
	for _, p := range []string{"re:", "re：", "fwd:", "fwd：", "fw:", "fw：", "回复:", "回复：", "转发:", "转发："} {
		if trimmed == p || strings.HasPrefix(trimmed, p+" ") || (strings.HasPrefix(trimmed, p) && utf8.RuneCountInString(trimmed) <= utf8.RuneCountInString(p)+1) {
			return true
		}
	}
	// Purely "re:" / "fwd:" prefixed chains where prefix is just noise.
	return trimmed == "re" || trimmed == "fwd" || trimmed == "fw"
}

func commonPrefixRunes(a, b string) string {
	ra := []rune(a)
	rb := []rune(b)
	n := min(len(ra), len(rb))
	i := 0
	for i < n && ra[i] == rb[i] {
		i++
	}
	if i == 0 {
		return ""
	}
	return string(ra[:i])
}

func encodeIndexSet(idxs []int) string {
	var b strings.Builder
	b.Grow(len(idxs) * 4)
	for _, idx := range idxs {
		var buf [4]byte
		buf[0] = byte(idx >> 24)
		buf[1] = byte(idx >> 16)
		buf[2] = byte(idx >> 8)
		buf[3] = byte(idx)
		b.Write(buf[:])
	}
	return b.String()
}

func randomID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
