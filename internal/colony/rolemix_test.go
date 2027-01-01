package colony_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/colony"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

func ev(name string, t time.Time, attrs map[string]string) model.Event {
	return model.Event{Name: name, Runtime: "ligus", Time: t, SessionID: "chat-1", Attributes: attrs}
}

// Day 1: alice runs tools, reviews (stated role) and runs a workflow stage;
// a person votes. Day 2: bob proposes, chats and votes as an agent.
func TestRoleMix(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	h := time.Hour
	g := &graph{session: "chat-1"}
	g.run("r-alice", "alice", at(h), at(4*h)).run("r-bob", "bob", at(30*h), at(33*h))
	g.stage("r-stage", "w1", "draft", "agent", "succeeded", at(3*h), at(4*h))
	g.turn("t1", "r-alice", model.OutcomeSuccess, at(1*h), at(1*h+time.Minute))
	g.turn("t2", "r-alice", model.OutcomeSuccess, at(2*h), at(2*h+time.Minute))
	g.turn("t3", "r-stage", model.OutcomeSuccess, at(3*h), at(3*h+time.Minute))
	g.turns[2].AgentName = "alice"
	g.turn("t4", "r-bob", model.OutcomeSuccess, at(30*h), at(30*h+time.Minute))
	g.turn("t5", "r-bob", model.OutcomeSuccess, at(31*h), at(31*h+time.Minute))
	g.turns[0].ToolCalls = 2
	g.save(t, st)
	if _, err := st.WriteBatch(ctx, model.Batch{Events: []model.Event{
		ev("swarmwatch.turn.completed", at(2*h+time.Minute), map[string]string{"swarmwatch.turn.id": "t2", colony.AttrAgentRole: "reviewer"}),
		ev("swarmwatch.proposal.voted", at(2*h), map[string]string{"swarmwatch.proposal.id": "p1", "swarmwatch.proposal.vote": "true"}),
		ev("swarmwatch.proposal.voted", at(32*h), map[string]string{"swarmwatch.proposal.id": "p1", colony.AttrVoterAgent: "bob"}),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{
		Turns: []store.LigusTurn{{MessageID: "t4", SpanID: "s4", WorkspaceID: "ws", ChatID: "chat-1", AgentName: "bob", Role: "agent",
			MsgKind: "proposal", RunID: "r-bob", CreatedAt: at(30 * h)}},
		Proposals: []store.LigusProposal{{ID: "p1", WorkspaceID: "ws", ChatID: "chat-1", Kind: "fileDiff", Status: "open", RunID: "r-bob",
			CreatedAt: at(30 * h)}},
	}); err != nil {
		t.Fatal(err)
	}
	now := at(48 * h)
	svc := newService(t, st, now)
	rep, err := svc.RoleMix(ctx, now, 48*h, 24*h)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Buckets) != 2 || len(rep.Buckets[0].Agents) != 1 || rep.Buckets[0].Agents[0].Agent != "alice" ||
		rep.Buckets[0].Agents[0].ColonyShare != 1 || len(rep.Buckets[1].Agents) != 1 || rep.Buckets[1].Agents[0].Agent != "bob" {
		t.Fatalf("buckets %+v", rep.Buckets)
	}
	roles := map[string]map[string]int{}
	for _, a := range rep.Total.Agents {
		roles[a.Agent] = map[string]int{}
		for _, r := range a.Roles {
			roles[a.Agent][r.Role] = r.Activities
			if !near(r.Share, 1.0/3) {
				t.Errorf("%s %s share %v", a.Agent, r.Role, r.Share)
			}
		}
	}
	want := map[string]map[string]int{
		"alice": {"tool_runner": 1, "reviewer": 1, "stage": 1},
		"bob":   {"proposer": 1, "conversation": 1, "reviewer": 1},
	}
	for a, rs := range want {
		for r, n := range rs {
			if roles[a][r] != n {
				t.Errorf("%s %s = %d, want %d (all %v)", a, r, roles[a][r], n, roles)
			}
		}
	}
	// Votes 2 (one by a person) + alice's reviewer turn.
	if rep.ProposalsCreated != 1 || rep.ReviewActivities != 3 || rep.AgentsSeen != 2 || rep.TopAgentShare != 0.5 || rep.TotalActivities != 6 {
		t.Errorf("colony %+v", rep)
	}
	single := alert.Rule{Name: "s", Kind: alert.KindRoleMix, Window: alert.Duration{Duration: 48 * h}, Threshold: 0.5, MinTurns: 6,
		ColonyParams: alert.ColonyParams{Check: colony.CheckSingleAgent}}
	if obs, _ := svc.Observe(ctx, single, now); len(obs) != 1 || !obs[0].Active {
		t.Errorf("single agent at 0.5: %+v", obs)
	}
	single.MinTurns = 7
	if obs, _ := svc.Observe(ctx, single, now); len(obs) != 0 {
		t.Errorf("below min activities: %+v", obs)
	}
	noRev := alert.Rule{Name: "n", Kind: alert.KindRoleMix, Window: alert.Duration{Duration: 48 * h},
		ColonyParams: alert.ColonyParams{Check: colony.CheckNoReviewers}}
	if obs, _ := svc.Observe(ctx, noRev, now); len(obs) != 1 || obs[0].Active {
		t.Errorf("reviewed colony: %+v", obs)
	}
	// Over the last 12 h only: no votes, no proposals → not active either;
	// a fresh store with one proposal and no review is.
	st2 := newStore(t)
	if err := st2.ApplyLigus(ctx, "src", 1, []byte("{}"), store.LigusUpdate{Proposals: []store.LigusProposal{
		{ID: "p9", WorkspaceID: "ws", ChatID: "c", Kind: "fileDiff", Status: "open", RunID: "r", CreatedAt: at(40 * h)}}}); err != nil {
		t.Fatal(err)
	}
	if obs, _ := newService(t, st2, now).Observe(ctx, noRev, now); len(obs) != 1 || !obs[0].Active {
		t.Errorf("unreviewed colony: %+v", obs)
	}
}
