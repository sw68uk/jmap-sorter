package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/rules"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
)

type stubSuggestJMAP struct {
	mailboxes []jmap.Mailbox
	emails    []jmap.Email
}

func (s *stubSuggestJMAP) Discover(context.Context) (jmap.Session, error) {
	return jmap.Session{APIURL: "http://stub/jmap", AccountID: "a1", MaxObjectsInGet: 100, MaxObjectsInSet: 100}, nil
}
func (s *stubSuggestJMAP) Session() jmap.Session {
	return jmap.Session{APIURL: "http://stub/jmap", AccountID: "a1", MaxObjectsInGet: 100, MaxObjectsInSet: 100}
}
func (s *stubSuggestJMAP) GetMailboxes(context.Context) ([]jmap.Mailbox, string, error) {
	return s.mailboxes, "mb1", nil
}
func (s *stubSuggestJMAP) CreateMailbox(context.Context, string, string) (jmap.Mailbox, error) {
	return jmap.Mailbox{}, nil
}
func (s *stubSuggestJMAP) GetArchiveQueryState(context.Context, string) (string, error) {
	return "q1", nil
}
func (s *stubSuggestJMAP) QueryPageAndGet(_ context.Context, p jmap.QueryPageParams) (jmap.QueryPageResult, error) {
	var matching []jmap.Email
	for _, em := range s.emails {
		if em.MailboxIDs[p.ArchiveID] {
			matching = append(matching, em)
		}
	}
	if p.Position >= len(matching) {
		return jmap.QueryPageResult{QueryState: "q1", EmailState: "e1"}, nil
	}
	end := min(p.Position+p.Limit, len(matching))
	page := matching[p.Position:end]
	ids := make([]string, len(page))
	for i, em := range page {
		ids[i] = em.ID
	}
	return jmap.QueryPageResult{QueryState: "q1", EmailState: "e1", IDs: ids, Emails: page}, nil
}
func (s *stubSuggestJMAP) QueryChanges(context.Context, string, string, int) (jmap.QueryChangesResult, error) {
	return jmap.QueryChangesResult{NewQueryState: "q1"}, nil
}
func (s *stubSuggestJMAP) GetEmails(context.Context, []string) ([]jmap.Email, string, error) {
	return nil, "e1", nil
}
func (s *stubSuggestJMAP) MoveEmails(context.Context, string, map[string]string) (jmap.EmailSetResult, error) {
	return jmap.EmailSetResult{}, nil
}

func TestSuggestionsEndpointsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	authMgr, creds, err := auth.Init(dir, false)
	if err != nil {
		t.Fatalf("auth.Init: %v", err)
	}
	if err := authMgr.SetCredentialsOnboarding(creds.Username, creds.Password); err != nil {
		t.Fatalf("SetCredentialsOnboarding: %v", err)
	}
	st, err := store.Open(dir, 50)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	fake := &stubSuggestJMAP{
		mailboxes: []jmap.Mailbox{
			{ID: "inbox", Name: "INBOX", Role: "inbox"},
			{ID: "arch", Name: "Archive", Role: "archive"},
			{ID: "sec", Name: "Security", ParentID: "arch"},
		},
		emails: []jmap.Email{
			{
				ID:         "e1",
				From:       []jmap.EmailAddress{{Email: "noreply@github.com"}},
				To:         []jmap.EmailAddress{{Email: "alice@example.com"}},
				Subject:    "Your verification code is 998877",
				MailboxIDs: map[string]bool{"arch": true},
			},
			{
				ID:         "e2",
				From:       []jmap.EmailAddress{{Email: "noreply@github.com"}},
				To:         []jmap.EmailAddress{{Email: "alice@example.com"}},
				Subject:    "Your verification code is 112233",
				MailboxIDs: map[string]bool{"arch": true},
			},
			{
				ID:         "in1",
				From:       []jmap.EmailAddress{{Email: "secret@inbox.example"}},
				MailboxIDs: map[string]bool{"inbox": true},
			},
		},
	}
	sr := sorter.New(config.Config{BatchSize: 50, HistoryLimit: 50}, fake, st, nil)
	if err := sr.RefreshMailboxes(context.Background()); err != nil {
		t.Fatalf("RefreshMailboxes: %v", err)
	}
	srv, err := NewServer(authMgr, st, sr, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Login
	loginBody, _ := json.Marshal(map[string]string{"username": creds.Username, "password": creds.Password})
	loginReq := httptest.NewRequest(http.MethodPost, "http://example.local/api/login", bytes.NewReader(loginBody))
	loginReq.Host = "example.local"
	loginReq.Header.Set("Origin", "http://example.local")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	sc := loginRec.Result().Cookies()[0]

	doPost := func(path string, payload any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "http://example.local"+path, bytes.NewReader(b))
		req.Host = "example.local"
		req.Header.Set("Origin", "http://example.local")
		req.AddCookie(sc)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Reject INBOX scope.
	if rec := doPost("/api/suggestions/session", map[string]any{"sourcePath": "INBOX"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for INBOX scope, got %d %s", rec.Code, rec.Body.String())
	}

	// Create session for Archive.
	sessRec := doPost("/api/suggestions/session", map[string]any{"sourcePath": "Archive", "recursive": true, "maxEmails": 100})
	if sessRec.Code != http.StatusOK {
		t.Fatalf("create session failed: %d %s", sessRec.Code, sessRec.Body.String())
	}
	var sessResp struct {
		SessionID    string `json:"sessionId"`
		SampledCount int    `json:"sampledCount"`
	}
	_ = json.Unmarshal(sessRec.Body.Bytes(), &sessResp)
	if sessResp.SampledCount != 2 {
		t.Fatalf("expected 2 sampled Archive emails (INBOX excluded), got %d", sessResp.SampledCount)
	}

	// Query top candidates.
	qRec := doPost("/api/suggestions/query", map[string]any{"sessionId": sessResp.SessionID, "field": "from", "offset": 0, "limit": 3})
	if qRec.Code != http.StatusOK {
		t.Fatalf("query failed: %d %s", qRec.Code, qRec.Body.String())
	}
	if !strings.Contains(qRec.Body.String(), `"noreply@github.com"`) {
		t.Fatalf("expected noreply@github.com candidate, got %s", qRec.Body.String())
	}

	// Preview masks OTP codes.
	pRec := doPost("/api/suggestions/preview", map[string]any{
		"sessionId": sessResp.SessionID,
		"candidate": map[string]any{"field": "from", "matchMode": "exact", "pattern": "noreply@github.com"},
	})
	if pRec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", pRec.Code, pRec.Body.String())
	}
	if strings.Contains(pRec.Body.String(), "998877") || strings.Contains(pRec.Body.String(), "112233") || !strings.Contains(pRec.Body.String(), "***") {
		t.Fatalf("expected OTP masked in preview response, got %s", pRec.Body.String())
	}

	// Save nested suggestion as production rule.
	saveRec := doPost("/api/suggestions/save", map[string]any{
		"rule": rules.Rule{
			Name:      "GitHub OTP",
			Enabled:   true,
			Field:     rules.FieldFrom,
			MatchMode: rules.MatchExact,
			Pattern:   "noreply@github.com",
			Action:    rules.ActionSkip,
			Children: []rules.Rule{
				{
					Enabled:   true,
					Field:     rules.FieldSubject,
					MatchMode: rules.MatchSubjectPrefix,
					Pattern:   "your verification code is",
					Action:    rules.ActionMove,
					Target:    "Archive/Security",
				},
			},
		},
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save failed: %d %s", saveRec.Code, saveRec.Body.String())
	}
	_, savedRules := st.GetRules()
	if len(savedRules) != 1 || savedRules[0].Action != rules.ActionSkip || len(savedRules[0].Children) != 1 {
		t.Fatalf("unexpected saved rules: %+v", savedRules)
	}
}
