-- Billing accounts: a provider-agnostic layer above provider identifiers.
-- See docs/adr/0005-billing-accounts.md. Raw provider ids are never stored:
-- identifiers are keyed hashes (HMAC-SHA256 under the install/tenant key).

CREATE TABLE billing_accounts (
  id            TEXT    PRIMARY KEY,                -- 'ba_' + hash prefix of its first identifier
  provider      TEXT    NOT NULL,                   -- anthropic, openai, github-copilot, ...
  kind          TEXT    NOT NULL DEFAULT 'unknown', -- metered-api | subscription-plan | seat | local-compute | unknown
  label         TEXT    NOT NULL DEFAULT '',        -- owner-assigned name; '' = unlabelled
  plan          TEXT    NOT NULL DEFAULT '',        -- plan catalog id for subscription windows
  price_source  TEXT    NOT NULL DEFAULT '',
  merged_into   TEXT    NOT NULL DEFAULT '',        -- set when an admin merges accounts
  first_seen_ns INTEGER NOT NULL,
  last_seen_ns  INTEGER NOT NULL
);

CREATE TABLE billing_account_identifiers (
  identifier_hash TEXT    PRIMARY KEY,  -- full hex HMAC; raw id never stored
  account_id      TEXT    NOT NULL,
  identifier_type TEXT    NOT NULL,     -- e.g. anthropic.organization_id
  key_version     INTEGER NOT NULL,
  first_seen_ns   INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX billing_account_identifiers_account ON billing_account_identifiers (account_id);

ALTER TABLE cost_records ADD COLUMN billing_account_id TEXT NOT NULL DEFAULT '';
CREATE INDEX cost_records_billing_account ON cost_records (billing_account_id, start_ns);
