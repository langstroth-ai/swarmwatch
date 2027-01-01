-- Inference calls: model-call spans without an agent session (a gateway or
-- proxy reporting the requests it served). They live in spans; this index
-- lets the inference view read a window of them without scanning agents'
-- spans.
CREATE INDEX spans_sessionless ON spans (start_ns) WHERE session_id = '';
