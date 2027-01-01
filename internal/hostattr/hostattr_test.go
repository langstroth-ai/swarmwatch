package hostattr_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"MacBook-Air-3.local": "macbook-air-3",
		" Studio.LOCAL. ":     "studio",
		"box.tailnet.ts.net":  "box.tailnet.ts.net",
		".local":              ".local", // never empty
		"":                    "",
	} {
		if got := hostattr.Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	if hostattr.Key("Box.tailnet.ts.net") != "box" || hostattr.Key("10.0.0.5") != "10.0.0.5" {
		t.Error("Key")
	}
}

func cfg(t *testing.T) *hostattr.Config {
	t.Helper()
	c, err := hostattr.New(map[string]string{"macbook": "work-laptop", "ci": "ci-runner"},
		map[string][]string{"work-laptop": {"MacBook-Air-3", "macbook-air-3.local"}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func stamp(c *hostattr.Config, source string, attrs map[string]string) map[string]string {
	m := pcommon.NewMap()
	for k, v := range attrs {
		m.PutStr(k, v)
	}
	c.Stamp(source, m)
	out := map[string]string{}
	m.Range(func(k string, v pcommon.Value) bool { out[k] = v.AsString(); return true })
	return out
}

// The precedence, highest first: the sender's chosen name, the sender's
// host.name, the token's host; an alias renames whichever won.
func TestStampPrecedence(t *testing.T) {
	c := cfg(t)
	for _, tc := range []struct {
		name, source string
		in, want     map[string]string
	}{
		{"chosen name beats host.name and the token", "macbook",
			map[string]string{"swarmwatch.host.name": "desk", "host.name": "Desk-7"},
			map[string]string{"swarmwatch.host.name": "desk", "host.name": "Desk-7", "swarmwatch.host.source": "sender"}},
		{"host.name beats the token", "ci",
			map[string]string{"host.name": "build-3"},
			map[string]string{"host.name": "build-3", "swarmwatch.host.source": "sender"}},
		{"token host when the records name none", "ci",
			map[string]string{"service.name": "codex"},
			map[string]string{"service.name": "codex", "host.name": "ci-runner", "swarmwatch.host.source": "token"}},
		{"alias renames the sender's OS hostname", "",
			map[string]string{"host.name": "MacBook-Air-3"},
			map[string]string{"host.name": "MacBook-Air-3", "swarmwatch.host.name": "work-laptop", "swarmwatch.host.source": "alias"}},
		{"alias matches the .local form", "",
			map[string]string{"host.name": "MACBOOK-AIR-3.local"},
			map[string]string{"host.name": "MACBOOK-AIR-3.local", "swarmwatch.host.name": "work-laptop", "swarmwatch.host.source": "alias"}},
		{"display name itself is not an alias", "",
			map[string]string{"swarmwatch.host.name": "work-laptop"},
			map[string]string{"swarmwatch.host.name": "work-laptop", "swarmwatch.host.source": "sender"}},
		{"forged source is removed", "",
			map[string]string{"swarmwatch.host.source": "token"},
			map[string]string{}},
		{"forged source on a named record is replaced", "",
			map[string]string{"host.name": "box", "swarmwatch.host.source": "token"},
			map[string]string{"host.name": "box", "swarmwatch.host.source": "sender"}},
		{"shared token declares nothing", "",
			map[string]string{},
			map[string]string{}},
	} {
		if got := stamp(c, tc.source, tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	// No config: only the label, never a name.
	var none *hostattr.Config
	if got := stamp(none, "ci", map[string]string{"swarmwatch.host.source": "alias"}); len(got) != 0 {
		t.Errorf("nil config: %v", got)
	}
	if got := stamp(none, "", map[string]string{"host.name": "box"}); got["swarmwatch.host.source"] != "sender" {
		t.Errorf("nil config named: %v", got)
	}
}

func TestNamesAndAliases(t *testing.T) {
	c := cfg(t)
	if got := c.Names("work-laptop"); !reflect.DeepEqual(got, []string{"work-laptop", "MacBook-Air-3", "macbook-air-3.local"}) {
		t.Errorf("Names(display) = %v", got)
	}
	if got := c.Names("MacBook-Air-3"); got[0] != "work-laptop" || len(got) != 3 {
		t.Errorf("Names(alias) = %v", got)
	}
	if got := c.Names("other"); !reflect.DeepEqual(got, []string{"other"}) {
		t.Errorf("Names(unknown) = %v", got)
	}
	if got := c.AliasesOf("work-laptop"); len(got) != 2 {
		t.Errorf("AliasesOf = %v", got)
	}
	var none *hostattr.Config
	if got := none.Names("x"); !reflect.DeepEqual(got, []string{"x"}) || none.AliasesOf("x") != nil {
		t.Error("nil config")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "hosts.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := hostattr.Load(write(`{"sources": {"macbook": " mbp "}, "aliases": {"mbp": ["MacBook-Air-3"]}}`))
	if err != nil || c.TokenHost("macbook") != "mbp" {
		t.Fatalf("load: %v %+v", err, c)
	}
	for body, want := range map[string]string{
		`{"sources": {"macbook": ""}}`:                "need a token name and a host",
		`{"aliases": {"a": ["x"], "b": ["X.local"]}}`: "maps to both",
		`{"aliases": {"a": [""]}}`:                    "empty",
		`{"hosts": {}}`:                               "unknown field",
		`not json`:                                    "invalid",
	} {
		if _, err := hostattr.Load(write(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", body, err, want)
		}
	}
}
