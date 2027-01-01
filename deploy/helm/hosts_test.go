package helm_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/hostattr"
)

// hosts.sources and hosts.aliases render as a -hosts-config file the
// binary accepts; with neither set, nothing is rendered.
func TestHostsConfigRendered(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if strings.Contains(out, "-hosts-config") || strings.Contains(out, "-hosts\n") {
		t.Error("hosts config rendered without hosts values")
	}
	out, err = render(t, "hosts.sources.ci=ci-runner", "hosts.aliases.work-laptop[0]=MacBook-Air-3")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	sts := doc(out, "kind: StatefulSet")
	if !strings.Contains(sts, "- -hosts-config=/etc/swarmwatch/hosts/hosts.json") || !strings.Contains(sts, "checksum/hosts:") ||
		!strings.Contains(sts, "mountPath: /etc/swarmwatch/hosts") {
		t.Fatalf("statefulset does not mount and pass the hosts config:\n%s", sts)
	}
	m := regexp.MustCompile(`(?m)^  hosts\.json: (".*")$`).FindStringSubmatch(doc(out, "  name: sw-swarmwatch-hosts"))
	if m == nil {
		t.Fatalf("no hosts ConfigMap:\n%s", out)
	}
	js, err := strconv.Unquote(m[1])
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "hosts.json")
	if err := os.WriteFile(p, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := hostattr.Load(p)
	if err != nil {
		t.Fatalf("binary refuses the rendered config %s: %v", js, err)
	}
	if c.TokenHost("ci") != "ci-runner" {
		t.Errorf("sources: %s", js)
	}
	if d, ok := c.Display("MacBook-Air-3"); !ok || d != "work-laptop" {
		t.Errorf("aliases: %s", js)
	}
}
