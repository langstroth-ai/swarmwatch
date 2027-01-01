package alert_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
)

type fakeColony struct{ calls int }

func (f *fakeColony) Observe(_ context.Context, r alert.Rule, _ time.Time) ([]alert.Observation, error) {
	f.calls++
	return []alert.Observation{{Labels: map[string]string{"station": "gate:review"}, Value: 1, Active: true, Summary: r.Name}}, nil
}

// Colony rule parameters read flat from the config file, validate, and
// the engine hands colony kinds to its observer (idle without one).
func TestColonyRuleKinds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "alerts.json")
	if err := os.WriteFile(p, []byte(`{"rules":[{"name":"b","kind":"bottleneck","window":"1h","threshold":0.5,
		"wait":"10m","min_queued":2,"station":"gate:review"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := alert.LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	r := c.Rules[0]
	if r.Wait.Duration != 10*time.Minute || r.MinQueued != 2 || r.Station != "gate:review" || !alert.IsColonyKind(r.Kind) {
		t.Fatalf("rule %+v", r)
	}
	for _, bad := range []alert.Rule{
		{Name: "x", Kind: alert.KindBottleneck, Window: alert.Duration{Duration: time.Hour}},
		{Name: "x", Kind: alert.KindBottleneck, Threshold: 0.5},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v validated", bad)
		}
	}
	src := newFake(t)
	e := &alert.Engine{Source: src, Rules: []alert.Rule{r}, Now: func() time.Time { return time.Unix(1e9, 0) }}
	if notes, err := e.Evaluate(context.Background()); err != nil || len(notes) != 0 {
		t.Fatalf("idle without an observer: %v %v", notes, err)
	}
	fc := &fakeColony{}
	e = &alert.Engine{Source: src, Rules: []alert.Rule{r}, Colony: fc, Now: func() time.Time { return time.Unix(1e9, 0) }}
	notes, err := e.Evaluate(context.Background())
	if err != nil || fc.calls != 1 || len(notes) != 1 || notes[0].Alert.Labels["station"] != "gate:review" {
		t.Fatalf("notes %+v err %v calls %d", notes, err, fc.calls)
	}
}
