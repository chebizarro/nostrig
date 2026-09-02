-- Team-policy projections. Every table is generation-scoped and disposable:
-- projections are rebuilt from retained valid events, so this migration
-- deliberately performs no raw-data backfill. Quarantined team-policy inputs
-- become effective again through rebuild or RetryAuthorization.
--
-- No column in this migration may hold a secret, a group key, or ciphertext.
-- The epoch key exists only inside NIP-59 delivery and never reaches the index.

ALTER TABLE valid_events ADD COLUMN organization_coordinate TEXT NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN team_coordinate TEXT NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN grant_principal TEXT NOT NULL DEFAULT '';
CREATE INDEX valid_events_team_replay_idx
    ON valid_events(repository, team_coordinate, created_at, event_id);
CREATE INDEX valid_events_organization_replay_idx
    ON valid_events(repository, organization_coordinate, created_at, event_id);

CREATE TABLE organization_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    organization_id TEXT NOT NULL,
    visibility TEXT NOT NULL,
    event_id TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, coordinate),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX organization_projection_lookup_idx
    ON organization_projections(repository, generation_id, organization_id, coordinate);

CREATE TABLE team_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    organization TEXT NOT NULL,
    parent TEXT NOT NULL,
    team_id TEXT NOT NULL,
    visibility TEXT NOT NULL,
    hierarchy_depth INTEGER NOT NULL CHECK (hierarchy_depth > 0),
    event_id TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, coordinate),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX team_projection_organization_idx
    ON team_projections(repository, generation_id, organization, coordinate);
CREATE INDEX team_projection_parent_idx
    ON team_projections(repository, generation_id, parent, coordinate);

CREATE TABLE role_grant_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    team TEXT NOT NULL,
    principal TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    parent_grant_id TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL,
    delegated_key TEXT NOT NULL DEFAULT '',
    expires_at INTEGER,
    delegation_depth INTEGER NOT NULL CHECK (delegation_depth > 0),
    issued_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    scope_digest TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    team TEXT NOT NULL,
    epoch INTEGER NOT NULL,
    epoch_rotation_event_id TEXT NOT NULL DEFAULT '',
    frontier_digest TEXT NOT NULL,
    rotation_required INTEGER NOT NULL CHECK (rotation_required IN (0, 1)),
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, team),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX team_security_epoch_idx
    ON team_security_projections(repository, generation_id, epoch, team);
