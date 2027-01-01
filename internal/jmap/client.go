package jmap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	CapCore       = "urn:ietf:params:jmap:core"
	CapMail       = "urn:ietf:params:jmap:mail"
	CapMailShare  = "urn:ietf:params:jmap:mail:share"
	CapPrincipals = "urn:ietf:params:jmap:principals"

	maxResponseBytes = 32 << 20 // 32 MiB defensive cap
)

var (
	ErrAnchorNotFound         = errors.New("jmap: anchorNotFound")
	ErrCannotCalculateChanges = errors.New("jmap: cannotCalculateChanges")
	ErrTooManyChanges         = errors.New("jmap: tooManyChanges")
	ErrArchiveNotFound        = errors.New("jmap: archive mailbox not found")
)

type MethodError struct {
	Method      string
	Type        string
	Description string
}

func (e *MethodError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("jmap %s error (%s): %s", e.Method, e.Type, e.Description)
	}
	return fmt.Sprintf("jmap %s error (%s)", e.Method, e.Type)
}

type SessionAccount struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsPersonal bool   `json:"isPersonal"`
	IsReadOnly bool   `json:"isReadOnly"`
}

type Session struct {
	APIURL             string
	EventSourceURL     string
	AccountID          string
	PrimaryMailAccount string
	Accounts           []SessionAccount
	MaxObjectsInGet    int
	MaxObjectsInSet    int
}

// ServerMaxBatch returns the minimum positive limit between maxObjectsInGet and maxObjectsInSet, or 0 if unspecified.
func (s Session) ServerMaxBatch() int {
	switch {
	case s.MaxObjectsInGet > 0 && s.MaxObjectsInSet > 0:
		if s.MaxObjectsInGet < s.MaxObjectsInSet {
			return s.MaxObjectsInGet
		}
		return s.MaxObjectsInSet
	case s.MaxObjectsInGet > 0:
		return s.MaxObjectsInGet
	case s.MaxObjectsInSet > 0:
		return s.MaxObjectsInSet
	default:
		return 0
	}
}

type MailboxRights struct {
	MayReadItems   bool `json:"mayReadItems"`
	MayAddItems    bool `json:"mayAddItems"`
	MayRemoveItems bool `json:"mayRemoveItems"`
	MayCreateChild bool `json:"mayCreateChild"`
	MaySetSeen     bool `json:"maySetSeen"`
	MaySetKeywords bool `json:"maySetKeywords"`
	MayDelete      bool `json:"mayDelete"`
	MayRename      bool `json:"mayRename"`
	MayShare       bool `json:"mayShare"`
	MayAdmin       bool `json:"mayAdmin"`
}

type Mailbox struct {
	ID          string                    `json:"id"`
	Name        string                    `json:"name"`
	ParentID    string                    `json:"parentId"`
	Role        string                    `json:"role"`
	TotalEmails int                       `json:"totalEmails"`
	MyRights    *MailboxRights            `json:"myRights,omitempty"`
	ShareWith   map[string]*MailboxRights `json:"shareWith,omitempty"`
}

type EmailAddress struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type Email struct {
	ID         string          `json:"id"`
	From       []EmailAddress  `json:"from"`
	To         []EmailAddress  `json:"to"`
	Subject    string          `json:"subject"`
	MailboxIDs map[string]bool `json:"mailboxIds"`
}

func (e Email) FromEmails() []string {
	out := make([]string, 0, len(e.From))
	for _, a := range e.From {
		if a.Email != "" {
			out = append(out, a.Email)
		}
	}
	return out
}

func (e Email) ToEmails() []string {
	out := make([]string, 0, len(e.To))
	for _, a := range e.To {
		if a.Email != "" {
			out = append(out, a.Email)
		}
	}
	return out
}

type QueryPageParams struct {
	ArchiveID    string
	Limit        int
	Position     int
	Anchor       string
	AnchorOffset int
}

type QueryPageResult struct {
	QueryState string
	EmailState string
	IDs        []string
	Emails     []Email
}

type QueryChangesResult struct {
	OldQueryState string
	NewQueryState string
	AddedIDs      []string
	RemovedIDs    []string
}

type EmailSetResult struct {
	NewState   string
	Updated    map[string]struct{}
	NotUpdated map[string]string
}

type AuthOptions struct {
	BearerToken string
	Username    string
	AppPassword string
}

type Client struct {
	sessionURL string
	accountID  string
	auth       AuthOptions
	httpClient *http.Client
	sseClient  *http.Client

	mu      sync.RWMutex
	session Session
}

func NewClient(sessionURL, accountID string, auth AuthOptions) *Client {
	redirectPolicy := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("blocked redirect to unsupported scheme %q", req.URL.Scheme)
		}
		orig := via[0].URL
		if !strings.EqualFold(req.URL.Host, orig.Host) || (orig.Scheme == "https" && req.URL.Scheme != "https") {
			req.Header.Del("Authorization")
		}
		return nil
	}

	baseTransport := http.DefaultTransport.(*http.Transport).Clone()
	baseTransport.DialContext = newHardenedDialer().DialContext
	baseTransport.ResponseHeaderTimeout = 30 * time.Second

	return &Client{
		sessionURL: sessionURL,
		accountID:  accountID,
		auth:       auth,
		httpClient: &http.Client{
			Timeout:       60 * time.Second,
			Transport:     baseTransport,
			CheckRedirect: redirectPolicy,
		},
		sseClient: &http.Client{
			Transport:     baseTransport,
			CheckRedirect: redirectPolicy,
		},
	}
}

func (c *Client) applyAuth(req *http.Request) {
	if c.auth.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.auth.BearerToken)
	} else if c.auth.Username != "" {
		req.SetBasicAuth(c.auth.Username, c.auth.AppPassword)
	}
}

func (c *Client) Session() Session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session
}

func (c *Client) Discover(ctx context.Context) (Session, error) {
	parsedURL, err := ValidateExternalURL(c.sessionURL)
	if err != nil {
		return Session{}, fmt.Errorf("invalid jmap session URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return Session{}, err
	}
	req.Header.Set("Accept", "application/json")
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Session{}, fmt.Errorf("fetch jmap session: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return Session{}, fmt.Errorf("jmap session HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		APIURL          string            `json:"apiUrl"`
		EventSourceURL  string            `json:"eventSourceUrl"`
		PrimaryAccounts map[string]string `json:"primaryAccounts"`
		Accounts        map[string]struct {
			Name       string `json:"name"`
			IsPersonal bool   `json:"isPersonal"`
			IsReadOnly bool   `json:"isReadOnly"`
		} `json:"accounts"`
		Capabilities map[string]struct {
			MaxObjectsInGet int `json:"maxObjectsInGet"`
			MaxObjectsInSet int `json:"maxObjectsInSet"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&raw); err != nil {
		return Session{}, fmt.Errorf("decode jmap session: %w", err)
	}
	if raw.APIURL == "" {
		return Session{}, errors.New("jmap session missing apiUrl")
	}

	acct := c.accountID
	if acct == "" {
		acct = raw.PrimaryAccounts[CapMail]
	}
	if acct == "" && len(raw.Accounts) > 0 {
		for id := range raw.Accounts {
			if acct == "" || id < acct {
				acct = id
			}
		}
	}
	if acct == "" {
		return Session{}, fmt.Errorf("jmap session missing primaryAccounts[%s]", CapMail)
	}

	accounts := make([]SessionAccount, 0, len(raw.Accounts))
	for id, a := range raw.Accounts {
		name := a.Name
		if name == "" {
			name = id
		}
		accounts = append(accounts, SessionAccount{
			ID:         id,
			Name:       name,
			IsPersonal: a.IsPersonal,
			IsReadOnly: a.IsReadOnly,
		})
	}

	coreCap := raw.Capabilities[CapCore]
	sess := Session{
		APIURL:             raw.APIURL,
		EventSourceURL:     raw.EventSourceURL,
		AccountID:          acct,
		PrimaryMailAccount: raw.PrimaryAccounts[CapMail],
		Accounts:           accounts,
		MaxObjectsInGet:    coreCap.MaxObjectsInGet,
		MaxObjectsInSet:    coreCap.MaxObjectsInSet,
	}

	c.mu.Lock()
	c.session = sess
	c.mu.Unlock()
	return sess, nil
}

func (c *Client) ensureSession(ctx context.Context) (Session, error) {
	sess := c.Session()
	if sess.APIURL != "" && sess.AccountID != "" {
		return sess, nil
	}
	return c.Discover(ctx)
}

type jmapRequest struct {
	Using       []string `json:"using"`
	MethodCalls [][]any  `json:"methodCalls"`
}

type jmapResponse struct {
	MethodResponses []json.RawMessage `json:"methodResponses"`
	SessionState    string            `json:"sessionState"`
}

func (c *Client) call(ctx context.Context, calls [][]any) ([]parsedMethodResp, error) {
	return c.callWithUsing(ctx, []string{CapCore, CapMail}, calls)
}

func (c *Client) callWithUsing(ctx context.Context, using []string, calls [][]any) ([]parsedMethodResp, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return nil, err
	}

	payload, err := json.Marshal(jmapRequest{
		Using:       using,
		MethodCalls: calls,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sess.APIURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("jmap api HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var jr jmapResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&jr); err != nil {
		return nil, fmt.Errorf("decode jmap response: %w", err)
	}

	out := make([]parsedMethodResp, 0, len(jr.MethodResponses))
	for _, raw := range jr.MethodResponses {
		var tuple []json.RawMessage
		if err := json.Unmarshal(raw, &tuple); err != nil || len(tuple) != 3 {
			return nil, errors.New("invalid jmap methodResponse tuple")
		}
		var name, callID string
		if err := json.Unmarshal(tuple[0], &name); err != nil {
			return nil, errors.New("invalid jmap method name")
		}
		if err := json.Unmarshal(tuple[2], &callID); err != nil {
			return nil, errors.New("invalid jmap callId")
		}
		out = append(out, parsedMethodResp{
			Name:   name,
			Args:   tuple[1],
			CallID: callID,
		})
	}
	return out, nil
}

type parsedMethodResp struct {
	Name   string
	Args   json.RawMessage
	CallID string
}

func decodeMethodError(method string, args json.RawMessage) error {
	var me struct {
		Type        string `json:"type"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(args, &me)
	switch me.Type {
	case "anchorNotFound":
		return ErrAnchorNotFound
	case "cannotCalculateChanges":
		return ErrCannotCalculateChanges
	case "tooManyChanges":
		return ErrTooManyChanges
	default:
		return &MethodError{Method: method, Type: me.Type, Description: me.Description}
	}
}

// GetMailboxes returns all mailboxes for the active mail account and the mailbox state.
func (c *Client) GetMailboxes(ctx context.Context) ([]Mailbox, string, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return nil, "", err
	}

	resps, err := c.call(ctx, [][]any{
		{"Mailbox/get", map[string]any{
			"accountId":  sess.AccountID,
			"properties": []string{"id", "name", "parentId", "role", "totalEmails", "myRights"},
		}, "m0"},
	})
	if err != nil {
		return nil, "", err
	}
	if len(resps) != 1 {
		return nil, "", errors.New("unexpected Mailbox/get response count")
	}
	if resps[0].Name == "error" {
		return nil, "", decodeMethodError("Mailbox/get", resps[0].Args)
	}
	if resps[0].Name != "Mailbox/get" {
		return nil, "", fmt.Errorf("unexpected method response %q", resps[0].Name)
	}

	var parsed struct {
		State string    `json:"state"`
		List  []Mailbox `json:"list"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return nil, "", fmt.Errorf("decode Mailbox/get: %w", err)
	}
	return parsed.List, parsed.State, nil
}

// FindArchive locates the Archive root mailbox (prefers role=="archive", then root named "Archive").
func FindArchive(mailboxes []Mailbox) (Mailbox, error) {
	for _, mb := range mailboxes {
		if strings.EqualFold(mb.Role, "archive") {
			return mb, nil
		}
	}
	for _, mb := range mailboxes {
		if mb.ParentID == "" && mb.Name == "Archive" {
			return mb, nil
		}
	}
	for _, mb := range mailboxes {
		if mb.Name == "Archive" {
			return mb, nil
		}
	}
	return Mailbox{}, ErrArchiveNotFound
}

// CreateMailbox creates a single child mailbox under parentID.
func (c *Client) CreateMailbox(ctx context.Context, parentID, name string) (Mailbox, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return Mailbox{}, err
	}

	const createKey = "new"
	resps, err := c.call(ctx, [][]any{
		{"Mailbox/set", map[string]any{
			"accountId": sess.AccountID,
			"create": map[string]any{
				createKey: map[string]any{
					"name":         name,
					"parentId":     parentID,
					"isSubscribed": true,
				},
			},
		}, "mb0"},
	})
	if err != nil {
		return Mailbox{}, err
	}
	if len(resps) != 1 {
		return Mailbox{}, errors.New("unexpected Mailbox/set response count")
	}
	if resps[0].Name == "error" {
		return Mailbox{}, decodeMethodError("Mailbox/set", resps[0].Args)
	}
	var parsed struct {
		Created map[string]struct {
			ID string `json:"id"`
		} `json:"created"`
		NotCreated map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"notCreated"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return Mailbox{}, fmt.Errorf("decode Mailbox/set: %w", err)
	}
	if nc, ok := parsed.NotCreated[createKey]; ok {
		return Mailbox{}, &MethodError{Method: "Mailbox/set", Type: nc.Type, Description: nc.Description}
	}
	cr, ok := parsed.Created[createKey]
	if !ok || cr.ID == "" {
		return Mailbox{}, errors.New("Mailbox/set did not return created id")
	}
	return Mailbox{ID: cr.ID, Name: name, ParentID: parentID}, nil
}

// GetArchiveQueryState returns the current Email/query state for the Archive root (limit=0).
func (c *Client) GetArchiveQueryState(ctx context.Context, archiveID string) (string, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return "", err
	}

	resps, err := c.call(ctx, [][]any{
		{"Email/query", map[string]any{
			"accountId": sess.AccountID,
			"filter":    map[string]any{"inMailbox": archiveID},
			"sort":      []map[string]any{{"property": "receivedAt", "isAscending": true}},
			"limit":     0,
		}, "q0"},
	})
	if err != nil {
		return "", err
	}
	if len(resps) != 1 {
		return "", errors.New("unexpected Email/query response count")
	}
	if resps[0].Name == "error" {
		return "", decodeMethodError("Email/query", resps[0].Args)
	}
	var parsed struct {
		QueryState string `json:"queryState"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return "", fmt.Errorf("decode Email/query: %w", err)
	}
	return parsed.QueryState, nil
}

// QueryPageAndGet chains Email/query and Email/get (via #ids result reference) in a single HTTP request.
// HARD CONSTRAINT: Email/get strictly requests only ["from", "to", "subject", "mailboxIds"] (never body/HTML/attachments).
func (c *Client) QueryPageAndGet(ctx context.Context, p QueryPageParams) (QueryPageResult, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return QueryPageResult{}, err
	}

	queryArgs := map[string]any{
		"accountId": sess.AccountID,
		"filter":    map[string]any{"inMailbox": p.ArchiveID},
		"sort":      []map[string]any{{"property": "receivedAt", "isAscending": true}},
		"limit":     p.Limit,
	}
	if p.Anchor != "" {
		queryArgs["anchor"] = p.Anchor
		queryArgs["anchorOffset"] = p.AnchorOffset
	} else {
		queryArgs["position"] = p.Position
	}

	getArgs := map[string]any{
		"accountId": sess.AccountID,
		"#ids": map[string]any{
			"resultOf": "q0",
			"name":     "Email/query",
			"path":     "/ids",
		},
		"properties": []string{"from", "to", "subject", "mailboxIds"},
	}

	resps, err := c.call(ctx, [][]any{
		{"Email/query", queryArgs, "q0"},
		{"Email/get", getArgs, "g0"},
	})
	if err != nil {
		return QueryPageResult{}, err
	}
	if len(resps) < 1 {
		return QueryPageResult{}, errors.New("unexpected chained query response count")
	}
	if resps[0].Name == "error" {
		return QueryPageResult{}, decodeMethodError("Email/query", resps[0].Args)
	}

	var qParsed struct {
		QueryState string   `json:"queryState"`
		IDs        []string `json:"ids"`
	}
	if err := json.Unmarshal(resps[0].Args, &qParsed); err != nil {
		return QueryPageResult{}, fmt.Errorf("decode Email/query: %w", err)
	}

	out := QueryPageResult{
		QueryState: qParsed.QueryState,
		IDs:        qParsed.IDs,
	}
	if len(qParsed.IDs) == 0 {
		return out, nil
	}
	if len(resps) < 2 {
		return QueryPageResult{}, errors.New("missing Email/get chained response")
	}
	if resps[1].Name == "error" {
		return QueryPageResult{}, decodeMethodError("Email/get", resps[1].Args)
	}

	var gParsed struct {
		State string  `json:"state"`
		List  []Email `json:"list"`
	}
	if err := json.Unmarshal(resps[1].Args, &gParsed); err != nil {
		return QueryPageResult{}, fmt.Errorf("decode Email/get: %w", err)
	}
	out.EmailState = gParsed.State
	out.Emails = gParsed.List
	return out, nil
}

// QueryChanges fetches IDs added to Archive root since sinceQueryState.
func (c *Client) QueryChanges(ctx context.Context, archiveID, sinceQueryState string, maxChanges int) (QueryChangesResult, error) {
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return QueryChangesResult{}, err
	}

	args := map[string]any{
		"accountId":       sess.AccountID,
		"filter":          map[string]any{"inMailbox": archiveID},
		"sort":            []map[string]any{{"property": "receivedAt", "isAscending": true}},
		"sinceQueryState": sinceQueryState,
	}
	if maxChanges > 0 {
		args["maxChanges"] = maxChanges
	}

	resps, err := c.call(ctx, [][]any{
		{"Email/queryChanges", args, "qc0"},
	})
	if err != nil {
		return QueryChangesResult{}, err
	}
	if len(resps) != 1 {
		return QueryChangesResult{}, errors.New("unexpected Email/queryChanges response count")
	}
	if resps[0].Name == "error" {
		return QueryChangesResult{}, decodeMethodError("Email/queryChanges", resps[0].Args)
	}

	var parsed struct {
		OldQueryState string   `json:"oldQueryState"`
		NewQueryState string   `json:"newQueryState"`
		Removed       []string `json:"removed"`
		Added         []struct {
			ID    string `json:"id"`
			Index int    `json:"index"`
		} `json:"added"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return QueryChangesResult{}, fmt.Errorf("decode Email/queryChanges: %w", err)
	}

	added := make([]string, 0, len(parsed.Added))
	for _, a := range parsed.Added {
		if a.ID != "" {
			added = append(added, a.ID)
		}
	}
	return QueryChangesResult{
		OldQueryState: parsed.OldQueryState,
		NewQueryState: parsed.NewQueryState,
		AddedIDs:      added,
		RemovedIDs:    parsed.Removed,
	}, nil
}

// GetEmails fetches ONLY ["from", "to", "subject", "mailboxIds"] for the specified email IDs (never body/HTML/attachments).
func (c *Client) GetEmails(ctx context.Context, ids []string) ([]Email, string, error) {
	if len(ids) == 0 {
		return nil, "", nil
	}
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return nil, "", err
	}

	resps, err := c.call(ctx, [][]any{
		{"Email/get", map[string]any{
			"accountId":  sess.AccountID,
			"ids":        ids,
			"properties": []string{"from", "to", "subject", "mailboxIds"},
		}, "g0"},
	})
	if err != nil {
		return nil, "", err
	}
	if len(resps) != 1 {
		return nil, "", errors.New("unexpected Email/get response count")
	}
	if resps[0].Name == "error" {
		return nil, "", decodeMethodError("Email/get", resps[0].Args)
	}

	var parsed struct {
		State string  `json:"state"`
		List  []Email `json:"list"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return nil, "", fmt.Errorf("decode Email/get: %w", err)
	}
	return parsed.List, parsed.State, nil
}

// MoveEmails updates ONLY mailboxIds (removing archiveID and adding targetID).
// It never modifies keywords and never calls destroy.
func (c *Client) MoveEmails(ctx context.Context, archiveID string, moves map[string]string) (EmailSetResult, error) {
	res := EmailSetResult{
		Updated:    make(map[string]struct{}),
		NotUpdated: make(map[string]string),
	}
	if len(moves) == 0 {
		return res, nil
	}
	sess, err := c.ensureSession(ctx)
	if err != nil {
		return res, err
	}

	escArchive := escapeJSONPointer(archiveID)
	updates := make(map[string]map[string]any, len(moves))
	for emailID, targetID := range moves {
		if targetID == "" || targetID == archiveID {
			continue
		}
		escTarget := escapeJSONPointer(targetID)
		updates[emailID] = map[string]any{
			"mailboxIds/" + escArchive: nil,
			"mailboxIds/" + escTarget:  true,
		}
	}
	if len(updates) == 0 {
		return res, nil
	}

	resps, err := c.call(ctx, [][]any{
		{"Email/set", map[string]any{
			"accountId": sess.AccountID,
			"update":    updates,
		}, "s0"},
	})
	if err != nil {
		return res, err
	}
	if len(resps) != 1 {
		return res, errors.New("unexpected Email/set response count")
	}
	if resps[0].Name == "error" {
		return res, decodeMethodError("Email/set", resps[0].Args)
	}

	var parsed struct {
		NewState   string `json:"newState"`
		Updated    map[string]json.RawMessage `json:"updated"`
		NotUpdated map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"notUpdated"`
	}
	if err := json.Unmarshal(resps[0].Args, &parsed); err != nil {
		return res, fmt.Errorf("decode Email/set: %w", err)
	}
	res.NewState = parsed.NewState
	for id := range parsed.Updated {
		res.Updated[id] = struct{}{}
	}
	for id, e := range parsed.NotUpdated {
		if e.Description != "" {
			res.NotUpdated[id] = e.Type + ": " + e.Description
		} else {
			res.NotUpdated[id] = e.Type
		}
	}
	return res, nil
}

func escapeJSONPointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}
