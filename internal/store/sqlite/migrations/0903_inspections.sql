-- WS9 inspection log (bee-inspired-design §16): snapshots of the inspection
-- tiles (name, status, reason) with the keeper's note, like a hive record.

CREATE TABLE inspections (
  id     TEXT    PRIMARY KEY,
  at_ns  INTEGER NOT NULL,
  note   TEXT    NOT NULL DEFAULT '',
  tiles  TEXT    NOT NULL DEFAULT '[]'
);
CREATE INDEX inspections_at ON inspections (at_ns);
