CREATE TABLE IF NOT EXISTS sessions (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    platform          TEXT    NOT NULL,
    user_id           TEXT    NOT NULL,
    chat_id           TEXT    NOT NULL,
    thread_id         TEXT    NOT NULL DEFAULT '',
    kernel_session_id TEXT    NOT NULL DEFAULT '',
    backend           TEXT    NOT NULL DEFAULT 'claudecode',
    workdir           TEXT    NOT NULL DEFAULT '',
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    UNIQUE (platform, user_id, chat_id, thread_id)
);

CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC);

CREATE TABLE IF NOT EXISTS task_metadata (
    session_id  INTEGER PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    title       TEXT    NOT NULL DEFAULT '',
    archived_at INTEGER
);

CREATE TABLE IF NOT EXISTS runs (
    id         TEXT    PRIMARY KEY,
    session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    status     TEXT    NOT NULL,
    started_at INTEGER NOT NULL,
    ended_at   INTEGER
);

CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id, started_at DESC);

CREATE TABLE IF NOT EXISTS approvals (
    id            TEXT    PRIMARY KEY,
    run_id        TEXT    NOT NULL,
    permission_id TEXT    NOT NULL,
    tool          TEXT    NOT NULL DEFAULT '',
    args_digest   TEXT    NOT NULL DEFAULT '',
    status        TEXT    NOT NULL,
    created_at    INTEGER NOT NULL,
    resolved_at   INTEGER
);

CREATE INDEX IF NOT EXISTS idx_approvals_run ON approvals(run_id);

CREATE TABLE IF NOT EXISTS processed_events (
    platform   TEXT    NOT NULL,
    event_id   TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (platform, event_id)
);

CREATE TABLE IF NOT EXISTS scheduled_task_state (
    task_id     TEXT    PRIMARY KEY,
    last_run_at INTEGER NOT NULL,
    last_status TEXT    NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL
);
