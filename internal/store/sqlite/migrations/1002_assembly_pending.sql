-- Sessions with stored records not yet assembled (docs/adr/0006). WriteBatch
-- marks each session it touches in the same transaction as the records;
-- assembly clears the mark only for the generation (seq) it read, so a
-- crash between store and assemble, or a write during assembly, leaves the
-- session pending and the next start reassembles it.
CREATE TABLE assembly_pending (
    runtime    TEXT NOT NULL,
    session_id TEXT NOT NULL,
    seq        INTEGER NOT NULL,
    marked_ns  INTEGER NOT NULL,
    PRIMARY KEY (runtime, session_id)
) WITHOUT ROWID;
