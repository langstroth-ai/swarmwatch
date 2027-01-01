-- WS1: outcome of model-call, tool-call and turn events (success, error,
-- refused), set by the normaliser (e.g. claude_code.api_error -> error,
-- claude_code.api_refusal -> refused). '' for events that report no outcome.
ALTER TABLE events ADD COLUMN outcome TEXT NOT NULL DEFAULT '';
