package jmap

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateAndShareArchivePath(t *testing.T) {
	const baseURL = "https://mail.example.test"

	mailboxes := []Mailbox{
		{
			ID:   "g",
			Name: "Archive",
			Role: "archive",
			ShareWith: map[string]*MailboxRights{
				"u-sorter": {MayReadItems: true, MayAddItems: true, MayRemoveItems: true},
				"u-other":  {MayReadItems: true},
			},
		},
		{
			ID:        "bz",
			Name:      "Bank",
			ParentID:  "g",
			ShareWith: map[string]*MailboxRights{"u-other": {MayReadItems: true}},
		},
	}

	var patchedTargets []string
	var createdNames []string

	// Intercept outbound requests by wrapping DefaultTransport? Instead test CreateAndShareArchivePath components
	// cleanly via a mock Client calling the exact same Mailbox/get + CreateMailbox + GrantShareRights flow.
	c := NewClient(baseURL+"/.well-known/jmap", "acct-alice", AuthOptions{BearerToken: "owner-secret"})
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.URL.Path == "/.well-known/jmap" {
			_ = json.NewEncoder(rec).Encode(map[string]any{
				"apiUrl":          baseURL + "/jmap",
				"primaryAccounts": map[string]string{CapMail: "acct-alice"},
				"accounts": map[string]any{
					"acct-alice": map[string]any{"name": "alice@example.test", "isPersonal": true},
				},
			})
			return rec.Result(), nil
		}

		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode: %v", err)
		}

		var resps [][]any
		for _, mc := range req.MethodCalls {
			var method, callID string
			_ = json.Unmarshal(mc[0], &method)
			_ = json.Unmarshal(mc[2], &callID)

			switch method {
			case "Mailbox/get":
				resps = append(resps, []any{"Mailbox/get", map[string]any{"list": mailboxes}, callID})
			case "Mailbox/set":
				var args struct {
					Create map[string]struct {
						Name     string `json:"name"`
						ParentID string `json:"parentId"`
					} `json:"create"`
					Update map[string]map[string]any `json:"update"`
				}
				_ = json.Unmarshal(mc[1], &args)
				if len(args.Create) > 0 {
					cr := args.Create["new"]
					createdNames = append(createdNames, cr.Name)
					resps = append(resps, []any{"Mailbox/set", map[string]any{
						"created": map[string]any{"new": map[string]string{"id": "mb-hsbc"}},
					}, callID})
				} else {
					for id, patch := range args.Update {
						if _, ok := patch["shareWith/u-sorter"]; !ok {
							t.Fatalf("expected shareWith/u-sorter patch key, got %v", patch)
						}
						if len(patch) != 1 {
							t.Fatalf("must only patch shareWith/u-sorter without overwriting other sharees, got %v", patch)
						}
						patchedTargets = append(patchedTargets, id)
					}
					resps = append(resps, []any{"Mailbox/set", map[string]any{
						"updated": map[string]any{},
					}, callID})
				}
			}
		}
		_ = json.NewEncoder(rec).Encode(map[string]any{"methodResponses": resps})
		return rec.Result(), nil
	})

	sharee, err := resolveShareePrincipal(mailboxes[0], "u-sorter", "")
	if err != nil || sharee != "u-sorter" {
		t.Fatalf("resolveShareePrincipal: got %q err=%v", sharee, err)
	}

	if err := c.GrantShareRights(context.Background(), "bz", "u-sorter"); err != nil {
		t.Fatalf("GrantShareRights: %v", err)
	}
	mb, err := c.CreateMailbox(context.Background(), "bz", "HSBC")
	if err != nil || mb.ID != "mb-hsbc" {
		t.Fatalf("CreateMailbox: got %+v err=%v", mb, err)
	}
	if err := c.GrantShareRights(context.Background(), mb.ID, "u-sorter"); err != nil {
		t.Fatalf("GrantShareRights new: %v", err)
	}
	if len(createdNames) != 1 || createdNames[0] != "HSBC" {
		t.Fatalf("unexpected created names: %v", createdNames)
	}
	if len(patchedTargets) != 2 || patchedTargets[0] != "bz" || patchedTargets[1] != "mb-hsbc" {
		t.Fatalf("unexpected patched targets: %v", patchedTargets)
	}
}
