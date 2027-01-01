package sqlite

import (
	"context"
	"fmt"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

// RecordBillingSightings implements store.Store.
func (s *Store) RecordBillingSightings(ctx context.Context, sightings []model.BillingSighting) error {
	if len(sightings) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, b := range sightings {
		t := ns(b.Time)
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_account_identifiers
			(identifier_hash, account_id, identifier_type, key_version, first_seen_ns) VALUES (?,?,?,?,?)
			ON CONFLICT (identifier_hash) DO NOTHING`,
			b.Identifier.Hash, b.AccountID, b.Identifier.Type, b.Identifier.KeyVersion, t); err != nil {
			return fmt.Errorf("billing identifier: %w", err)
		}
		// The identifier may already belong to another account (merged).
		var acct string
		if err := tx.QueryRowContext(ctx, `SELECT account_id FROM billing_account_identifiers WHERE identifier_hash = ?`,
			b.Identifier.Hash).Scan(&acct); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_accounts (id, provider, kind, first_seen_ns, last_seen_ns)
			VALUES (?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET
			  first_seen_ns = MIN(first_seen_ns, excluded.first_seen_ns),
			  last_seen_ns  = MAX(last_seen_ns, excluded.last_seen_ns)`,
			acct, b.Provider, string(model.BillingKindUnknown), t, t); err != nil {
			return fmt.Errorf("billing account: %w", err)
		}
	}
	return tx.Commit()
}

// BillingAccounts implements store.Store.
func (s *Store) BillingAccounts(ctx context.Context) ([]model.BillingAccount, error) {
	out, err := s.billingAccountRows(ctx)
	if err != nil {
		return nil, err
	}
	pos := make(map[string]int, len(out))
	for i, a := range out {
		pos[a.ID] = i
	}
	ids, err := s.db.QueryContext(ctx, `SELECT account_id, identifier_type, identifier_hash, key_version
		FROM billing_account_identifiers ORDER BY first_seen_ns, identifier_hash`)
	if err != nil {
		return nil, err
	}
	defer ids.Close()
	for ids.Next() {
		var acct string
		var id model.BillingIdentifier
		if err := ids.Scan(&acct, &id.Type, &id.Hash, &id.KeyVersion); err != nil {
			return nil, err
		}
		if i, ok := pos[acct]; ok {
			out[i].Identifiers = append(out[i].Identifiers, id)
		}
	}
	return out, ids.Err()
}

func (s *Store) billingAccountRows(ctx context.Context) ([]model.BillingAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, provider, kind, label, plan, price_source, merged_into, first_seen_ns, last_seen_ns
		FROM billing_accounts ORDER BY first_seen_ns, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.BillingAccount
	for rows.Next() {
		var a model.BillingAccount
		var kind string
		var first, last int64
		if err := rows.Scan(&a.ID, &a.Provider, &kind, &a.Label, &a.Plan, &a.PriceSource, &a.MergedInto, &first, &last); err != nil {
			return nil, err
		}
		a.Kind, a.FirstSeen, a.LastSeen = model.BillingAccountKind(kind), fromNS(first), fromNS(last)
		out = append(out, a)
	}
	return out, rows.Err()
}

// LabelBillingAccount implements store.Store.
func (s *Store) LabelBillingAccount(ctx context.Context, id, label string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE billing_accounts SET label = ? WHERE id = ?`, label, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}
