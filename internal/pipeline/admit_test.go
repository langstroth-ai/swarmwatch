package pipeline_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Writes that don't come through the receiver (the scraper) are refused
// too while the disk is low, before touching the store.
func TestAdmitGuardsWrites(t *testing.T) {
	p, st := newPipeline(t)
	p.Admit = func() error { return errors.New("disk space low") }
	now := time.Now()
	b := model.Batch{Metrics: []model.MetricPoint{{Name: "up", Runtime: "scrape", Time: now, Value: 1}}}
	if err := p.Write(context.Background(), b); err == nil {
		t.Fatal("write admitted while low")
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM metric_points`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stored %d points (%v)", n, err)
	}
	p.Admit = nil
	if err := p.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
}
