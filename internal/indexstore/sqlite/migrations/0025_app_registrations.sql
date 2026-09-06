-- App-registration projections are generation-scoped and disposable. The
-- signed kind-30910 revisions are the authority; rebuild recreates these rows.
--
-- There is no secret column and no place for one: the signed entity carries no
-- client secret, so the projection cannot leak what was never published.
CREATE TABLE app_registration_revisions (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    app_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    origins_event_id TEXT NOT NULL,
    completeness TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX app_registration_revision_identity_idx
    ON app_registration_revisions(repository, generation_id, app_id, created_at, event_id);
CREATE INDEX app_registration_revision_previous_idx
    ON app_registration_revisions(repository, generation_id, app_id, previous_event_id);

CREATE TABLE app_registration_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    app_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    name TEXT NOT NULL,
    contact_pubkey TEXT NOT NULL,
    revoked INTEGER NOT NULL DEFAULT 0,
    event_id TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    app_id TEXT NOT NULL,
    app_coordinate TEXT NOT NULL,
    scope_profile TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, app_id, scope_profile),
    FOREIGN KEY (repository, generation_id, app_id)
        REFERENCES app_registration_projections(repository, generation_id, app_id) ON DELETE CASCADE
);
CREATE INDEX app_registration_scope_profile_reverse_idx
    ON app_registration_scope_profiles(repository, generation_id, scope_profile, app_coordinate);
