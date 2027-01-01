package jmap

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSecurityHardConstraintsOnWire(t *testing.T) {
	const baseURL = "https://jmap.example.test"

	c := NewClient(baseURL+"/.well-known/jmap", "", AuthOptions{BearerToken: "secret-token"})
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()

		if r.URL.Path == "/.well-known/jmap" {
			_ = json.NewEncoder(rec).Encode(map[string]any{
				"apiUrl":          baseURL + "/jmap",
				"eventSourceUrl":  baseURL + "/sse?types={types}&closeafter={closeafter}&ping={ping}",
				"primaryAccounts": map[string]string{CapMail: "acct-1"},
				"capabilities": map[string]any{
					CapCore: map[string]int{"maxObjectsInGet": 500, "maxObjectsInSet": 300},
				},
			})
			return rec.Result(), nil
		}

		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}

		var resps [][]any
		for _, mc := range req.MethodCalls {
			var method, callID string
			_ = json.Unmarshal(mc[0], &method)
			_ = json.Unmarshal(mc[2], &callID)

			switch method {
			case "Email/query":
				var args struct {
					Filter map[string]string `json:"filter"`
				}
				_ = json.Unmarshal(mc[1], &args)
				if args.Filter["inMailbox"] != "arch-id" {
					t.Fatalf("Email/query must restrict inMailbox to archive root, got %v", args.Filter)
				}
				resps = append(resps, []any{"Email/query", map[string]any{
					"queryState": "q1",
					"ids":        []string{"e1"},
				}, callID})

			case "Email/get":
				var args struct {
					Properties []string `json:"properties"`
				}
				_ = json.Unmarshal(mc[1], &args)
				wantProps := []string{"from", "to", "subject", "mailboxIds"}
				if !slices.Equal(args.Properties, wantProps) {
					t.Fatalf("Email/get MUST request strictly %v, got %v", wantProps, args.Properties)
				}
				for _, p := range args.Properties {
					switch p {
					case "bodyValues", "textBody", "htmlBody", "attachments", "bodyStructure":
						t.Fatalf("Email/get MUST never request body or attachment field %q", p)
					}
				}
				resps = append(resps, []any{"Email/get", map[string]any{
					"state": "s1",
					"list": []Email{{
						ID:         "e1",
						From:       []EmailAddress{{Email: "noreply@github.com"}},
						To:         []EmailAddress{{Email: "alice@example.com"}},
						Subject:    "Security alert",
						MailboxIDs: map[string]bool{"arch-id": true},
					}},
				}, callID})

			case "Email/set":
				var args map[string]any
				_ = json.Unmarshal(mc[1], &args)
				if _, hasDestroy := args["destroy"]; hasDestroy {
					t.Fatalf("Email/set MUST never call destroy")
				}
				updates := args["update"].(map[string]any)
				patch := updates["e1"].(map[string]any)
				if len(patch) != 2 {
					t.Fatalf("Email/set patch must update only mailboxIds keys, got %v", patch)
				}
				if patch["mailboxIds/arch-id"] != nil || patch["mailboxIds/tgt-1"] != true {
					t.Fatalf("unexpected Email/set patch: %v", patch)
				}
				resps = append(resps, []any{"Email/set", map[string]any{
					"newState": "s2",
					"updated":  map[string]any{"e1": nil},
				}, callID})
			}
		}

		_ = json.NewEncoder(rec).Encode(map[string]any{"methodResponses": resps})
		return rec.Result(), nil
	})

	sess, err := c.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if sess.ServerMaxBatch() != 300 {
		t.Fatalf("expected ServerMaxBatch=300, got %d", sess.ServerMaxBatch())
	}

	if _, err := c.QueryPageAndGet(context.Background(), QueryPageParams{ArchiveID: "arch-id", Limit: 100}); err != nil {
		t.Fatalf("QueryPageAndGet: %v", err)
	}
	if _, _, err := c.GetEmails(context.Background(), []string{"e1"}); err != nil {
		t.Fatalf("GetEmails: %v", err)
	}
	res, err := c.MoveEmails(context.Background(), "arch-id", map[string]string{"e1": "tgt-1"})
	if err != nil {
		t.Fatalf("MoveEmails: %v", err)
	}
	if _, ok := res.Updated["e1"]; !ok {
		t.Fatalf("expected e1 in Updated")
	}
}

func TestCrossHostRedirectStripsAuthorization(t *testing.T) {
	var seenAuth string
	c := NewClient("https://source.example.test/.well-known/jmap", "", AuthOptions{BearerToken: "top-secret"})
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.URL.Host == "source.example.test" {
			rec.Header().Set("Location", "https://other.example.test/session")
			rec.WriteHeader(http.StatusFound)
			return rec.Result(), nil
		}
		seenAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(rec).Encode(map[string]any{
			"apiUrl":          "https://other.example.test/jmap",
			"primaryAccounts": map[string]string{CapMail: "a1"},
		})
		return rec.Result(), nil
	})

	if _, err := c.Discover(context.Background()); err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if seenAuth != "" {
		t.Fatalf("expected Authorization header stripped on cross-host redirect, got %q", seenAuth)
	}
}

func TestEventSourceHelpers(t *testing.T) {
	u, err := ExpandEventSourceURL("https://mail.example.com/sse?types={types}&closeafter={closeafter}&ping={ping}")
	if err != nil {
		t.Fatalf("ExpandEventSourceURL: %v", err)
	}
	if u != "https://mail.example.com/sse?types=Email&closeafter=no&ping=60" {
		t.Fatalf("unexpected expanded URL: %q", u)
	}

	stream := ": keepalive\n\nevent: state\ndata: {\"changed\":{\"a1\":{\"Email\":\"s9\"}}}\n\n"
	var gotName, gotData string
	if err := ParseSSEStream(strings.NewReader(stream), func(eventName, data string) {
		gotName = eventName
		gotData = data
	}); err != nil {
		t.Fatalf("ParseSSEStream: %v", err)
	}
	if gotName != "state" || !strings.Contains(gotData, `"s9"`) {
		t.Fatalf("unexpected SSE event: name=%q data=%q", gotName, gotData)
	}
}
