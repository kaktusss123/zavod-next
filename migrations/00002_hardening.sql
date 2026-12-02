-- +goose Up
-- +goose StatementBegin

CREATE TABLE runtime_leases_new (
    session_id        TEXT    PRIMARY KEY,
    launch_attempt_id INTEGER NOT NULL,
    pid               INTEGER NOT NULL,
    pgid              INTEGER NOT NULL,
    process_identity  TEXT    NOT NULL DEFAULT '',
    started_at        TEXT    NOT NULL
);

INSERT INTO runtime_leases_new (session_id, launch_attempt_id, pid, pgid, process_identity, started_at)
SELECT session_id, launch_attempt_id, pid, pgid, '', started_at
FROM runtime_leases;

DROP TABLE runtime_leases;

ALTER TABLE runtime_leases_new RENAME TO runtime_leases;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

CREATE TABLE runtime_leases_old (
    session_id        TEXT    PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
    launch_attempt_id INTEGER NOT NULL,
    pid               INTEGER NOT NULL,
    pgid              INTEGER NOT NULL,
    started_at        TEXT    NOT NULL
);

INSERT INTO runtime_leases_old (session_id, launch_attempt_id, pid, pgid, started_at)
SELECT rl.session_id, rl.launch_attempt_id, rl.pid, rl.pgid, rl.started_at
FROM runtime_leases rl
INNER JOIN sessions s ON s.id = rl.session_id;

DROP TABLE runtime_leases;

ALTER TABLE runtime_leases_old RENAME TO runtime_leases;

-- +goose StatementEnd
