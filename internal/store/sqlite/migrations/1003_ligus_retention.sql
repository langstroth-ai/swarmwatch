-- Retention for the Ligus exporter tables: the retention pass
-- (store.Maintainer.Prune) deletes Ligus rows whose last activity is older
-- than the raw retention. Turns, proposals, workflow and stage runs carry
-- their own times; edge hints, agents and hosts did not, so they gain the
-- time the exporter last wrote them. Existing rows count as written now,
-- so nothing is pruned before a full retention period has passed.

ALTER TABLE ligus_edge_hints ADD COLUMN updated_ns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ligus_agents     ADD COLUMN updated_ns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ligus_hosts      ADD COLUMN updated_ns INTEGER NOT NULL DEFAULT 0;

UPDATE ligus_edge_hints SET updated_ns = unixepoch() * 1000000000;
UPDATE ligus_agents     SET updated_ns = unixepoch() * 1000000000;
UPDATE ligus_hosts      SET updated_ns = unixepoch() * 1000000000;

CREATE INDEX ligus_edge_hints_updated ON ligus_edge_hints (updated_ns);
CREATE INDEX ligus_turns_age          ON ligus_turns (max(created_ns, completed_ns));
CREATE INDEX ligus_proposals_age      ON ligus_proposals (max(created_ns, decided_ns, applied_ns));
CREATE INDEX ligus_workflow_runs_age  ON ligus_workflow_runs (max(started_ns, updated_ns, ended_ns));
