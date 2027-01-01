-- WS9 colony views (docs/brand/bee-inspired-design.md, [sw] features):
-- indexes for reading events by name and edges by hand-off time.

CREATE INDEX events_name_time ON events (name, time_ns);
CREATE INDEX edges_ready      ON edges (ready_ns);
CREATE INDEX edges_claimed    ON edges (claimed_ns);
