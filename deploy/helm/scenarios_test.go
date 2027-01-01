package helm_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// renderScenario renders the chart with deploy/scenarios/<files> the way
// hack/deploy/install.sh does.
func renderScenario(t *testing.T, files ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	args := []string{"template", "sw", "swarmwatch", "--kube-version", "1.30.0"}
	for _, f := range files {
		args = append(args, "-f", filepath.Join("..", "scenarios", f))
	}
	out, err := exec.Command("helm", args...).CombinedOutput()
	return string(out), err
}

// Every scenario an agent can pick renders, keeps the fail-closed defaults
// (NetworkPolicy, ClusterIP API, token-gated OTLP) and reads secrets from
// the Secrets hack/deploy/secrets.sh creates.
func TestScenariosRender(t *testing.T) {
	cases := map[string][]string{
		"single-user": {"single-user.yaml"},
		"team-token":  {"team-token.yaml"},
		"team-oidc":   {"team-oidc.yaml", "team-oidc.overlay.example.yaml"},
	}
	for name, files := range cases {
		out, err := renderScenario(t, files...)
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
			continue
		}
		for _, want := range []string{"kind: NetworkPolicy", "secretName: swarmwatch-ingest", "secretName: swarmwatch-salt"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		found := false
		for _, d := range strings.Split(out, "\n---") {
			if strings.Contains(d, "\nkind: Service\n") && strings.Contains(d, "  name: sw-swarmwatch-api\n") {
				found = true
				if !strings.Contains(d, "type: ClusterIP") {
					t.Errorf("%s: API Service is not ClusterIP:\n%s", name, d)
				}
			}
		}
		if !found {
			t.Errorf("%s: no API Service rendered", name)
		}
	}
}

// team-oidc needs human decisions (issuer, client, host): alone it must not render.
func TestOIDCScenarioNeedsHumanOverlay(t *testing.T) {
	if out, err := renderScenario(t, "team-oidc.yaml"); err == nil {
		t.Errorf("team-oidc rendered without an overlay:\n%.400s", out)
	}
}

// Scenario files name Secrets; they never carry a secret value.
func TestScenariosHoldNoSecrets(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "scenarios", "*.yaml"))
	if len(files) < 4 {
		t.Fatalf("expected the scenario files, found %v", files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			l := strings.TrimSpace(line)
			if strings.HasPrefix(l, "#") {
				continue
			}
			for _, k := range []string{"password:", "clientSecret: \"", "token: \"", "salt: \"", "apiToken:"} {
				if strings.Contains(l, k) {
					t.Errorf("%s:%d looks like a secret value: %s", f, i+1, l)
				}
			}
		}
	}
}

// The chart default is token; single-user opts into the login-free mode
// explicitly (and keeps its fail-closed rules), and team-token uses the
// Secret secrets.sh creates, so the chart generates none for either.
func TestScenarioAuthModes(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "scenarios", "single-user.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n  mode: none\n") {
		t.Error("single-user does not set auth.mode none explicitly")
	}
	want := map[string][]string{
		"single-user.yaml": {`"-auth-mode=none"`, "-auth-allow-unauthenticated"},
		"team-token.yaml":  {`"-auth-mode=token"`, "secretName: swarmwatch-api-tokens"},
	}
	for f, wants := range want {
		out, err := renderScenario(t, f)
		if err != nil {
			t.Fatalf("%s: %v\n%s", f, err, out)
		}
		for _, w := range wants {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %s", f, w)
			}
		}
		if strings.Contains(out, "\nkind: Secret\n") {
			t.Errorf("%s: the chart generated a Secret", f)
		}
	}
}
