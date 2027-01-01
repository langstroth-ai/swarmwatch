// Package helm_test renders the swarmwatch chart and checks its security
// defaults. It skips when helm is not installed.
package helm_test

import (
	"encoding/base64"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func render(t *testing.T, sets ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	args := []string{"template", "sw", "swarmwatch", "--kube-version", "1.30.0", "--set", "ingest.token.existingSecret=sw-ingest"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command("helm", args...).CombinedOutput()
	return string(out), err
}

// The API has no login and its reads expose every run, agent and cost.
// By default only pods in the release namespace may reach it (OTLP too:
// other sending namespaces are listed in networkPolicy.ingressFrom).
func TestNetworkPolicyKeepsAPINamespaceLocal(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	np := doc(out, "kind: NetworkPolicy")
	if np == "" {
		t.Fatal("no NetworkPolicy")
	}
	for _, rule := range strings.Split(np, "    - ports:")[1:] {
		if strings.Contains(rule, "port: api") && strings.Contains(rule, "namespaceSelector: {}") {
			t.Errorf("api port open to every namespace:\n%s", rule)
		}
	}
}

// Plaintext OTLP (SWARMWATCH_OTLP_INSECURE) is only acceptable inside the
// cluster network; a LoadBalancer or NodePort service without TLS would
// expose the bearer token and telemetry in clear.
func TestPlaintextOnlyWithClusterIP(t *testing.T) {
	for _, typ := range []string{"LoadBalancer", "NodePort"} {
		if out, err := render(t, "service.type="+typ); err == nil {
			t.Errorf("%s without TLS rendered:\n%s", typ, doc(out, "kind: Service"))
		}
	}
	if out, err := render(t, "service.type=LoadBalancer", "ingest.tls.existingSecret=tls"); err != nil {
		t.Errorf("LoadBalancer with TLS: %v\n%s", err, out)
	}
}

// OTLP was open to every pod in every namespace by default (one shared
// token); now the release namespace only, and DNS goes to kube-dns only.
func TestNetworkPolicyScopesOTLPAndDNS(t *testing.T) {
	out, err := render(t, "networkPolicy.restrictEgress=true")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	np := doc(out, "kind: NetworkPolicy")
	if strings.Contains(np, "namespaceSelector: {}") {
		t.Errorf("a rule admits every namespace:\n%s", np)
	}
	eg := np[strings.Index(np, "egress:"):]
	if !strings.Contains(eg, "k8s-app: kube-dns") {
		t.Errorf("DNS egress not scoped to the cluster resolver:\n%s", eg)
	}
}

// The login-less API never shares the OTLP Service: a LoadBalancer for TLS
// OTLP must not publish it.
func TestAPIServiceAlwaysClusterIP(t *testing.T) {
	out, err := render(t, "service.type=LoadBalancer", "ingest.tls.existingSecret=tls")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	for _, d := range strings.Split(out, "\n---") {
		if !strings.Contains(d, "\nkind: Service\n") {
			continue
		}
		if strings.Contains(d, "name: api") && !strings.Contains(d, "type: ClusterIP") {
			t.Errorf("API port on a non-ClusterIP Service:\n%s", d)
		}
		if strings.Contains(d, "type: LoadBalancer") && strings.Contains(d, "port: 7317") {
			t.Errorf("API port on the LoadBalancer:\n%s", d)
		}
	}
}

// Tokens are files, and the chart generates no ingest token (the only Secret
// it makes is the API admin token, see TestAPITokenGeneratedByDefault).
func TestTokensAreFilesAndRequired(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	if out, err := exec.Command("helm", "template", "sw", "swarmwatch", "--kube-version", "1.30.0").CombinedOutput(); err == nil {
		t.Fatalf("rendered without an ingest token Secret:\n%s", out)
	}
	out, err := render(t, "ingest.tokens.existingSecret=sources")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if strings.Contains(out, "secretKeyRef") {
		t.Error("token in env")
	}
	if n := strings.Count(out, "\nkind: Secret\n"); n != 1 || !strings.Contains(doc(out, "kind: Secret"), "name: sw-swarmwatch-api-tokens") {
		t.Errorf("want exactly the generated API token Secret, got %d Secrets", n)
	}
	if out, err := render(t, "ingest.tokens.existingSecret=sources", "auth.mode=none"); err != nil || strings.Contains(out, "\nkind: Secret\n") {
		t.Errorf("auth.mode none: a chart-generated Secret (err %v)", err)
	}
	for _, want := range []string{"SWARMWATCH_INGEST_TOKEN_FILE", "SWARMWATCH_INGEST_TOKENS_DIR", "defaultMode: 0400"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// The helm test posts one synthetic span and waits for it as a run. Records
// without a session id are stored but never assembled into a run (pipeline
// withSession), so the span must carry one; and helm test --logs reads the
// pod after the suite, so a passing pod must not be deleted on success.
func TestHelmTestSpanBecomesARun(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	pod := doc(out, "kind: Pod")
	if !strings.Contains(pod, "helm.sh/hook: test") {
		t.Fatal("no helm test pod")
	}
	if !strings.Contains(pod, `"key":"gen_ai.conversation.id"`) && !strings.Contains(pod, `"key":"session.id"`) {
		t.Error("the test span has no session id, so it never becomes a run")
	}
	if strings.Contains(pod, "hook-succeeded") {
		t.Error("the test pod is deleted on success, so helm test --logs fails")
	}
}

func doc(all, marker string) string {
	for _, d := range strings.Split(all, "\n---") {
		if strings.Contains(d, "\n"+marker+"\n") || strings.HasPrefix(strings.TrimSpace(d), marker) {
			return d
		}
	}
	return ""
}

// Tokens are hot-reloaded by the binary: the chart passes the interval and
// the docs no longer tell operators to restart after a revocation.
func TestTokenHotReloadWired(t *testing.T) {
	out, err := render(t, "ingest.tokens.existingSecret=sources")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if !strings.Contains(out, "-token-reload-interval=10s") {
		t.Error("no -token-reload-interval")
	}
	for _, f := range []string{"swarmwatch/values.yaml", "swarmwatch/README.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "rollout restart") {
			t.Errorf("%s still says a token change needs a restart", f)
		}
	}
}

// Egress is restricted by default (DNS to kube-dns only); the test pod is
// not selected by the policy, so helm test can still reach the server.
func TestEgressRestrictedByDefault(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	np := doc(out, "kind: NetworkPolicy")
	if !strings.Contains(np, "- Egress") || !strings.Contains(np, "k8s-app: kube-dns") {
		t.Fatalf("egress not restricted by default:\n%s", np)
	}
	pod := doc(out, "kind: Pod")
	if strings.Contains(pod, "app.kubernetes.io/name: swarmwatch\n") {
		t.Error("the test pod carries the server's selector labels, so the egress policy blocks it")
	}
	out, err = render(t, "networkPolicy.extraEgress[0].ports[0].port=443")
	if err != nil || !strings.Contains(doc(out, "kind: NetworkPolicy"), "port: 443") {
		t.Errorf("extraEgress not rendered: %v", err)
	}
}

// requireDigest refuses a tag-only image; a digest renders as repo@digest.
func TestRequireDigest(t *testing.T) {
	if out, err := render(t, "image.requireDigest=true"); err == nil {
		t.Fatalf("rendered without a digest:\n%s", out)
	}
	out, err := render(t, "image.requireDigest=true", "image.digest=sha256:"+strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if !strings.Contains(out, "image: ghcr.io/langstroth-ai/swarmwatch@sha256:aaaa") {
		t.Error("digest not used")
	}
	if _, err := render(t, "image.digest=latest"); err == nil {
		t.Error("a non-sha256 digest rendered")
	}
}

// Migrations run before the API listens; the startup probe gives them time
// before liveness can kill the pod mid-migration.
func TestStartupProbe(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if !strings.Contains(doc(out, "kind: StatefulSet"), "startupProbe:") {
		t.Error("no startupProbe")
	}
}

// Without persistence and without a salt Secret, every restart changes
// every identity hash: refused unless ephemeralIdentity says so.
func TestEphemeralIdentityMustBeExplicit(t *testing.T) {
	if out, err := render(t, "storage.sqlite.persistence.enabled=false"); err == nil {
		t.Fatalf("rendered with an ephemeral salt:\n%s", doc(out, "kind: StatefulSet"))
	}
	for _, sets := range [][]string{
		{"storage.sqlite.persistence.enabled=false", "ephemeralIdentity=true"},
		{"storage.sqlite.persistence.enabled=false", "salt.existingSecret=sw-salt"},
	} {
		if out, err := render(t, sets...); err != nil {
			t.Errorf("%v: %v\n%s", sets, err, out)
		}
	}
	out, err := render(t, "salt.existingSecret=sw-salt")
	if err != nil {
		t.Fatal(err)
	}
	ss := doc(out, "kind: StatefulSet")
	for _, want := range []string{"SWARMWATCH_SALT_FILE", "secretName: sw-salt", "path: salt"} {
		if !strings.Contains(ss, want) {
			t.Errorf("salt Secret: missing %q", want)
		}
	}
}

// Backups: a kept PVC, the serve flags, a once-only restore init container
// and an optional rclone CronJob pinned to the server's node.
func TestBackupRendering(t *testing.T) {
	out, err := render(t, "backup.enabled=true")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	pvc := doc(out, "kind: PersistentVolumeClaim")
	if !strings.Contains(pvc, "sw-swarmwatch-backups") || !strings.Contains(pvc, "helm.sh/resource-policy: keep") {
		t.Errorf("backup PVC:\n%s", pvc)
	}
	ss := doc(out, "kind: StatefulSet")
	for _, want := range []string{"-backup-dir=/var/lib/swarmwatch-backups", "-backup-interval=6h", "claimName: sw-swarmwatch-backups"} {
		if !strings.Contains(ss, want) {
			t.Errorf("statefulset: missing %q", want)
		}
	}
	if strings.Contains(ss, "initContainers") {
		t.Error("restore init container without restoreFrom")
	}
	if _, err := render(t, "backup.enabled=true", "backup.restoreFrom=latest"); err == nil {
		t.Error("restoreFrom without restoreId rendered (every restart would restore)")
	}
	out, err = render(t, "backup.enabled=true", "backup.restoreFrom=latest", "backup.restoreId=drill-1")
	if err != nil {
		t.Fatal(err)
	}
	ss = doc(out, "kind: StatefulSet")
	for _, want := range []string{"- restore", "-from=/var/lib/swarmwatch-backups\n", "-once=drill-1"} {
		if !strings.Contains(ss, want) {
			t.Errorf("restore init container: missing %q", want)
		}
	}
	if _, err := render(t, "backup.enabled=true", "backup.offsite.enabled=true"); err == nil {
		t.Error("offsite without remote/config rendered")
	}
	out, err = render(t, "backup.enabled=true", "backup.offsite.enabled=true", "backup.offsite.remote=s3:b/sw", "backup.offsite.rcloneConfigSecret=rc")
	if err != nil {
		t.Fatal(err)
	}
	cj := doc(out, "kind: CronJob")
	for _, want := range []string{"podAffinity", "readOnly: true", "- copy", "secretName: rc"} {
		if !strings.Contains(cj, want) {
			t.Errorf("cronjob: missing %q", want)
		}
	}
	out, err = render(t, "backup.enabled=true", "backup.persistence.enabled=false")
	if err != nil || strings.Contains(out, "kind: PersistentVolumeClaim\n") && strings.Contains(out, "-backups\n") {
		t.Errorf("backups on the data PVC: %v", err)
	}
	if !strings.Contains(out, "-backup-dir=/var/lib/swarmwatch/backups") {
		t.Error("backup dir on the data PVC not used")
	}
}

func TestDiskGuardFlags(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-min-free-disk=256MiB", "-min-free-disk-percent=5"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// SIGTERM: readiness is /readyz (503 while draining) and the grace period
// covers the drain delay plus the flush budget.
func TestGracefulShutdownWiring(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatal(err)
	}
	ss := doc(out, "kind: StatefulSet")
	for _, want := range []string{"terminationGracePeriodSeconds: 30", "-shutdown-delay=5s", "-shutdown-timeout=20s", "path: /api/v1/readyz"} {
		if !strings.Contains(ss, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// The API is never login-free by default: auth.mode defaults to token with a
// generated admin token (<role>:<token>, the -auth-tokens-dir format) wired
// into the server; an existing Secret disables generation.
func TestAPITokenGeneratedByDefault(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	for _, want := range []string{`"-auth-mode=token"`, "-auth-tokens-dir=/etc/swarmwatch/api-tokens", "secretName: sw-swarmwatch-api-tokens"} {
		if !strings.Contains(out, want) {
			t.Errorf("default render lacks %s", want)
		}
	}
	if strings.Contains(out, "-auth-allow-unauthenticated") {
		t.Error("default render allows unauthenticated reads")
	}
	sec := doc(out, "kind: Secret")
	if !strings.Contains(sec, "helm.sh/resource-policy: keep") {
		t.Error("generated token Secret is not kept on uninstall")
	}
	var val string
	for _, l := range strings.Split(sec, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), `"admin": `); ok {
			val = strings.Trim(v, `"`)
		}
	}
	tok, err := base64.StdEncoding.DecodeString(val)
	if err != nil || !regexp.MustCompile(`^admin:[A-Za-z0-9]{48}$`).Match(tok) {
		t.Errorf("generated admin key is not admin:<48 alnum> (err %v, len %d)", err, len(tok))
	}

	out, err = render(t, "auth.token.existingSecret=mine")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if strings.Contains(out, "\nkind: Secret\n") || !strings.Contains(out, "secretName: mine") {
		t.Error("auth.token.existingSecret did not replace the generated Secret")
	}
}

// Proxy mode behind a loopback proxy (port-forward, sidecar, tailscale
// serve) must pin the Host; with auth.token.existingSecret it also mounts
// the bearer tokens for automation.
func TestProxyAuthLoopbackAndTokens(t *testing.T) {
	base := []string{"auth.mode=proxy", "auth.proxy.cidrs={127.0.0.1/32}", "auth.roles.viewer={me@github}",
		"auth.proxy.userHeader=Tailscale-User-Login", "auth.proxy.groupsHeader=Tailscale-User-Login"}
	if out, err := render(t, base...); err == nil || !strings.Contains(out, "auth.proxy.hosts") {
		t.Fatalf("loopback proxy without auth.proxy.hosts rendered (err %v):\n%s", err, out)
	}
	out, err := render(t, append(base, "auth.proxy.hosts={box.tailnet.ts.net:7417}", "auth.token.existingSecret=sw-api")...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	for _, want := range []string{`"-auth-proxy-hosts=box.tailnet.ts.net:7417"`, "-auth-tokens-dir=/etc/swarmwatch/api-tokens",
		"secretName: sw-api", `"-auth-proxy-user-header=Tailscale-User-Login"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(out, "name: sw-swarmwatch-api-tokens\n") {
		t.Error("proxy mode generated an API token Secret")
	}
	out, err = render(t, "auth.mode=proxy", "auth.proxy.cidrs={10.42.0.0/16}", "auth.roles.viewer={staff}")
	if err != nil {
		t.Fatalf("non-loopback proxy: %v\n%s", err, out)
	}
	if strings.Contains(out, "-auth-tokens-dir") {
		t.Error("proxy mode without auth.token.existingSecret mounts tokens")
	}
}

// The UI's connect commands name what senders use: by default the OTLP
// Service's DNS name (https with TLS), or the advertised override.
func TestAdvertisedOTLPEndpoints(t *testing.T) {
	out, err := render(t)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	for _, want := range []string{"-otlp-advertise-grpc=http://sw-swarmwatch.default.svc.cluster.local:4317",
		"-otlp-advertise-http=http://sw-swarmwatch.default.svc.cluster.local:4318"} {
		if !strings.Contains(out, want) {
			t.Errorf("default: lacks %s", want)
		}
	}
	out, err = render(t, "ingest.tls.existingSecret=tls", "ingest.advertise.http=https://box.example.ts.net:4318", "ingest.grpc.enabled=false")
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	if !strings.Contains(out, "-otlp-advertise-http=https://box.example.ts.net:4318") || strings.Contains(out, "-otlp-advertise-grpc") {
		t.Errorf("override / gRPC off:\n%s", doc(out, "kind: StatefulSet"))
	}
}
