package jmap

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	EventSourceConnected   = "connected"
	EventSourceConnecting  = "connecting"
	EventSourceUnsupported = "unsupported"
	EventSourceDisabled    = "disabled"
)

var ErrEventSourceUnsupported = errors.New("jmap: eventSource unsupported")

// ExpandEventSourceURL expands the RFC 8620 §7.3 URI template for Email state changes.
func ExpandEventSourceURL(tmpl string) (string, error) {
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		return "", ErrEventSourceUnsupported
	}
	r := strings.NewReplacer(
		"{types}", url.QueryEscape("Email"),
		"{closeafter}", url.QueryEscape("no"),
		"{ping}", "60",
	)
	expanded := r.Replace(tmpl)
	if strings.Contains(expanded, "{") {
		return "", fmt.Errorf("unsupported eventSourceUrl template %q", tmpl)
	}
	u, err := url.Parse(expanded)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid expanded eventSourceUrl %q", expanded)
	}
	return expanded, nil
}

// RunEventSource maintains a reconnecting SSE connection until ctx is canceled or the server does not support it.
func (c *Client) RunEventSource(
	ctx context.Context,
	onStatus func(status string),
	onEmailState func(newState string),
) {
	backoff := 2 * time.Second
	const maxBackoff = 2 * time.Minute

	for {
		if ctx.Err() != nil {
			return
		}
		onStatus(EventSourceConnecting)

		sess, err := c.ensureSession(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		sseURL, err := ExpandEventSourceURL(sess.EventSourceURL)
		if err != nil {
			onStatus(EventSourceUnsupported)
			return
		}

		started := time.Now()
		err = c.streamEventSourceOnce(ctx, sseURL, sess.AccountID, func() {
			onStatus(EventSourceConnected)
		}, onEmailState)
		if errors.Is(err, ErrEventSourceUnsupported) {
			onStatus(EventSourceUnsupported)
			return
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 30*time.Second {
			backoff = 2 * time.Second
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *Client) streamEventSourceOnce(
	ctx context.Context,
	sseURL string,
	accountID string,
	onConnected func(),
	onEmailState func(newState string),
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sseURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	c.applyAuth(req)

	resp, err := c.sseClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return ErrEventSourceUnsupported
	default:
		return fmt.Errorf("eventSource HTTP %d", resp.StatusCode)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		return ErrEventSourceUnsupported
	}

	onConnected()

	return ParseSSEStream(resp.Body, func(eventName, data string) {
		if eventName != "state" || data == "" {
			return
		}
		var payload struct {
			Changed map[string]map[string]string `json:"changed"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			slog.Warn("JMAP EventSource failed to decode state event", "err", err)
			return
		}
		if acctChanges, ok := payload.Changed[accountID]; ok {
			if newState, ok := acctChanges["Email"]; ok && newState != "" {
				onEmailState(newState)
				return
			}
		}
		slog.Info("JMAP EventSource ignored state event", "expectedAccount", accountID, "changed", payload.Changed)
	})
}

// ParseSSEStream reads an RFC-compliant text/event-stream and invokes onEvent for each dispatched event.
func ParseSSEStream(r io.Reader, onEvent func(eventName, data string)) error {
	reader := bufio.NewReader(r)
	var eventName string
	var dataLines []string

	dispatch := func() {
		if len(dataLines) > 0 {
			name := eventName
			if name == "" {
				name = "message"
			}
			onEvent(name, strings.Join(dataLines, "\n"))
		}
		eventName = ""
		dataLines = dataLines[:0]
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				dispatch()
			} else if !strings.HasPrefix(line, ":") {
				field, value, found := strings.Cut(line, ":")
				if found && strings.HasPrefix(value, " ") {
					value = value[1:]
				}
				switch field {
				case "event":
					eventName = value
				case "data":
					dataLines = append(dataLines, value)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				dispatch()
				return nil
			}
			return err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
