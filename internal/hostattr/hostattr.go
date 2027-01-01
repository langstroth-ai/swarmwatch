// Package hostattr decides which machine name a record is shown under
// (docs/connecting-agents.md, "Host names"). Host attribution is for
// display only: nothing security-relevant ever depends on it.
//
// Precedence, highest first:
//
//  1. the name the sender chose: swarmwatch.host.name, set by
//     'swarmwatch env' and 'swarmwatch wrap' (they copy an explicit
//     host.name from OTEL_RESOURCE_ATTRIBUTES into it, else use
//     SWARMWATCH_HOST_NAME / -host-name, else the normalised OS hostname);
//  2. the sender's own host.name (a runtime's OpenTelemetry SDK usually
//     fills it with the OS hostname);
//  3. the host the authenticating per-sender ingest token declares
//     (Config.Sources), when the records name no machine at all;
//  4. on top of whichever won, an alias (Config.Aliases) maps other names
//     of one machine to a single display name.
//
// The receiver records which rule decided in swarmwatch.host.source
// (sender, token or alias). It removes any value a sender put there, so
// the label always comes from the server.
package hostattr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sort"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

// Attribute keys.
const (
	// AttrChosen is the machine name the sender chose (swarmwatch env and
	// wrap set it). No OpenTelemetry SDK sets it, so unlike host.name it
	// survives SDKs and runtimes that overwrite host.name with the OS
	// hostname.
	AttrChosen = "swarmwatch.host.name"
	// AttrOTel is the standard OpenTelemetry resource attribute.
	AttrOTel = "host.name"
	// AttrSource records which rule decided the shown name. Set by the
	// receiver only.
	AttrSource = "swarmwatch.host.source"
)

// Sources of a shown host name (AttrSource values).
const (
	SourceSender = "sender" // the records named the machine
	SourceToken  = "token"  // the per-sender ingest token's declared host
	SourceAlias  = "alias"  // a configured alias renamed it
)

// ValidSource reports whether s is one of the sources above.
func ValidSource(s string) bool {
	return s == SourceSender || s == SourceToken || s == SourceAlias
}

// Normalize turns an OS hostname into a friendly default: trimmed, lower
// case, without a trailing dot or a ".local" (mDNS) suffix.
func Normalize(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, ".")
	if s := strings.TrimSuffix(h, ".local"); s != "" {
		h = s
	}
	return h
}

// Key compares machine names: normalised, and a short name matches its
// fully qualified form (box matches box.local and box.tailnet.ts.net). IP
// addresses compare whole.
func Key(h string) string {
	h = Normalize(h)
	if net.ParseIP(h) != nil {
		return h
	}
	if i := strings.IndexByte(h, '.'); i > 0 {
		return h[:i]
	}
	return h
}

// Config is the hosts configuration file (serve -hosts-config, JSON):
//
//	{
//	  "sources": {"macbook": "work-laptop", "ci": "ci-runner"},
//	  "aliases": {"work-laptop": ["MacBook-Air-3", "macbook-air-3.local"]}
//	}
//
// sources maps a per-sender ingest token's name (its file name in
// -tokens-dir, its key in the chart's sources Secret) to the machine that
// sender runs on; it is used only for records that name no machine.
// aliases maps a display name to the other names one machine reports.
// Names match case-insensitively and a short name matches its fully
// qualified form.
type Config struct {
	Sources map[string]string   `json:"sources,omitempty"`
	Aliases map[string][]string `json:"aliases,omitempty"`

	display map[string]string // Key(alias or display name) -> display name
}

// Load reads and checks a hosts configuration file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("hosts config %s: %w", path, err)
	}
	if err := c.init(); err != nil {
		return nil, fmt.Errorf("hosts config %s: %w", path, err)
	}
	return &c, nil
}

// New builds a configuration from maps (tests, flags).
func New(sources map[string]string, aliases map[string][]string) (*Config, error) {
	c := &Config{Sources: sources, Aliases: aliases}
	if err := c.init(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) init() error {
	for src, h := range c.Sources {
		if strings.TrimSpace(src) == "" || strings.TrimSpace(h) == "" {
			return errors.New(`"sources" entries need a token name and a host`)
		}
		c.Sources[src] = strings.TrimSpace(h)
	}
	c.display = map[string]string{}
	names := make([]string, 0, len(c.Aliases))
	for d := range c.Aliases {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		if strings.TrimSpace(d) == "" {
			return errors.New(`"aliases" needs a display name for every list`)
		}
		for _, n := range append([]string{d}, c.Aliases[d]...) {
			k := Key(n)
			if k == "" {
				return fmt.Errorf("alias of %q is empty", d)
			}
			if prev, ok := c.display[k]; ok && prev != d {
				return fmt.Errorf("%q maps to both %q and %q", n, prev, d)
			}
			c.display[k] = d
		}
	}
	return nil
}

// TokenHost is the host a per-sender token declares, or "".
func (c *Config) TokenHost(source string) string {
	if c == nil || source == "" {
		return ""
	}
	return c.Sources[source]
}

// Display maps a machine name to its configured display name. ok is false
// when no alias applies or the name already is the display name.
func (c *Config) Display(name string) (string, bool) {
	if c == nil || name == "" {
		return name, false
	}
	d, ok := c.display[Key(name)]
	if !ok || d == name {
		return name, false
	}
	return d, true
}

// Names are every name a machine is stored under: its display name, the
// configured aliases, and name itself (for filters).
func (c *Config) Names(name string) []string {
	d, _ := c.Display(name)
	out := []string{d}
	if c != nil {
		for _, a := range c.Aliases[d] {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	if !slices.Contains(out, name) {
		out = append(out, name)
	}
	return out
}

// AliasesOf are the configured other names of a display name.
func (c *Config) AliasesOf(display string) []string {
	if c == nil {
		return nil
	}
	d, _ := c.Display(display)
	return append([]string(nil), c.Aliases[d]...)
}

// Stamp applies the precedence to one OTLP resource, for records received
// with the given per-sender token (source; "" for the shared token or no
// token). It removes a sender-supplied AttrSource, fills host.name from the
// token when the resource names no machine, applies aliases, and records
// the deciding rule in AttrSource. A nil Config only labels the source.
func (c *Config) Stamp(source string, m pcommon.Map) {
	m.Remove(AttrSource)
	name := str(m, AttrChosen)
	if name == "" {
		name = str(m, AttrOTel)
	}
	src := SourceSender
	if name == "" {
		h := c.TokenHost(source)
		if h == "" {
			return
		}
		name, src = h, SourceToken
		m.PutStr(AttrOTel, h)
	}
	if d, ok := c.Display(name); ok {
		m.PutStr(AttrChosen, d)
		src = SourceAlias
	}
	m.PutStr(AttrSource, src)
}

func str(m pcommon.Map, k string) string {
	if v, ok := m.Get(k); ok {
		return strings.TrimSpace(v.AsString())
	}
	return ""
}
