package ledger

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/cost"
	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// Declared is a config-declared account resolved to its billing-account id.
type Declared struct {
	Config  cost.AccountConfig
	Account model.BillingAccount // ID, provider, kind, label, plan, price source, hashed identifiers
}

// Identifier type for accounts named only by their config key.
const configKeyIdentifier = "config.key"

// Identifier type for a local-compute host's synthetic account.
const hostIdentifier = "local.host"

// DeclareAccounts resolves config accounts (and a synthetic local-compute
// account for every host without one) to billing accounts. Raw
// identifiers are hashed with the policy's billing key here and dropped;
// only hashes leave this function.
func DeclareAccounts(cfg *cost.Config, p redact.Policy) ([]Declared, error) {
	if cfg == nil {
		return nil, nil
	}
	var out []Declared
	for _, a := range cfg.Accounts {
		d := Declared{Config: a}
		acct := model.BillingAccount{
			Provider: a.Provider, Kind: model.BillingAccountKind(a.Kind), Label: a.Label,
			Plan: a.Plan, PriceSource: a.PriceSource,
		}
		for _, id := range a.Identifiers {
			h := p.BillingHash(a.Provider, id.Type, id.Value)
			acct.Identifiers = append(acct.Identifiers, model.BillingIdentifier{Type: id.Type, Hash: h, KeyVersion: redact.BillingKeyVersion})
		}
		switch {
		case a.AccountID != "":
			acct.ID = a.AccountID
		case len(acct.Identifiers) > 0:
			acct.ID = redact.BillingAccountID(acct.Identifiers[0].Hash)
		default:
			prov := a.Provider
			if prov == "" {
				prov = "config"
			}
			h := p.BillingHash(prov, configKeyIdentifier, a.Key)
			acct.Identifiers = []model.BillingIdentifier{{Type: configKeyIdentifier, Hash: h, KeyVersion: redact.BillingKeyVersion}}
			acct.ID = redact.BillingAccountID(h)
			if acct.Provider == "" {
				acct.Provider = prov
			}
		}
		if acct.Label == "" && a.AccountID == "" {
			acct.Label = a.Key
		}
		d.Account = acct
		out = append(out, d)
	}
	for _, h := range cfg.Hosts {
		if h.Account != "" {
			continue
		}
		hash := p.BillingHash("local-energy", hostIdentifier, h.Name)
		out = append(out, Declared{
			Config: cost.AccountConfig{Key: "host:" + h.Name},
			Account: model.BillingAccount{
				ID: redact.BillingAccountID(hash), Provider: "local-energy", Kind: model.BillingKindLocalCompute,
				Label:       h.Name + " energy",
				Identifiers: []model.BillingIdentifier{{Type: hostIdentifier, Hash: hash, KeyVersion: redact.BillingKeyVersion}},
			},
		})
	}
	return out, nil
}

// accountSet is the billing accounts as the writer and roll-ups see them:
// merged accounts resolved to their target.
type accountSet struct {
	byID map[string]model.BillingAccount
}

func loadAccounts(ctx context.Context, st store.Store) (accountSet, error) {
	list, err := st.BillingAccounts(ctx)
	if err != nil {
		return accountSet{}, err
	}
	s := accountSet{byID: make(map[string]model.BillingAccount, len(list))}
	for _, a := range list {
		s.byID[a.ID] = a
	}
	return s, nil
}

// resolve follows merged_into to the surviving account id.
func (s accountSet) resolve(id string) string {
	for range 32 {
		a, ok := s.byID[id]
		if !ok || a.MergedInto == "" {
			return id
		}
		id = a.MergedInto
	}
	return id
}

func (s accountSet) get(id string) (model.BillingAccount, bool) {
	a, ok := s.byID[s.resolve(id)]
	return a, ok
}

// Display returns an account's label, or its ba_ id when unlabelled.
func Display(a model.BillingAccount) string {
	if a.Label != "" {
		return a.Label
	}
	return a.ID
}

// SyncConfig writes declared accounts and the config's cost-centre rules
// to the store. Run once at startup; config is authoritative for the
// fields it sets.
func SyncConfig(ctx context.Context, cs store.Cost, cfg *cost.Config, declared []Declared, now time.Time) error {
	keyToID := map[string]string{}
	for _, d := range declared {
		if err := cs.DeclareBillingAccount(ctx, d.Account, now); err != nil {
			return fmt.Errorf("declare %s: %w", d.Config.Key, err)
		}
		keyToID[d.Config.Key] = d.Account.ID
		if d.Config.CostCenter != "" {
			if err := cs.SetCostCenterRule(ctx, store.CostCenterRule{Kind: store.CostCenterByAccount, Value: d.Account.ID, CostCenter: d.Config.CostCenter}); err != nil {
				return err
			}
		}
	}
	if cfg == nil {
		return nil
	}
	for _, cc := range cfg.CostCenters {
		for _, a := range cc.Accounts {
			v := a
			if id, ok := keyToID[a]; ok {
				v = id
			}
			if err := cs.SetCostCenterRule(ctx, store.CostCenterRule{Kind: store.CostCenterByAccount, Value: v, CostCenter: cc.Name}); err != nil {
				return err
			}
		}
		for _, a := range cc.Agents {
			if err := cs.SetCostCenterRule(ctx, store.CostCenterRule{Kind: store.CostCenterByAgent, Value: a, CostCenter: cc.Name}); err != nil {
				return err
			}
		}
		for _, h := range cc.Hosts {
			if err := cs.SetCostCenterRule(ctx, store.CostCenterRule{Kind: store.CostCenterByHost, Value: h, CostCenter: cc.Name}); err != nil {
				return err
			}
		}
	}
	return nil
}

// costCenters resolves a row's cost centre: agent rules win over host
// rules, which win over account rules (by id, then label). One account
// serving several teams is split by agent/host rules (ADR 0005 §4).
type costCenters struct {
	agent, host, account map[string]string
}

func newCostCenters(rules []store.CostCenterRule) costCenters {
	c := costCenters{agent: map[string]string{}, host: map[string]string{}, account: map[string]string{}}
	for _, r := range rules {
		switch r.Kind {
		case store.CostCenterByAgent:
			c.agent[r.Value] = r.CostCenter
		case store.CostCenterByHost:
			c.host[r.Value] = r.CostCenter
		case store.CostCenterByAccount:
			c.account[strings.ToLower(r.Value)] = r.CostCenter
		}
	}
	return c
}

func (c costCenters) of(agent, host string, acct model.BillingAccount) string {
	if v, ok := c.agent[agent]; ok && agent != "" {
		return v
	}
	if v, ok := c.host[host]; ok && host != "" {
		return v
	}
	if acct.ID != "" {
		if v, ok := c.account[strings.ToLower(acct.ID)]; ok {
			return v
		}
		if v, ok := c.account[strings.ToLower(acct.Label)]; ok && acct.Label != "" {
			return v
		}
	}
	return ""
}
