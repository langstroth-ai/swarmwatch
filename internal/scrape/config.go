package scrape

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"time"
)

// Config is a scrape configuration file (JSON):
//
//	{
//	  "interval": "15s",
//	  "targets": [
//	    {"name": "gpu-desktop", "url": "http://gpu-desktop:8080/metrics", "profile": "llamacpp"},
//	    {"name": "vllm-a", "url": "http://vllm-a:8000/metrics", "profile": "vllm", "interval": "5s"},
//	    {"name": "ollama", "url": "http://localhost:11434", "profile": "ollama"},
//	    {"name": "node", "url": "http://localhost:9100/metrics"},
//	    {"name": "home-gptoss", "url": "http://10.0.0.5:8081/metrics", "profile": "llamacpp",
//	     "host": "home-server", "aliases": ["gpu-server"]}
//	  ]
//	}
//
// profile defaults to generic; llamacpp targets also poll /slots unless
// "slots": false. host names the machine the endpoint runs on (default: the
// URL's host); aliases are other names model calls and gateways use for it
// (server.address, e.g. a gateway's worker name), so their calls join it.
type Config struct {
	Interval Duration       `json:"interval,omitempty"`
	Targets  []TargetConfig `json:"targets"`
}

// TargetConfig is one target in a Config.
type TargetConfig struct {
	Name     string   `json:"name"`
	URL      string   `json:"url"`
	Profile  string   `json:"profile,omitempty"`
	Interval Duration `json:"interval,omitempty"`
	Slots    *bool    `json:"slots,omitempty"`
	SlotsURL string   `json:"slots_url,omitempty"`
	Host     string   `json:"host,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
}

// Duration is a time.Duration written as a Go duration string ("15s").
type Duration time.Duration

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"15s\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	if v < time.Second {
		return fmt.Errorf("duration %s is below 1s", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// LoadConfig reads and validates a scrape configuration file.
func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Validate checks names, URLs and profiles.
func (c Config) Validate() error {
	var errs []error
	seen := map[string]bool{}
	for i, t := range c.Targets {
		where := fmt.Sprintf("targets[%d]", i)
		switch {
		case t.Name == "":
			errs = append(errs, fmt.Errorf("%s: name is required", where))
		case seen[t.Name]:
			errs = append(errs, fmt.Errorf("%s: duplicate name %q", where, t.Name))
		}
		seen[t.Name] = true
		if u, err := url.Parse(t.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s (%s): url %q is not an http(s) URL", where, t.Name, RedactURL(t.URL)))
		}
		for _, a := range t.Aliases {
			if a == "" {
				errs = append(errs, fmt.Errorf("%s (%s): empty alias", where, t.Name))
			}
		}
		if t.Profile != "" && !slices.Contains(Profiles, t.Profile) {
			errs = append(errs, fmt.Errorf("%s (%s): unknown profile %q (known: %v)", where, t.Name, t.Profile, Profiles))
		}
	}
	return errors.Join(errs...)
}

// ScrapeTargets returns the configured targets.
func (c Config) ScrapeTargets() []Target {
	out := make([]Target, 0, len(c.Targets))
	for _, tc := range c.Targets {
		p := tc.Profile
		if p == "" {
			p = ProfileGeneric
		}
		out = append(out, Target{Name: tc.Name, URL: tc.URL, Profile: p, Interval: time.Duration(tc.Interval),
			NoSlots: tc.Slots != nil && !*tc.Slots, SlotsURL: tc.SlotsURL, Host: tc.Host, Aliases: tc.Aliases})
	}
	return out
}
