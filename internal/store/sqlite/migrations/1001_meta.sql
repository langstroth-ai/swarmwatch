-- Install-level facts the server checks on start (docs/adr/0006): the salt
-- check value (an HMAC of a constant under the install salt, never the salt
-- itself), so a server started with a different salt refuses instead of
-- splitting every identity hash in two.
CREATE TABLE meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;
