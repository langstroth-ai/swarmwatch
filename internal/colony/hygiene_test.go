package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func TestHygienePanel(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	d := 24 * time.Hour
	hyg := func(ws, kind, count string) model.Event {
		a := map[string]string{"ligus.workspace_id": ws, colony.AttrHygieneKind: kind}
		if count != "" {
			a[colony.AttrHygieneCount] = count
		}
		return ev(colony.EventHygiene, at(9*d), a)
	}
	if _, err := st.WriteBatch(ctx, model.Batch{Events: []model.Event{
		hyg("ws-a", "redaction", "3"), hyg("ws-a", "injection_detected", ""), hyg("ws-b", "egress_blocked", ""),
		ev(colony.EventWorktreeState, at(9*d), map[string]string{colony.AttrWorkspaceID: "ws-a", colony.AttrWorktreeState: "stale"}),
		ev(colony.EventWorktreeState, at(9*d), map[string]string{colony.AttrWorkspaceID: "ws-a", colony.AttrWorktreeState: "active"}),
	}}); err != nil {
		t.Fatal(err)
	}
	g := &graph{session: "chat-1"}
	g.run("r", "alice", at(9*d), at(9*d))
	g.turn("m-abandoned", "r", model.OutcomeAbandoned, at(9*d), at(9*d))
	g.save(t, st)
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{
		Turns: []store.LigusTurn{{MessageID: "m-abandoned", SpanID: "s", WorkspaceID: "ws-b", ChatID: "c", Role: "agent", MsgKind: "message",
			RunID: "r", CreatedAt: at(9 * d)}},
		Proposals: []store.LigusProposal{
			{ID: "old", WorkspaceID: "ws-a", ChatID: "c", Kind: "fileDiff", Status: "open", RunID: "r", CreatedAt: at(0)},     // 10 d open: stale
			{ID: "new", WorkspaceID: "ws-a", ChatID: "c", Kind: "fileDiff", Status: "open", RunID: "r", CreatedAt: at(8 * d)}, // 2 d: fine
			{ID: "sup", WorkspaceID: "ws-a", ChatID: "c", Kind: "fileDiff", Status: "open", RunID: "r", CreatedAt: at(0), SupersededBy: "x"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	now := at(10 * d)
	rep, err := newService(t, st, now).Hygiene(ctx, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 {
		t.Fatalf("rows %+v", rep.Rows)
	}
	a, b := rep.Rows[0].Counts, rep.Rows[1].Counts
	if a["redaction"] != 3 || a["injection_detected"] != 1 || a[colony.HygStaleWorktrees] != 1 || a[colony.HygStaleProposals] != 1 {
		t.Errorf("ws-a %v", a)
	}
	if b["egress_blocked"] != 1 || b[colony.HygAbandonedTurns] != 1 {
		t.Errorf("ws-b %v", b)
	}
}
