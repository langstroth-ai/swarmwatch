package ligus

import (
	"fmt"
	"testing"
	"time"
)

func boundsFact(t *testing.T, line string) Fact {
	t.Helper()
	f, err := DecodeFact([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Feeding far more distinct turns, measurements, agents and leases than
// the caps keeps the fold state under every cap, evicting the oldest.
func TestMapperStateIsBounded(t *testing.T) {
	m := NewMapper(MapperConfig{HashKey: []byte("k")})
	base := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC).UnixMilli()
	n := maxTurns + 3*capCheckEvery
	for i := range n {
		at := base + int64(i)
		id := fmt.Sprintf("20000000-0000-4000-8000-%012x", i)
		m.Apply(boundsFact(t, fmt.Sprintf(`{"schema":"ligus.facts.v1","seq":1,"timeUnixMs":%d,"kind":"reply","attributes":{
			"ligus.chat.id":"c0000000-0000-4000-8000-000000000001","ligus.message.role":"agent","ligus.message.kind":"message",
			"ligus.turn.id":%q,"ligus.turn.output_bytes":10,"ligus.turn.streaming":false,"ligus.workspace.id_hash":"ws"}}`, at, id)))
		// A measurement whose reply never arrives.
		m.Apply(boundsFact(t, fmt.Sprintf(`{"schema":"ligus.facts.v1","seq":1,"timeUnixMs":%d,"kind":"turn","attributes":{
			"ligus.turn.id":"30000000-0000-4000-8000-%012x","ligus.turn.duration_ms":5}}`, at, i)))
		if i < maxRosterEntries+100 {
			m.Apply(boundsFact(t, fmt.Sprintf(`{"schema":"ligus.facts.v1","seq":%d,"timeUnixMs":%d,"kind":"agent","attributes":{
				"ligus.agent.key":"a0000000-0000-4000-8000-%012x","ligus.workspace.id_hash":"ws%d"}}`, i+1, at, i, i)))
			m.Apply(boundsFact(t, fmt.Sprintf(`{"schema":"ligus.facts.v1","seq":1,"timeUnixMs":%d,"kind":"lease","attributes":{
				"ligus.lease.scope":"workspace","ligus.lease.scope_id_hash":"s%d","ligus.lease.epoch":1,"ligus.lease.lease_ms":1000,
				"ligus.lease.holder_hash":"h","ligus.workspace.id_hash":"ws"}}`, at, i)))
		}
		// During a read the state never runs far past a cap.
		if got := len(m.st.Turns); got > maxTurns+capCheckEvery {
			t.Fatalf("after %d facts: %d turns in state", i, got)
		}
	}
	if _, err := m.MarshalState(); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name     string
		got, max int
	}{
		{"turns", len(m.st.Turns), maxTurns},
		{"pending", len(m.st.Pending), maxPendingMeasures},
		{"agents", len(m.st.Agents), maxRosterEntries},
		{"agent seqs", len(m.st.AgentSeq), maxWorkspaces},
		{"leases", len(m.st.Leases), maxLeases},
	}
	for _, c := range checks {
		if c.got > c.max || c.got == 0 {
			t.Errorf("%s: %d entries, want 1..%d", c.name, c.got, c.max)
		}
	}
	// Oldest first: the newest turn is kept, the first one is gone.
	if _, ok := m.st.Turns[fmt.Sprintf("20000000-0000-4000-8000-%012x", n-1)]; !ok {
		t.Error("newest turn evicted")
	}
	if _, ok := m.st.Turns["20000000-0000-4000-8000-000000000000"]; ok {
		t.Error("oldest turn kept")
	}
}

// Settled entries are evicted before live ones, whatever their age.
func TestEvictOldestPrefersSettled(t *testing.T) {
	t0 := time.Unix(0, 0)
	mp := map[string]*turnState{
		"live-old":    {LastAct: t0},
		"done-new":    {Done: true, LastAct: t0.Add(3 * time.Hour)},
		"done-newest": {Done: true, LastAct: t0.Add(4 * time.Hour)},
		"live-new":    {LastAct: t0.Add(time.Hour)},
	}
	got := evictOldest(mp, 2, func(t *turnState) (bool, time.Time) { return t.Done, t.LastAct })
	if len(got) != 2 || got[0] != "done-new" || got[1] != "done-newest" {
		t.Fatalf("evicted %v", got)
	}
	if _, ok := mp["live-old"]; !ok || len(mp) != 2 {
		t.Fatalf("kept %v", mp)
	}
	if evictOldest(mp, 2, func(t *turnState) (bool, time.Time) { return t.Done, t.LastAct }) != nil {
		t.Error("evicted under the cap")
	}
}

// A workflow run cannot accumulate stages without bound.
func TestStagesPerWorkflowBounded(t *testing.T) {
	m := NewMapper(MapperConfig{HashKey: []byte("k")})
	run := "40000000-0000-4000-8000-000000000001"
	m.Apply(boundsFact(t, `{"schema":"ligus.facts.v1","seq":1,"timeUnixMs":1768046400000,"kind":"workflowRun","attributes":{
		"ligus.workflow.run_id":"`+run+`","ligus.chat.id":"c0000000-0000-4000-8000-000000000001","ligus.workflow.status":"running",
		"ligus.workspace.id_hash":"ws"}}`))
	if _, ok := m.st.Workflows[run]; !ok {
		t.Fatal("workflow run not mapped")
	}
	for i := range maxStagesPerWorkflow + 50 {
		m.Apply(boundsFact(t, fmt.Sprintf(`{"schema":"ligus.facts.v1","seq":1,"timeUnixMs":1768046400000,"kind":"workflowStage","attributes":{
			"ligus.workflow.run_id":%q,"ligus.stage.id":"s%d","ligus.stage.status":"pending"}}`, run, i)))
	}
	if got := len(m.st.Workflows[run].Stages); got != maxStagesPerWorkflow {
		t.Fatalf("%d stages, want %d", got, maxStagesPerWorkflow)
	}
}
