-- Ligus ids are pseudonymised (DESIGN.md §11, owner decision O4): the
-- exporter now replaces every device, host, agent, member/actor and
-- coordinator-holder id with a keyed pseudonym (HMAC under the install
-- salt) and keeps no agent display names. Rows written before this change
-- hold the raw ids and names.
--
-- They are dropped, not rewritten. Rewriting needs the install salt, which
-- the store never holds (and SQL migrations can't read), and run ids, span
-- ids and event ids are derived from the raw ids, so a rewrite would touch
-- every key and join of the Ligus data. The Ligus event log is the source
-- of truth: deleting the checkpoint makes the exporter re-read the log from
-- the start and rebuild everything with pseudonyms. History older than the
-- log still holds is lost; that is accepted (owner decision O4).
--
-- Dropped: the exporter's checkpoint and every ligus_* row; spans, events,
-- runs, turns, run links, run state, edges, stalls, self-reports, claims,
-- cost records and metrics of runtime 'ligus' (or of a Ligus run); alert
-- state and history whose labels can carry a Ligus id or agent name
-- (runtime ligus, or an agent, run, guard source or station label: the
-- engine re-derives current alerts on its next evaluation); and the tiles
-- of saved inspections (their per-agent grids can carry agent names; the
-- note and time are kept). Smoker windows are user-entered and expire on
-- their own; they are left alone.

DELETE FROM stalls WHERE run_id IN (SELECT id FROM runs WHERE runtime = 'ligus');
DELETE FROM edges WHERE runtime = 'ligus'
  OR from_run IN (SELECT id FROM runs WHERE runtime = 'ligus')
  OR to_run IN (SELECT id FROM runs WHERE runtime = 'ligus');
DELETE FROM run_links WHERE runtime = 'ligus';
DELETE FROM run_state WHERE runtime = 'ligus';
DELETE FROM turns WHERE runtime = 'ligus';
DELETE FROM runs WHERE runtime = 'ligus';
DELETE FROM spans WHERE runtime = 'ligus';
DELETE FROM events WHERE runtime = 'ligus';
DELETE FROM self_reports WHERE runtime = 'ligus';
DELETE FROM claims WHERE runtime = 'ligus';
DELETE FROM cost_records WHERE runtime = 'ligus';
DELETE FROM metric_points WHERE runtime = 'ligus';
DELETE FROM metric_rollups WHERE runtime = 'ligus';

DELETE FROM alerts WHERE json_extract(labels, '$.runtime') = 'ligus'
  OR json_type(labels, '$.agent') IS NOT NULL OR json_type(labels, '$.run_id') IS NOT NULL
  OR json_type(labels, '$.source') IS NOT NULL OR json_type(labels, '$.station') IS NOT NULL;
DELETE FROM alert_history WHERE json_extract(labels, '$.runtime') = 'ligus'
  OR json_type(labels, '$.agent') IS NOT NULL OR json_type(labels, '$.run_id') IS NOT NULL
  OR json_type(labels, '$.source') IS NOT NULL OR json_type(labels, '$.station') IS NOT NULL;

UPDATE inspections SET tiles = '[]' WHERE tiles != '[]';

DELETE FROM ligus_checkpoints;
DELETE FROM ligus_turns;
DELETE FROM ligus_proposals;
DELETE FROM ligus_workflow_runs;
DELETE FROM ligus_stage_runs;
DELETE FROM ligus_hosts;
DELETE FROM ligus_agents;
DELETE FROM ligus_edge_hints;
