package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func httpClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return http.DefaultClient
}

func post(ctx context.Context, c *http.Client, req *http.Request) error {
	resp, err := httpClient(c).Do(req.WithContext(ctx))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: status %d", req.URL.Redacted(), resp.StatusCode)
	}
	return nil
}

// Webhook POSTs each notification as JSON:
//
//	{"version":1,"state":"firing","alert":{...}}
type Webhook struct {
	URL    string
	Client *http.Client
}

// Name implements Notifier.
func (w Webhook) Name() string { return "webhook" }

// Notify implements Notifier.
func (w Webhook) Notify(ctx context.Context, n Notification) error {
	body, err := json.Marshal(map[string]any{"version": 1, "state": n.Alert.State, "alert": n.Alert})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return post(ctx, w.Client, req)
}

// Ntfy publishes to an ntfy topic URL (https://docs.ntfy.sh/publish/): the
// summary as the message, the rule as the title, priority high for critical
// alerts and default otherwise.
type Ntfy struct {
	URL    string // topic URL, e.g. https://ntfy.example/swarmwatch
	Token  string // optional access token
	Client *http.Client
}

// Name implements Notifier.
func (n Ntfy) Name() string { return "ntfy" }

// Notify implements Notifier.
func (n Ntfy) Notify(ctx context.Context, note Notification) error {
	a := note.Alert
	msg := a.Summary
	title := "swarmwatch: " + a.Rule
	prio, tags := "default", "warning"
	switch {
	case a.State == store.AlertResolved:
		title += " resolved"
		prio, tags = "low", "white_check_mark"
	case a.Severity == SeverityCritical:
		prio, tags = "high", "rotating_light"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL, strings.NewReader(msg))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	req.Header.Set("Priority", prio)
	req.Header.Set("Tags", tags)
	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.Token)
	}
	return post(ctx, n.Client, req)
}

// Notifiers builds the notifiers a config names.
func (c Config) Notifiers() []Notifier {
	var out []Notifier
	for _, u := range c.Webhooks {
		out = append(out, Webhook{URL: u})
	}
	for _, u := range c.Ntfy {
		out = append(out, Ntfy{URL: u, Token: c.NtfyToken})
	}
	return out
}
