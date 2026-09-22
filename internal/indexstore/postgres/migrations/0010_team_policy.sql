-- PostgreSQL mirror of 0010_team_policy.sql
--
-- Hand-maintained in lockstep with the SQLite migration of the same version.
-- TestMigrationDialectParity (internal/indexstore) fails the build if the two
-- diverge by anything other than the dialect deltas below. The two sets must
-- always have the same count, because a store's
-- schema version is the number of its migrations and both backends must report
-- the same one.
--
-- Dialect deltas, and only these:
--   BLOB    -> BYTEA
--   INTEGER -> BIGINT          (0/1 flag columns stay integral, so the two
--                               schemas stay structurally identical and one SQL
--                               corpus serves both)
--   TEXT    -> TEXT COLLATE "C"
--
-- The collation is load-bearing. Ordering is part of this store's contract --
-- replay order, cursor paging, and digest inputs are all "ORDER BY text" -- and
-- SQLite compares TEXT bytewise. A PostgreSQL database created with a glibc
-- locale such as en_US.utf8 would order those same columns differently and
-- produce a different, still self-consistent, projection. Pinning the column
-- collation makes byte-identical projections a property of the schema rather
-- than of how the operator happened to run initdb.

-- Team-policy projections. Every table is generation-scoped and disposable:
-- projections are rebuilt from retained valid events, so this migration
-- deliberately performs no raw-data backfill. Quarantined team-policy inputs
-- become effective again through rebuild or RetryAuthorization.
--
-- No column in this migration may hold a secret, a group key, or ciphertext.
-- The epoch key exists only inside NIP-59 delivery and never reaches the index.

ALTER TABLE valid_events ADD COLUMN organization_coordinate TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN team_coordinate TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN grant_principal TEXT COLLATE "C" NOT NULL DEFAULT '';
CREATE INDEX valid_events_team_replay_idx
    ON valid_events(repository, team_coordinate, created_at, event_id);
CREATE INDEX valid_events_organization_replay_idx
    ON valid_events(repository, organization_coordinate, created_at, event_id);

CREATE TABLE organization_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    organization_id TEXT COLLATE "C" NOT NULL,
    visibility TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, coordinate),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX organization_projection_lookup_idx
    ON organization_projections(repository, generation_id, organization_id, coordinate);

CREATE TABLE team_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    organization TEXT COLLATE "C" NOT NULL,
    parent TEXT COLLATE "C" NOT NULL,
    team_id TEXT COLLATE "C" NOT NULL,
    visibility TEXT COLLATE "C" NOT NULL,
    hierarchy_depth BIGINT NOT NULL CHECK (hierarchy_depth > 0),
    event_id TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, coordinate),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX team_projection_organization_idx
    ON team_projections(repository, generation_id, organization, coordinate);
CREATE INDEX team_projection_parent_idx
    ON team_projections(repository, generation_id, parent, coordinate);

CREATE TABLE role_grant_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL,
    principal TEXT COLLATE "C" NOT NULL,
    grant_id TEXT COLLATE "C" NOT NULL,
    parent_grant_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    state TEXT COLLATE "C" NOT NULL,
    delegated_key TEXT COLLATE "C" NOT NULL DEFAULT '',
    expires_at BIGINT,
    delegation_depth BIGINT NOT NULL CHECK (delegation_depth > 0),
    issued_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    scope_digest TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, team, principal),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX role_grant_delegated_key_idx
    ON role_grant_projections(repository, generation_id, delegated_key, team, principal);
CREATE INDEX role_grant_state_expiry_idx
    ON role_grant_projections(repository, generation_id, state, expires_at, team, principal);
CREATE INDEX role_grant_parent_idx
    ON role_grant_projections(repository, generation_id, parent_grant_id, team, principal);
CREATE UNIQUE INDEX role_grant_id_idx
    ON role_grant_projections(repository, generation_id, grant_id);

CREATE TABLE team_security_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL,
    epoch BIGINT NOT NULL,
    epoch_rotation_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    frontier_digest TEXT COLLATE "C" NOT NULL,
    rotation_required BIGINT NOT NULL CHECK (rotation_required IN (0, 1)),
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, team),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX team_security_epoch_idx
    ON team_security_projections(repository, generation_id, epoch, team);
