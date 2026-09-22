-- PostgreSQL mirror of 0024_identity.sql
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

CREATE TABLE identity_authority_revisions (repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, event_id TEXT COLLATE "C" NOT NULL, author TEXT COLLATE "C" NOT NULL, created_at BIGINT NOT NULL, completeness TEXT COLLATE "C" NOT NULL, record_json BYTEA NOT NULL, PRIMARY KEY(repository,generation_id,event_id));
CREATE TABLE identity_authority_projections (repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, event_id TEXT COLLATE "C" NOT NULL, author TEXT COLLATE "C" NOT NULL, created_at BIGINT NOT NULL, completeness TEXT COLLATE "C" NOT NULL, row_revision BIGINT NOT NULL, record_json BYTEA NOT NULL, PRIMARY KEY(repository,generation_id));
CREATE TABLE identity_binding_revisions (repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, subject_hash TEXT COLLATE "C" NOT NULL, event_id TEXT COLLATE "C" NOT NULL, author TEXT COLLATE "C" NOT NULL, created_at BIGINT NOT NULL, pubkey TEXT COLLATE "C" NOT NULL, issuer TEXT COLLATE "C" NOT NULL, action TEXT COLLATE "C" NOT NULL, completeness TEXT COLLATE "C" NOT NULL, record_json BYTEA NOT NULL, PRIMARY KEY(repository,generation_id,subject_hash,event_id));
CREATE TABLE identity_binding_projections (repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, subject_hash TEXT COLLATE "C" NOT NULL, event_id TEXT COLLATE "C" NOT NULL, author TEXT COLLATE "C" NOT NULL, created_at BIGINT NOT NULL, pubkey TEXT COLLATE "C" NOT NULL, issuer TEXT COLLATE "C" NOT NULL, action TEXT COLLATE "C" NOT NULL, completeness TEXT COLLATE "C" NOT NULL, row_revision BIGINT NOT NULL, record_json BYTEA NOT NULL, PRIMARY KEY(repository,generation_id,subject_hash));
CREATE INDEX identity_binding_projection_principal ON identity_binding_projections(repository,generation_id,pubkey,action,issuer,subject_hash);
CREATE INDEX identity_binding_revision_order ON identity_binding_revisions(repository,generation_id,subject_hash,created_at,event_id);
