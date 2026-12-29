-- Browser sessions of the admin (ADR 0003 "Browser sessions"). Only the
-- SHA-256 of the session token is stored, never the token itself.
-- admin_fp binds the session to the admin credential that created it
-- (config.SessionBinding); a session whose admin_fp differs from the
-- current one is invalid, so changing the admin token ends every session.
CREATE TABLE sessions (
    token_sha256 BLOB NOT NULL PRIMARY KEY CHECK (length(token_sha256) = 32),
    admin_fp     BLOB NOT NULL CHECK (length(admin_fp) = 32),
    created_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL
) WITHOUT ROWID;

CREATE INDEX sessions_expires_at ON sessions (expires_at);
