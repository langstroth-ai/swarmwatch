package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
)

func TestMergeHostAttrs(t *testing.T) {
	for _, c := range []struct{ name, in, host, want string }{
		{"empty", "", "mbp", "swarmwatch.host.name=mbp,host.name=mbp"},
		{"keeps others in order", "team=a, env=dev", "mbp", "team=a,env=dev,swarmwatch.host.name=mbp,host.name=mbp"},
		{"explicit host.name wins and is copied", "host.name=studio,team=a", "mbp", "host.name=studio,team=a,swarmwatch.host.name=studio"},
		{"chosen name already there", "swarmwatch.host.name=desk,host.name=Desk-7", "mbp", "swarmwatch.host.name=desk,host.name=Desk-7"},
		{"chosen only: host.name follows it", "swarmwatch.host.name=desk", "mbp", "swarmwatch.host.name=desk,host.name=desk"},
		{"rerun adds no duplicates", "team=a,swarmwatch.host.name=mbp,host.name=mbp", "mbp", "team=a,swarmwatch.host.name=mbp,host.name=mbp"},
		{"duplicate keys collapse, last value wins", "team=a,team=b", "mbp", "team=b,swarmwatch.host.name=mbp,host.name=mbp"},
		{"empty host.name counts as missing", "host.name=", "mbp", "host.name=mbp,swarmwatch.host.name=mbp"},
		{"percent-encoded explicit name", "host.name=sam%27s%20mac", "x", "host.name=sam%27s%20mac,swarmwatch.host.name=sam%27s%20mac"},
		{"special characters are encoded", "", "Sam's Mac,1=2", "swarmwatch.host.name=Sam%27s%20Mac%2C1%3D2,host.name=Sam%27s%20Mac%2C1%3D2"},
		{"none adds nothing", "team=a", "", "team=a"},
		{"entries without a key kept", "junk,team=a", "", "team=a,junk"},
	} {
		if got := mergeHostAttrs(c.in, c.host); got != c.want {
			t.Errorf("%s: mergeHostAttrs(%q, %q) = %q, want %q", c.name, c.in, c.host, got, c.want)
		}
	}
	// The value round-trips through the OTLP side's decoder.
	if got := resourceAttrs([]string{envResourceAttrs + "=" + mergeHostAttrs("", "Sam's Mac,1=2")})[hostattr.AttrChosen]; got != "Sam's Mac,1=2" {
		t.Errorf("decoded %q", got)
	}
}

func TestFriendlyHost(t *testing.T) {
	if got := friendlyHost("none"); got != "" {
		t.Errorf("none = %q", got)
	}
	if got := friendlyHost("  Studio-MBP "); got != "Studio-MBP" {
		t.Errorf("explicit = %q (a chosen name is kept as given)", got)
	}
	h, _ := os.Hostname()
	if got := friendlyHost(""); got != hostattr.Normalize(h) || strings.HasSuffix(got, ".local") || got != strings.ToLower(got) {
		t.Errorf("default = %q from %q", got, h)
	}
}

func TestEnvAndWrapStampHostName(t *testing.T) {
	t.Setenv(envResourceAttrs, "team=a")
	t.Setenv(envHostName, "work-laptop")
	var out bytes.Buffer
	if err := runEnv(context.Background(), []string{"claude-code"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "export OTEL_RESOURCE_ATTRIBUTES=team=a,swarmwatch.host.name=work-laptop,host.name=work-laptop\n") {
		t.Errorf("env claude-code:\n%s", out.String())
	}
	out.Reset()
	if err := runEnv(context.Background(), []string{"-host-name", "none", "copilot-cli"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "export OTEL_RESOURCE_ATTRIBUTES=team=a\n") || strings.Contains(out.String(), "host.name") {
		t.Errorf("env -host-name none:\n%s", out.String())
	}
	out.Reset()
	if err := runEnv(context.Background(), []string{"codex"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "#   export OTEL_RESOURCE_ATTRIBUTES=team=a,swarmwatch.host.name=work-laptop") {
		t.Errorf("env codex has no host note:\n%s", out.String())
	}
	// wrap: the flag beats SWARMWATCH_HOST_NAME, run ids stay, nothing twice.
	env, err := wrapEnv([]string{"OTEL_RESOURCE_ATTRIBUTES=team=a"}, "claude-code", "wrap_x", "g", "h", friendlyHost("studio"))
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)[envResourceAttrs]; got != "team=a,swarmwatch.run.id=wrap_x,swarmwatch.host.name=studio,host.name=studio" {
		t.Errorf("wrap attrs %q", got)
	}
	inner, err := wrapEnv(env, "copilot-cli", "wrap_y", "g", "h", "other")
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(inner)[envResourceAttrs]; got != "team=a,swarmwatch.host.name=studio,host.name=studio,swarmwatch.run.id=wrap_y,swarmwatch.run.parent_id=wrap_x" {
		t.Errorf("nested wrap attrs %q (the outer name must win, once)", got)
	}
}
