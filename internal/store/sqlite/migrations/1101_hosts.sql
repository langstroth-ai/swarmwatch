-- The machine each run and turn came from (host.name, else the host id),
-- for the Host column, the host filter and the Hosts page.
ALTER TABLE runs  ADD COLUMN host TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN host TEXT NOT NULL DEFAULT '';

CREATE INDEX runs_host  ON runs (host) WHERE host != '';
CREATE INDEX turns_host ON turns (host, start_ns) WHERE host != '';

-- Reassemble every stored session once (in the background, like crash
-- recovery) so runs and turns stored before this version gain their host.
INSERT OR IGNORE INTO assembly_pending (runtime, session_id, seq, marked_ns)
  SELECT DISTINCT runtime, session_id, 1, unixepoch() * 1000000000 FROM runs WHERE session_id != '';
