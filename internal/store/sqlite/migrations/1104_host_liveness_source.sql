-- The per-source ingest token a host's liveness came with (swarmwatch.ingest.source):
-- a host first reported under a source is bound to it, so another token
-- holder cannot keep it alive or mark it offline. '' = the shared token or none.
ALTER TABLE host_liveness ADD COLUMN source TEXT NOT NULL DEFAULT '';
