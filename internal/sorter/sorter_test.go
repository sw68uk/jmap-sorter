package sorter

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

type fakeEmail struct {
	id         string
	from       string
	to         string
	subject    string
	receivedAt int
	mailboxes  map[string]bool
}

type fakeJMAP struct {
	mu             sync.Mutex
	session        jmap.Session
	mailboxes      []jmap.Mailbox
	emails         map[string]*fakeEmail
	order          []string
	nextMBID       int
	stateCounter   int
	createdHistory []string
	addedAfter     map[int][]string
	history        []stateDelta
	onQueryPage    func(callNum int, f *fakeJMAP)
	queryPageCalls int
	forceAnchorErr bool
	mailboxSets    int
	emailSets      int
	cannotCalc     bool
}

type stateDelta struct {
	state string
	added []string
}

func newFakeJMAP() *fakeJMAP {
	return &fakeJMAP{
		session: jmap.Session{
			APIURL:          "http://fake/jmap",
			AccountID:       "acct-1",
			MaxObjectsInGet: 500,
			MaxObjectsInSet: 300,
		},
		mailboxes: []jmap.Mailbox{
			{ID: "inbox", Name: "INBOX", Role: "inbox"},
			{ID: "archive", Name: "Archive", Role: "archive"},
		},
		emails:     make(map[string]*fakeEmail),
		addedAfter: make(map[int][]string),
	}
}

func (f *fakeJMAP) addEmail(id, from string, receivedAt int, mailboxID string) {
	f.addEmailMeta(id, from, "", "", receivedAt, mailboxID)
}

func (f *fakeJMAP) addEmailMeta(id, from, to, subject string, receivedAt int, mailboxID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emails[id] = &fakeEmail{
		id:         id,
		from:       from,
		to:         to,
		subject:    subject,
		receivedAt: receivedAt,
		mailboxes:  map[string]bool{mailboxID: true},
	}
	f.order = append(f.order, id)
	slices.SortFunc(f.order, func(a, b string) int {
		ea, eb := f.emails[a], f.emails[b]
		if ea.receivedAt != eb.receivedAt {
			return ea.receivedAt - eb.receivedAt
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	f.stateCounter++
	st := fmt.Sprintf("s%d", f.stateCounter)
	if mailboxID == "archive" {
		f.history = append(f.history, stateDelta{state: st, added: []string{id}})
	} else {
		f.history = append(f.history, stateDelta{state: st})
	}
}

func (f *fakeJMAP) curStateLocked() string {
	return fmt.Sprintf("s%d", f.stateCounter)
}

func (f *fakeJMAP) mailboxIDsLocked(mailboxID string) []string {
	var ids []string
	for _, id := range f.order {
		em := f.emails[id]
		if em != nil && em.mailboxes[mailboxID] {
			ids = append(ids, id)
		}
	}
	return ids
}

func (f *fakeJMAP) Session() jmap.Session { return f.session }
func (f *fakeJMAP) Discover(context.Context) (jmap.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.session, nil
}
func (f *fakeJMAP) GetMailboxes(context.Context) ([]jmap.Mailbox, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]jmap.Mailbox, len(f.mailboxes))
	copy(cp, f.mailboxes)
	return cp, "mb1", nil
}
func (f *fakeJMAP) CreateMailbox(_ context.Context, parentID, name string) (jmap.Mailbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mailboxSets++
	f.nextMBID++
	mb := jmap.Mailbox{ID: fmt.Sprintf("mb-%d", f.nextMBID), Name: name, ParentID: parentID}
	f.mailboxes = append(f.mailboxes, mb)
	f.createdHistory = append(f.createdHistory, name)
	return mb, nil
}
func (f *fakeJMAP) GetArchiveQueryState(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.curStateLocked(), nil
}
func (f *fakeJMAP) QueryPageAndGet(ctx context.Context, p jmap.QueryPageParams) (jmap.QueryPageResult, error) {
	if err := ctx.Err(); err != nil {
		return jmap.QueryPageResult{}, err
	}
	f.mu.Lock()
	f.queryPageCalls++
	callNum := f.queryPageCalls
	cb := f.onQueryPage
	f.mu.Unlock()

	if cb != nil {
		cb(callNum, f)
	}
	if err := ctx.Err(); err != nil {
		return jmap.QueryPageResult{}, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.forceAnchorErr && p.Anchor != "" {
		f.forceAnchorErr = false
		return jmap.QueryPageResult{}, jmap.ErrAnchorNotFound
	}

	ids := f.mailboxIDsLocked(p.ArchiveID)
	start := p.Position
	if p.Anchor != "" {
		idx := slices.Index(ids, p.Anchor)
		if idx < 0 {
			return jmap.QueryPageResult{}, jmap.ErrAnchorNotFound
		}
		start = idx + p.AnchorOffset
	}
	if start < 0 {
		start = 0
	}
	if start > len(ids) {
		start = len(ids)
	}
	end := min(start+p.Limit, len(ids))
	pageIDs := append([]string(nil), ids[start:end]...)

	emails := make([]jmap.Email, 0, len(pageIDs))
	for _, id := range pageIDs {
		em := f.emails[id]
		mbs := make(map[string]bool, len(em.mailboxes))
		for k, v := range em.mailboxes {
			mbs[k] = v
		}
		var toList []jmap.EmailAddress
		if em.to != "" {
			toList = []jmap.EmailAddress{{Email: em.to}}
		}
		emails = append(emails, jmap.Email{
			ID:         em.id,
			From:       []jmap.EmailAddress{{Email: em.from}},
			To:         toList,
			Subject:    em.subject,
			MailboxIDs: mbs,
		})
	}
	return jmap.QueryPageResult{
		QueryState: f.curStateLocked(),
		EmailState: f.curStateLocked(),
		IDs:        pageIDs,
		Emails:     emails,
	}, nil
}

func (f *fakeJMAP) QueryChanges(_ context.Context, _, sinceState string, _ int) (jmap.QueryChangesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cannotCalc {
		f.cannotCalc = false
		return jmap.QueryChangesResult{}, jmap.ErrCannotCalculateChanges
	}
	var sinceIdx = -1
	if sinceState == "s0" {
		sinceIdx = -1
	} else {
		for i, h := range f.history {
			if h.state == sinceState {
				sinceIdx = i
				break
			}
		}
		if sinceIdx == -1 {
			return jmap.QueryChangesResult{}, jmap.ErrCannotCalculateChanges
		}
	}
	seen := make(map[string]struct{})
	var added []string
	for i := sinceIdx + 1; i < len(f.history); i++ {
		for _, id := range f.history[i].added {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				added = append(added, id)
			}
		}
	}
	return jmap.QueryChangesResult{
		OldQueryState: sinceState,
		NewQueryState: f.curStateLocked(),
		AddedIDs:      added,
	}, nil
}

func (f *fakeJMAP) GetEmails(_ context.Context, ids []string) ([]jmap.Email, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]jmap.Email, 0, len(ids))
	for _, id := range ids {
		em, ok := f.emails[id]
		if !ok {
			continue
		}
		mbs := make(map[string]bool, len(em.mailboxes))
		for k, v := range em.mailboxes {
			mbs[k] = v
		}
		var toList []jmap.EmailAddress
		if em.to != "" {
			toList = []jmap.EmailAddress{{Email: em.to}}
		}
		out = append(out, jmap.Email{
			ID:         em.id,
			From:       []jmap.EmailAddress{{Email: em.from}},
			To:         toList,
			Subject:    em.subject,
			MailboxIDs: mbs,
		})
	}
	return out, f.curStateLocked(), nil
}

func (f *fakeJMAP) MoveEmails(_ context.Context, archiveID string, moves map[string]string) (jmap.EmailSetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emailSets++
	res := jmap.EmailSetResult{
		Updated:    make(map[string]struct{}),
		NotUpdated: make(map[string]string),
	}
	for id, targetID := range moves {
		em, ok := f.emails[id]
		if !ok || !em.mailboxes[archiveID] {
			res.NotUpdated[id] = "notFound"
			continue
		}
		delete(em.mailboxes, archiveID)
		em.mailboxes[targetID] = true
		res.Updated[id] = struct{}{}
	}
	f.stateCounter++
	st := f.curStateLocked()
	f.history = append(f.history, stateDelta{state: st})
	res.NewState = st
	return res, nil
}

func TestComputeBatchSize(t *testing.T) {
	eff, hint := ComputeBatchSize(200, false, 500)
	if eff != 500 || hint {
		t.Fatalf("unconfigured with serverMax=500: want (500, false), got (%d, %v)", eff, hint)
	}
	eff, hint = ComputeBatchSize(200, false, 0)
	if eff != 200 || hint {
		t.Fatalf("unconfigured with serverMax=0: want (200, false), got (%d, %v)", eff, hint)
	}
	eff, hint = ComputeBatchSize(100, true, 500)
	if eff != 100 || !hint {
		t.Fatalf("configured=100 with serverMax=500: want (100, true), got (%d, %v)", eff, hint)
	}
	eff, hint = ComputeBatchSize(1000, true, 300)
	if eff != 300 || hint {
		t.Fatalf("configured=1000 with serverMax=300: want (300, false), got (%d, %v)", eff, hint)
	}
}

func TestDryRunNoWritesAndNoStateAdvance(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "r1", Name: "GitHub", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/Dev/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	fake.addEmail("e1", "noreply@github.com", 1, "archive")

	cfg := config.Config{BatchSize: 2, BatchSizeConfigured: true, HistoryLimit: 50, DryRun: true}
	sr := New(cfg, fake, st, nil)

	if err := sr.RunOnce(context.Background(), ModeFull, true); err != nil {
		t.Fatalf("RunOnce dry-run: %v", err)
	}
	if fake.mailboxSets != 0 || fake.emailSets != 0 {
		t.Fatalf("dry-run must perform zero write calls, got mailboxSets=%d emailSets=%d", fake.mailboxSets, fake.emailSets)
	}
	if st.GetState().QueryState != "" {
		t.Fatalf("dry-run must not advance queryState")
	}
	status := sr.Status()
	if status.Progress.WouldMove != 1 || status.Progress.CreatedFolders != 2 {
		t.Fatalf("unexpected dry-run progress: %+v", status.Progress)
	}
}

func TestFullScanCatchesOlderEmailArchivedMidScanAndMultiLevelCreate(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "gh", Name: "GitHub", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/Dev/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	// Batch size 2: first page fetches e1 (t=10), e2 (t=20); second page fetches e3 (t=30), e4 (t=40).
	fake.addEmail("e1", "noreply@github.com", 10, "archive")
	fake.addEmail("e2", "other@example.org", 20, "archive")
	fake.addEmail("e3", "bot@ci.github.com", 30, "archive")
	fake.addEmail("e4", "other2@example.org", 40, "archive")
	// Subfolder email must never be touched even if matching rule.
	fake.addEmail("sub1", "noreply@github.com", 15, "mb-existing-sub")

	injected := false
	fake.onQueryPage = func(callNum int, f *fakeJMAP) {
		if callNum == 2 && !injected {
			injected = true
			// Simulate user archiving an OLDER email (receivedAt=5 < cursor!) mid-scan!
			f.addEmail("old-midscan", "alerts@github.com", 5, "archive")
		}
	}

	cfg := config.Config{BatchSize: 2, BatchSizeConfigured: true, HistoryLimit: 50}
	sr := New(cfg, fake, st, nil)
	if err := sr.RunOnce(context.Background(), ModeFull, false); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	// Verify multi-level folders Dev -> GitHub created once.
	if !slices.Equal(fake.createdHistory, []string{"Dev", "GitHub"}) {
		t.Fatalf("expected created mailboxes [Dev GitHub], got %v", fake.createdHistory)
	}

	// All matching emails in Archive root (including old-midscan!) must have been moved out of Archive root.
	for _, id := range []string{"e1", "e3", "old-midscan"} {
		if fake.emails[id].mailboxes["archive"] {
			t.Fatalf("expected %s to be moved out of archive root", id)
		}
	}
	// Non-matching emails stay in archive root.
	for _, id := range []string{"e2", "e4"} {
		if !fake.emails[id].mailboxes["archive"] {
			t.Fatalf("expected %s to remain in archive root", id)
		}
	}
	// Subfolder email remains untouched.
	if !fake.emails["sub1"].mailboxes["mb-existing-sub"] {
		t.Fatalf("expected subfolder email sub1 to stay untouched")
	}
}

func TestAnchorNotFoundFallbackAndFullBatchMoved(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "r1", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	// All first-page items match; force anchor error on a subsequent unmoved anchor.
	fake.addEmail("e1", "a@github.com", 1, "archive")
	fake.addEmail("e2", "b@github.com", 2, "archive")
	fake.addEmail("e3", "keep@other.org", 3, "archive")
	fake.addEmail("e4", "keep2@other.org", 4, "archive")
	fake.addEmail("e5", "c@github.com", 5, "archive")
	fake.forceAnchorErr = true

	cfg := config.Config{BatchSize: 2, BatchSizeConfigured: true, HistoryLimit: 50}
	sr := New(cfg, fake, st, nil)
	if err := sr.RunOnce(context.Background(), ModeFull, false); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	for _, id := range []string{"e1", "e2", "e5"} {
		if fake.emails[id].mailboxes["archive"] {
			t.Fatalf("expected %s to be moved", id)
		}
	}
}

func TestRulesChangeCancelsActiveScanAndRestartsFull(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "r1", Enabled: true, MatchMode: rules.MatchDomain, Pattern: "one.example", Target: "Archive/One"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	fake.addEmail("e1", "a@one.example", 1, "archive")
	fake.addEmail("e2", "b@two.example", 2, "archive")
	fake.addEmail("e3", "c@two.example", 3, "archive")

	enteredPage1 := make(chan struct{}, 1)
	releasePage1 := make(chan struct{})
	var firstDone bool

	fake.onQueryPage = func(callNum int, _ *fakeJMAP) {
		if !firstDone {
			firstDone = true
			select {
			case enteredPage1 <- struct{}{}:
			default:
			}
			<-releasePage1
		}
	}

	cfg := config.Config{BatchSize: 1, BatchSizeConfigured: true, HistoryLimit: 50}
	sr := New(cfg, fake, st, nil)
	sr.SetRootContext(context.Background())

	// Enable monitoring so rule change triggers an immediate cancel & full restart.
	sr.mu.Lock()
	sr.monitoringEnabled = true
	sr.mu.Unlock()

	sr.Trigger(ModeFull, false)
	<-enteredPage1

	// Update rules while first scan is paused mid-flight!
	newRev, changed, err := st.SaveRules([]rules.Rule{
		{ID: "r1", Enabled: true, MatchMode: rules.MatchDomain, Pattern: "one.example", Target: "Archive/One"},
		{ID: "r2", Enabled: true, MatchMode: rules.MatchDomain, Pattern: "two.example", Target: "Archive/Two"},
	})
	if err != nil || !changed {
		t.Fatalf("expected rules change saved: changed=%v err=%v", changed, err)
	}
	sr.NotifyRulesChanged()
	close(releasePage1)

	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sr.Wait(waitCtx); err != nil {
		t.Fatalf("Wait timed out: %v", err)
	}

	if st.GetState().RulesRevision != newRev {
		t.Fatalf("expected persisted rulesRevision=%d after restart, got %d", newRev, st.GetState().RulesRevision)
	}
	for _, id := range []string{"e1", "e2", "e3"} {
		if fake.emails[id].mailboxes["archive"] {
			t.Fatalf("expected %s moved after rule-triggered restart", id)
		}
	}
}

func TestReorganizeSplitsExistingSubfolderAndRespectsScope(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "hsbc", Name: "HSBC", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "hsbc.com", Target: "Archive/Bank/HSBC"},
		{ID: "cmb", Name: "CMB", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "cmbchina.com", Target: "Archive/Bank/CMB"},
		{ID: "gh", Name: "GitHub", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	fake.mailboxes = append(fake.mailboxes,
		jmap.Mailbox{ID: "bank", Name: "Bank", ParentID: "archive"},
		jmap.Mailbox{ID: "bank-hsbc", Name: "HSBC", ParentID: "bank"},
	)

	fake.addEmail("m-hsbc", "alerts@hsbc.com", 1, "bank")
	fake.addEmail("m-cmb", "service@cmbchina.com", 2, "bank")
	fake.addEmail("m-already", "notice@mail.hsbc.com", 3, "bank-hsbc")
	fake.addEmail("m-unmatched", "receipt@misc.example", 4, "bank")
	fake.addEmail("m-root-gh", "noreply@github.com", 5, "archive")
	fake.addEmail("m-inbox", "alerts@hsbc.com", 6, "inbox")

	cfg := config.Config{BatchSize: 10, BatchSizeConfigured: true, HistoryLimit: 50}
	sr := New(cfg, fake, st, nil)

	// Reject non-Archive scope.
	if err := sr.RunOnceWithScope(context.Background(), ModeReorganize, false, "INBOX"); err == nil {
		t.Fatalf("expected error for non-Archive reorganize scope")
	}

	// Dry-run scoped to Archive/Bank must perform zero writes.
	if err := sr.RunOnceWithScope(context.Background(), ModeReorganize, true, "Archive/Bank"); err != nil {
		t.Fatalf("reorganize dry-run failed: %v", err)
	}
	if fake.mailboxSets != 0 || fake.emailSets != 0 {
		t.Fatalf("expected zero writes in reorganize dry-run, got mailboxSets=%d emailSets=%d", fake.mailboxSets, fake.emailSets)
	}
	dryProg := sr.Status().Progress
	if dryProg.WouldMove != 2 || dryProg.SkippedSame != 1 || dryProg.CreatedFolders != 1 {
		t.Fatalf("unexpected reorganize dry-run progress: %+v", dryProg)
	}

	// Real reorganize scoped to Archive/Bank splits HSBC & CMB, keeps unmatched in Bank, leaves Archive root & INBOX untouched.
	if err := sr.RunOnceWithScope(context.Background(), ModeReorganize, false, "Archive/Bank"); err != nil {
		t.Fatalf("reorganize scoped failed: %v", err)
	}
	if fake.emails["m-hsbc"].mailboxes["bank"] || !fake.emails["m-hsbc"].mailboxes["bank-hsbc"] {
		t.Fatalf("expected m-hsbc moved from Bank to Bank/HSBC, got %v", fake.emails["m-hsbc"].mailboxes)
	}
	if fake.emails["m-cmb"].mailboxes["bank"] || len(fake.emails["m-cmb"].mailboxes) != 1 {
		t.Fatalf("expected m-cmb moved out of Bank into Bank/CMB, got %v", fake.emails["m-cmb"].mailboxes)
	}
	if !fake.emails["m-already"].mailboxes["bank-hsbc"] {
		t.Fatalf("expected m-already to stay in Bank/HSBC")
	}
	if !fake.emails["m-unmatched"].mailboxes["bank"] {
		t.Fatalf("expected unmatched email to remain in Bank")
	}
	if !fake.emails["m-root-gh"].mailboxes["archive"] {
		t.Fatalf("expected Archive root email to remain untouched during Archive/Bank scoped reorganize")
	}
	if !fake.emails["m-inbox"].mailboxes["inbox"] {
		t.Fatalf("expected INBOX email to NEVER be touched")
	}

	// Verify history captures source -> target metadata.
	var sawSourceTarget bool
	for _, h := range st.GetHistory() {
		if h.Result == "moved" && h.Source == "Archive/Bank" && h.Target == "Archive/Bank/HSBC" {
			sawSourceTarget = true
		}
	}
	if !sawSourceTarget {
		t.Fatalf("expected history entry with source=Archive/Bank target=Archive/Bank/HSBC")
	}
}

func TestReorganizeNonRecursiveOnlyScansSelectedFolder(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "cmb", Name: "CMB", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "cmbchina.com", Target: "Archive/Bank/CMB"},
		{ID: "gh", Name: "GitHub", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	fake.mailboxes = append(fake.mailboxes,
		jmap.Mailbox{ID: "bank", Name: "Bank", ParentID: "archive"},
		jmap.Mailbox{ID: "bank-hsbc", Name: "HSBC", ParentID: "bank"},
		jmap.Mailbox{ID: "bank-cmb", Name: "CMB", ParentID: "bank"},
		jmap.Mailbox{ID: "gh", Name: "GitHub", ParentID: "archive"},
	)

	fake.addEmail("m-bank", "service@cmbchina.com", 1, "bank")
	fake.addEmail("m-child", "service@cmbchina.com", 2, "bank-hsbc")
	fake.addEmail("m-root", "noreply@github.com", 3, "archive")
	fake.addEmail("m-bank-gh", "noreply@github.com", 4, "bank")

	sr := New(config.Config{BatchSize: 10, BatchSizeConfigured: true, HistoryLimit: 50}, fake, st, nil)

	// Non-recursive reorganize on Archive/Bank must move m-bank, leave child bank-hsbc and Archive root untouched.
	if err := sr.RunOnceWithOptions(context.Background(), ModeReorganize, false, "Archive/Bank", false); err != nil {
		t.Fatalf("non-recursive reorganize Archive/Bank failed: %v", err)
	}
	if fake.emails["m-bank"].mailboxes["bank"] || !fake.emails["m-bank"].mailboxes["bank-cmb"] {
		t.Fatalf("expected m-bank moved from Bank to Bank/CMB, got %v", fake.emails["m-bank"].mailboxes)
	}
	if !fake.emails["m-child"].mailboxes["bank-hsbc"] {
		t.Fatalf("expected child folder email m-child to remain untouched when recursive=false, got %v", fake.emails["m-child"].mailboxes)
	}
	if !fake.emails["m-root"].mailboxes["archive"] {
		t.Fatalf("expected Archive root email m-root to remain untouched, got %v", fake.emails["m-root"].mailboxes)
	}
	// Reset m-bank-gh back to bank to verify non-recursive Archive root doesn't touch it.
	if fake.emails["m-bank-gh"].mailboxes["bank"] || !fake.emails["m-bank-gh"].mailboxes["gh"] {
		t.Fatalf("expected m-bank-gh moved to Archive/GitHub, got %v", fake.emails["m-bank-gh"].mailboxes)
	}
	fake.addEmail("m-bank-gh-2", "noreply@github.com", 5, "bank")

	// Non-recursive reorganize on Archive root must move m-root, leave subfolder m-bank-gh-2 and m-child untouched.
	if err := sr.RunOnceWithOptions(context.Background(), ModeReorganize, false, "Archive", false); err != nil {
		t.Fatalf("non-recursive reorganize Archive root failed: %v", err)
	}
	if fake.emails["m-root"].mailboxes["archive"] || !fake.emails["m-root"].mailboxes["gh"] {
		t.Fatalf("expected m-root moved from Archive to Archive/GitHub, got %v", fake.emails["m-root"].mailboxes)
	}
	if !fake.emails["m-bank-gh-2"].mailboxes["bank"] {
		t.Fatalf("expected subfolder email m-bank-gh-2 to remain untouched when recursive=false on Archive root, got %v", fake.emails["m-bank-gh-2"].mailboxes)
	}
	if !fake.emails["m-child"].mailboxes["bank-hsbc"] {
		t.Fatalf("expected child folder email m-child to remain untouched when recursive=false on Archive root, got %v", fake.emails["m-child"].mailboxes)
	}
}

func TestEmptyRulesBlockScanAndMonitor(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	fake := newFakeJMAP()
	sr := New(config.Config{BatchSize: 10, HistoryLimit: 50}, fake, st, nil)

	if err := sr.StartMonitor(); err != ErrNoEnabledRules {
		t.Fatalf("expected ErrNoEnabledRules on StartMonitor, got %v", err)
	}
	if err := sr.RunOnce(context.Background(), ModeAuto, false); err != ErrNoEnabledRules {
		t.Fatalf("expected ErrNoEnabledRules on RunOnce, got %v", err)
	}
	if sr.Trigger(ModeAuto, false) {
		t.Fatalf("expected Trigger to return false when no enabled rules exist")
	}

	// Disabled-only rule list also blocks scanning.
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "off", Enabled: false, MatchMode: rules.MatchDomain, Pattern: "example.com", Target: "Archive/Ex"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}
	if err := sr.StartMonitor(); err != ErrNoEnabledRules {
		t.Fatalf("expected ErrNoEnabledRules with only disabled rules, got %v", err)
	}
}

func TestSharedArchiveRightsAndGhostFolderGuard(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	_, _, err = st.SaveRules([]rules.Rule{
		{ID: "r1", Enabled: true, MatchMode: rules.MatchDomain, Pattern: "readonly.example", Target: "Archive/ReadOnly"},
		{ID: "r2", Enabled: true, MatchMode: rules.MatchDomain, Pattern: "missing.example", Target: "Archive/Missing"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	fake := newFakeJMAP()
	// Shared restricted Archive (mayShare: false) with one writable subfolder and one read-only subfolder.
	fake.mailboxes = []jmap.Mailbox{
		{
			ID:       "archive",
			Name:     "Archive",
			Role:     "archive",
			MyRights: &jmap.MailboxRights{MayReadItems: true, MayAddItems: true, MayRemoveItems: true, MayCreateChild: true, MayShare: false},
		},
		{
			ID:       "mb-rw",
			Name:     "Writable",
			ParentID: "archive",
			MyRights: &jmap.MailboxRights{MayReadItems: true, MayAddItems: true, MayRemoveItems: true},
		},
		{
			ID:       "mb-ro",
			Name:     "ReadOnly",
			ParentID: "archive",
			MyRights: &jmap.MailboxRights{MayReadItems: true, MayAddItems: false, MayRemoveItems: false},
		},
	}
	fake.addEmail("e-ro", "a@readonly.example", 1, "archive")
	fake.addEmail("e-miss", "b@missing.example", 2, "archive")

	sr := New(config.Config{BatchSize: 10, HistoryLimit: 50}, fake, st, nil)
	if err := sr.RefreshMailboxes(context.Background()); err != nil {
		t.Fatalf("RefreshMailboxes: %v", err)
	}
	status := sr.Status()
	if !status.ArchiveSharedRestricted {
		t.Fatalf("expected ArchiveSharedRestricted=true")
	}
	if !slices.Equal(status.WritableFolders, []string{"Archive/Writable"}) {
		t.Fatalf("expected only [Archive/Writable] writable, got %v", status.WritableFolders)
	}

	// Dry-run must catch missing mayAddItems and refuse creating unshared ghost folders.
	if err := sr.RunOnce(context.Background(), ModeFull, true); err != nil {
		t.Fatalf("RunOnce dry-run: %v", err)
	}
	if fake.mailboxSets != 0 {
		t.Fatalf("must NOT create ghost mailbox when Archive is shared-restricted, got mailboxSets=%d", fake.mailboxSets)
	}
	if sr.Status().Progress.Failed != 2 {
		t.Fatalf("expected 2 failed diagnostics for read-only and missing unshared folders, got %+v", sr.Status().Progress)
	}
}

type emptyAddedQueryChangesJMAP struct {
	*fakeJMAP
}

func (e *emptyAddedQueryChangesJMAP) QueryChanges(_ context.Context, _, sinceState string, _ int) (jmap.QueryChangesResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return jmap.QueryChangesResult{
		OldQueryState: sinceState,
		NewQueryState: e.curStateLocked(),
		AddedIDs:      nil,
	}, nil
}

func (e *emptyAddedQueryChangesJMAP) GetMailboxes(context.Context) ([]jmap.Mailbox, string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make([]jmap.Mailbox, len(e.mailboxes))
	copy(cp, e.mailboxes)
	for i := range cp {
		if cp[i].ID == "archive" {
			cp[i].TotalEmails = len(e.mailboxIDsLocked("archive"))
		}
	}
	return cp, "mb1", nil
}

func TestIncrementalFallsBackWhenQueryChangesMissesAddedEmails(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	rev, _, err := st.SaveRules([]rules.Rule{
		{ID: "gh", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}
	if err := st.SaveState(store.StateFile{
		QueryState:            "s1",
		RulesRevision:         rev,
		LastArchiveTotal:      0,
		LastArchiveTotalKnown: true,
	}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	base := newFakeJMAP()
	base.mailboxes = append(base.mailboxes, jmap.Mailbox{ID: "mb-gh", Name: "GitHub", ParentID: "archive"})
	base.addEmail("e1", "noreply@github.com", 10, "archive")
	base.addEmail("e2", "bot@ci.github.com", 20, "archive")
	// Advance state past s1.
	fake := &emptyAddedQueryChangesJMAP{fakeJMAP: base}

	sr := New(config.Config{BatchSize: 10, HistoryLimit: 50}, fake, st, nil)
	if err := sr.RunOnce(context.Background(), ModeAuto, false); err != nil {
		t.Fatalf("RunOnce auto: %v", err)
	}
	if fake.emails["e1"].mailboxes["archive"] || fake.emails["e2"].mailboxes["archive"] {
		t.Fatalf("expected both emails moved despite empty QueryChanges addedIDs")
	}
	if got := st.GetState().LastArchiveTotal; got != 0 {
		t.Fatalf("expected LastArchiveTotal=0 after moving all 2 emails, got %d", got)
	}
}

type invertedRemovedQueryChangesJMAP struct {
	*fakeJMAP
	invertedIDs []string
}

func (e *invertedRemovedQueryChangesJMAP) QueryChanges(_ context.Context, _, sinceState string, _ int) (jmap.QueryChangesResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return jmap.QueryChangesResult{
		OldQueryState: sinceState,
		NewQueryState: e.curStateLocked(),
		RemovedIDs:    append([]string(nil), e.invertedIDs...),
		AddedIDs:      nil,
	}, nil
}

func (e *invertedRemovedQueryChangesJMAP) GetMailboxes(context.Context) ([]jmap.Mailbox, string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make([]jmap.Mailbox, len(e.mailboxes))
	copy(cp, e.mailboxes)
	for i := range cp {
		if cp[i].ID == "archive" {
			cp[i].TotalEmails = len(e.mailboxIDsLocked("archive"))
		}
	}
	return cp, "mb1", nil
}

func TestIncrementalHandlesStalwartRemovedInsteadOfAddedInO1(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	rev, _, err := st.SaveRules([]rules.Rule{
		{ID: "gh", Enabled: true, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com", Target: "Archive/GitHub"},
	})
	if err != nil {
		t.Fatalf("SaveRules: %v", err)
	}
	if err := st.SaveState(store.StateFile{
		QueryState:            "s1",
		RulesRevision:         rev,
		LastArchiveTotal:      1,
		LastArchiveTotalKnown: true,
	}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	base := newFakeJMAP()
	base.mailboxes = append(base.mailboxes, jmap.Mailbox{ID: "mb-gh", Name: "GitHub", ParentID: "archive"})
	base.addEmail("unmatched-old", "friend@other.example", 1, "archive")
	base.addEmail("fecuaabjav", "noreply@github.com", 2, "archive")
	fake := &invertedRemovedQueryChangesJMAP{
		fakeJMAP:    base,
		invertedIDs: []string{"fecuaabjav"},
	}

	sr := New(config.Config{BatchSize: 10, HistoryLimit: 50}, fake, st, nil)
	if err := sr.RunOnce(context.Background(), ModeAuto, false); err != nil {
		t.Fatalf("RunOnce auto: %v", err)
	}
	if fake.queryPageCalls != 0 {
		t.Fatalf("expected O(1) incremental move without full scan, got queryPageCalls=%d", fake.queryPageCalls)
	}
	if fake.emails["fecuaabjav"].mailboxes["archive"] {
		t.Fatalf("expected inverted-removed email fecuaabjav to be moved out of Archive")
	}
	if !fake.emails["unmatched-old"].mailboxes["archive"] {
		t.Fatalf("expected unmatched-old to stay in Archive")
	}
}

func TestGroupedRulesArchiveRootAndMaskedHistorySubject(t *testing.T) {
	st, err := store.Open(t.TempDir(), 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	ruleList := []rules.Rule{
		{
			ID: "skip-gh", Enabled: true, Field: rules.FieldFrom, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com",
			Action: rules.ActionSkip,
			Children: []rules.Rule{
				{
					ID: "gh-otp", Name: "OTP", Enabled: true, Field: rules.FieldSubject, MatchMode: rules.MatchSubjectContains, Pattern: "verification code",
					Action: rules.ActionMove, Target: "Archive/Security",
				},
			},
		},
		{
			ID: "keep-root", Name: "KeepRoot", Enabled: true, Field: rules.FieldFrom, MatchMode: rules.MatchDomainAndSubdomains, Pattern: "github.com",
			Action: rules.ActionMove, Target: "Archive",
		},
		{
			ID: "to-alias", Name: "Alias", Enabled: true, Field: rules.FieldTo, MatchMode: rules.MatchExactWithSubaddress, Pattern: "me@example.com",
			Action: rules.ActionMove, Target: "Archive/Alias",
		},
	}
	if _, _, err := st.SaveRuleSet(ruleList, []string{rules.SkipGroupKey, "Archive", "Archive/Alias"}); err != nil {
		t.Fatalf("SaveRuleSet: %v", err)
	}

	fake := newFakeJMAP()
	fake.mailboxes = append(fake.mailboxes,
		jmap.Mailbox{ID: "mb-sec", Name: "Security", ParentID: "archive"},
		jmap.Mailbox{ID: "mb-alias", Name: "Alias", ParentID: "archive"},
	)
	fake.addEmailMeta("e-otp", "noreply@github.com", "me@example.com", "Your verification code is 654321", 1, "archive")
	fake.addEmailMeta("e-stay", "noreply@github.com", "me@example.com", "Weekly digest", 2, "archive")
	fake.addEmailMeta("e-back", "friend@other.example", "me+news@example.com", "Hello", 3, "archive")
	fake.addEmailMeta("e-move-to-root", "noreply@github.com", "me@example.com", "Old notice", 4, "mb-alias")

	sr := New(config.Config{BatchSize: 10, HistoryLimit: 50, HistoryIncludeSubject: true}, fake, st, nil)
	if err := sr.RunOnce(context.Background(), ModeFull, false); err != nil {
		t.Fatalf("RunOnce full: %v", err)
	}

	if fake.emails["e-otp"].mailboxes["archive"] || !fake.emails["e-otp"].mailboxes["mb-sec"] {
		t.Fatalf("expected e-otp moved to Archive/Security, got %v", fake.emails["e-otp"].mailboxes)
	}
	if !fake.emails["e-stay"].mailboxes["archive"] {
		t.Fatalf("expected e-stay to remain in Archive root (skippedSame), got %v", fake.emails["e-stay"].mailboxes)
	}
	if sr.Status().Progress.SkippedSame != 1 {
		t.Fatalf("expected SkippedSame=1 for Archive root target, got %+v", sr.Status().Progress)
	}
	if !fake.emails["e-back"].mailboxes["mb-alias"] {
		t.Fatalf("expected e-back matched by To subaddress moved to Archive/Alias, got %v", fake.emails["e-back"].mailboxes)
	}

	var sawMaskedOTP bool
	for _, h := range st.GetHistory() {
		if h.RuleID == "gh-otp" {
			sawMaskedOTP = true
			if h.Field != "subject" {
				t.Fatalf("expected field=subject in history, got %q", h.Field)
			}
			if h.Subject != "Your verification code is ***" {
				t.Fatalf("expected masked subject in history, got %q", h.Subject)
			}
		}
	}
	if !sawMaskedOTP {
		t.Fatalf("expected history entry for gh-otp")
	}

	// Reorganize from Archive/Alias moves e-move-to-root back into Archive root!
	if err := sr.RunOnceWithOptions(context.Background(), ModeReorganize, false, "Archive/Alias", false); err != nil {
		t.Fatalf("reorganize Archive/Alias: %v", err)
	}
	if fake.emails["e-move-to-root"].mailboxes["mb-alias"] || !fake.emails["e-move-to-root"].mailboxes["archive"] {
		t.Fatalf("expected e-move-to-root moved back to Archive root, got %v", fake.emails["e-move-to-root"].mailboxes)
	}
}
