package helm_test

import (
	"strings"
	"testing"
)

var offsite = []string{"backup.enabled=true", "backup.offsite.enabled=true", "backup.offsite.remote=s3:b/sw", "backup.offsite.rcloneConfigSecret=rc"}

func docs(all, marker string) []string {
	var out []string
	for _, d := range strings.Split(all, "\n---") {
		if strings.Contains(d, "\n"+marker+"\n") || strings.HasPrefix(strings.TrimSpace(d), marker) {
			out = append(out, d)
		}
	}
	return out
}

// The off-site copy exists to survive losing the backup PVC. rclone sync
// mirrors deletions, so after the PVC is lost and recreated (empty, then
// one fresh backup of an empty database) the next run deleted every
// off-site backup. The job must only add files.
func TestOffsiteNeverDeletesRemoteBackups(t *testing.T) {
	out, err := render(t, offsite...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	cj := doc(out, "kind: CronJob")
	if strings.Contains(cj, "- sync\n") {
		t.Errorf("offsite job mirrors deletions (rclone sync):\n%s", cj)
	}
	if !strings.Contains(cj, "- copy\n") || !strings.Contains(cj, "--immutable") {
		t.Errorf("offsite job is not an add-only rclone copy:\n%s", cj)
	}
}

// The rclone pod holds the off-site credentials and was selected by no
// NetworkPolicy: open ingress and unrestricted egress.
func TestOffsiteJobHasNetworkPolicy(t *testing.T) {
	out, err := render(t, offsite...)
	if err != nil {
		t.Fatalf("render: %v\n%s", err, out)
	}
	var np string
	for _, d := range docs(out, "kind: NetworkPolicy") {
		if strings.Contains(d, "-backup-offsite") {
			np = d
		}
	}
	if np == "" {
		t.Fatal("no NetworkPolicy selects the offsite job")
	}
	for _, want := range []string{"- Ingress", "- Egress", "k8s-app: kube-dns", "port: 443"} {
		if !strings.Contains(np, want) {
			t.Errorf("offsite NetworkPolicy: missing %q:\n%s", want, np)
		}
	}
	if strings.Contains(np, "ingress:\n    -") {
		t.Errorf("offsite NetworkPolicy admits ingress:\n%s", np)
	}
}

// With image.requireDigest the rclone image (which holds the off-site
// credentials) must be pinned too.
func TestOffsiteImageDigestRequired(t *testing.T) {
	dig := "image.digest=sha256:" + strings.Repeat("a", 64)
	if out, err := render(t, append([]string{"image.requireDigest=true", dig}, offsite...)...); err == nil {
		t.Errorf("tag-only rclone image rendered with requireDigest:\n%s", doc(out, "kind: CronJob"))
	}
	if out, err := render(t, append([]string{"image.requireDigest=true", dig, "backup.offsite.image=rclone/rclone@sha256:" + strings.Repeat("b", 64)}, offsite...)...); err != nil {
		t.Errorf("pinned rclone image: %v\n%s", err, out)
	}
}

// restoreFrom is a backup's directory name (or latest), not a path.
func TestRestoreFromIsABackupName(t *testing.T) {
	base := []string{"backup.enabled=true", "backup.restoreId=r1"}
	for _, bad := range []string{"../../etc", "swarmwatch-20260101T000000Z/../x", "/abs"} {
		if _, err := render(t, append(base, "backup.restoreFrom="+bad)...); err == nil {
			t.Errorf("restoreFrom %q rendered", bad)
		}
	}
	if out, err := render(t, append(base, "backup.restoreFrom=swarmwatch-20260101T000000Z")...); err != nil {
		t.Errorf("a backup name: %v\n%s", err, out)
	}
}
