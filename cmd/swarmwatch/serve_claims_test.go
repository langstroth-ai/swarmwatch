package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/claims"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// serve's ticker settles a claim once the log shows the facts.
func TestVerifyClaimsTicker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Now().Add(-time.Hour)
	if err := pipeline.New(st, redact.Policy{}, nil).Write(ctx, model.Batch{Events: []model.Event{{Name: store.EventProposalDecided,
		Runtime: model.RuntimeLigus, Time: t0, Attributes: map[string]string{store.AttrProposalID: "A", store.AttrProposalStatus: "approved"}}}}); err != nil {
		t.Fatal(err)
	}
	c := store.Claim{ID: "c1", SubjectKind: "turn", SubjectID: "m1", Agent: "coder", Kind: claims.KindClosedProposals,
		Targets: []string{"A"}, Origin: "attributes", Time: t0.Add(time.Minute), State: store.ClaimUnverifiable}
	if err := claims.Record(ctx, st, []claims.Report{{Claims: []store.Claim{c}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		verifyClaims(ctx, claims.Verifier{Store: st}, 10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		cs, err := st.Claims(ctx, store.ClaimFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(cs) == 1 && cs[0].State != store.ClaimUnverifiable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("claim never settled: %+v", cs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}
