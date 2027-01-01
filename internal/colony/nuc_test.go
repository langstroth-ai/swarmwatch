package colony_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestNucOccupancy(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	g := &graph{session: "chat-1"}
	g.run("r1", "alice", at(0), at(h)).run("r2", "bob", at(0), at(h))
	g.turn("t1", "r1", model.OutcomeSuccess, at(h), at(h))
	g.turn("t2", "r2", model.OutcomeSuccess, at(2*h), at(2*h))
	g.turns[0].HostID, g.turns[1].HostID = "laptop", "desk"
	g.save(t, st)
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Hosts: []store.LigusHost{
		{ID: "worker", WorkspaceID: "ws", Kind: "worker", LastSeen: at(3 * h)}}}); err != nil {
		t.Fatal(err)
	}
	// Two people, identities hashed at ingest; the session is assembled so
	// the attribute lands on a run.
	p := pipeline.New(st, redact.Policy{Salt: "s"}, nil)
	for i, who := range []string{"ann@example.org", "ben@example.org"} {
		span := model.Span{TraceID: "tr" + who, SpanID: "sp", Name: "invoke_agent", Kind: model.KindInvokeAgent, Runtime: "claude-code",
			SessionID: "sess-" + who, Start: at(time.Duration(i+1) * h), End: at(time.Duration(i+1)*h + time.Minute),
			Attributes: map[string]string{"user.email": who}}
		if err := p.Write(ctx, model.Batch{Spans: []model.Span{span}}); err != nil {
			t.Fatal(err)
		}
	}
	now := at(10 * h)
	o, err := newService(t, st, now).Nuc(ctx, now, 10*h)
	if err != nil {
		t.Fatal(err)
	}
	if o.Hosts != 3 || o.Humans != 2 || o.Suggest != colony.TierHub || len(o.Reasons) != 2 ||
		!strings.Contains(o.Reasons[0], "3 hosts") || !strings.Contains(o.Reasons[1], "2 people") {
		t.Fatalf("occupancy %+v", o)
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM spans WHERE attrs LIKE '%example.org%'`).Scan(&n)
	if n != 0 {
		t.Fatal("identity stored in clear")
	}
}
