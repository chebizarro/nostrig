-- PostgreSQL mirror of 0025_app_registrations.sql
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

-- App-registration projections are generation-scoped and disposable. The
-- signed kind-30910 revisions are the authority; rebuild recreates these rows.
--
-- There is no secret column and no place for one: the signed entity carries no
-- client secret, so the projection cannot leak what was never published.
CREATE TABLE app_registration_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    app_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    origins_event_id TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX app_registration_revision_identity_idx
    ON app_registration_revisions(repository, generation_id, app_id, created_at, event_id);
CREATE INDEX app_registration_revision_previous_idx
    ON app_registration_revisions(repository, generation_id, app_id, previous_event_id);

CREATE TABLE app_registration_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    app_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    name TEXT COLLATE "C" NOT NULL,
    contact_pubkey TEXT COLLATE "C" NOT NULL,
    revoked BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, app_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX app_registration_projection_coordinate_idx
    ON app_registration_projections(repository, generation_id, coordinate);
CREATE INDEX app_registration_projection_order_idx
    ON app_registration_projections(repository, generation_id, revoked, name, coordinate);

-- Scope profiles are normalized from the winning revision so a reader can ask
-- "which apps requested task:write" without decoding every record. There is no
-- independently writable copy: the signed profile list is the only authority.
CREATE TABLE app_registration_scope_profiles (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    app_id TEXT COLLATE "C" NOT NULL,
    app_coordinate TEXT COLLATE "C" NOT NULL,
    scope_profile TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, app_id, scope_profile),
    FOREIGN KEY (repository, generation_id, app_id)
        REFERENCES app_registration_projections(repository, generation_id, app_id) ON DELETE CASCADE
);
CREATE INDEX app_registration_scope_profile_reverse_idx
    ON app_registration_scope_profiles(repository, generation_id, scope_profile, app_coordinate);
