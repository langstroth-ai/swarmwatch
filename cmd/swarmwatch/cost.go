package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/api"
	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/ledger"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// costEngine is the cost engine wired for serve and replay: a ledger
// writer (hooked into assembly through the store) and the API endpoints.
type costEngine struct {
	Writer *ledger.Writer
	API    *api.CostAPI
	// PlanWindows feeds the plan-window gauges and alert rules.
	PlanWindows metrics.PlanWindowSource
}

// setupCost loads the cost config (optional), builds the price table,
// declares config accounts and cost centres, and returns the writer and
// API. The pipeline must be given ledger.Hook(st, eng.Writer).
func setupCost(ctx context.Context, st store.Store, configPath string, policy redact.Policy, log *slog.Logger) (*costEngine, error) {
	var cfg *cost.Config
	if configPath != "" {
		c, err := cost.LoadConfig(configPath)
		if err != nil {
			return nil, err
		}
		cfg = c
	}
	prices, err := cfg.BuildPriceTable()
	if err != nil {
		return nil, fmt.Errorf("price table: %w", err)
	}
	declared, err := ledger.DeclareAccounts(cfg, policy)
	if err != nil {
		return nil, err
	}
	w, err := ledger.New(st, prices, cfg, declared, log)
	if err != nil {
		return nil, err
	}
	if err := ledger.SyncConfig(ctx, w.Cost, cfg, declared, time.Now()); err != nil {
		return nil, fmt.Errorf("cost config: %w", err)
	}
	return &costEngine{
		Writer:      w,
		API:         &api.CostAPI{Store: st, Config: cfg, Prices: prices, Writer: w},
		PlanWindows: planWindowSource(st, cfg),
	}, nil
}

// planWindowSource adapts the cost engine's plan windows (the data behind
// GET /api/v1/plan-windows) to the metrics and alert engines. It returns
// nil when the store keeps no cost data.
func planWindowSource(st store.Store, cfg *cost.Config) metrics.PlanWindowSource {
	cs, ok := st.(store.Cost)
	if !ok {
		return nil
	}
	return func(ctx context.Context) ([]metrics.PlanWindow, error) {
		ws, err := ledger.PlanWindows(ctx, st, cs, cfg, time.Now())
		if err != nil {
			return nil, err
		}
		out := make([]metrics.PlanWindow, 0, len(ws))
		for _, w := range ws {
			plan := w.Plan
			if plan == "" {
				plan = w.Account // label or ba_ id, never a person
			}
			if plan == "" {
				plan = "unattributed"
			}
			out = append(out, metrics.PlanWindow{Plan: plan, Window: w.Window, UsedRatio: w.UsedRatio,
				ResetsAt: w.ResetsAt, ExhaustsBeforeReset: w.Forecast.ExhaustsBeforeReset})
		}
		return out, nil
	}
}
