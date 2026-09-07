# Hosted PostgreSQL index store and standalone indexer service

`nostrig-2e0h`. Surfaced by the `nostrig-u7yf` inventory audit: the replacement
plan committed to `internal/indexstore/postgres`, `migrations/postgres/`, and
`cmd/manifest-indexer` in §8, and a repo-wide search matched only the plan.

## What this is for

The CLI embeds an indexer because one operator's workspace is both the thing
that folds relay events into a projection and the thing that reads it. A hosted
deployment separates those: one **write coordinator** follows the relays and
folds, and **read replicas** serve the projection to many callers. SQLite cannot
be shared by processes on different hosts, so the hosted path needs a backend
that can. That is the entire reason PostgreSQL exists here.

Nothing about the trust model changes. Repository state is decided by
caller-signed Nostr operations from granted principals, folded by the CRDT
materializer. The index is a **disposable projection**: an operator who drops
the database loses no history, because history lives in signed events on relays
and in archives of them.

## There is one SQL corpus, not two

The store contract has roughly 200 methods across `ReadTx` and `WriteTx`. Two
hand-written implementations of it would drift, and the specific thing they
would drift on is the property the hosted path exists to preserve: that the same
canonical event stream folds to a **byte-identical projection** wherever it is
held. Callers compare projection snapshots across workspaces to decide whether
an index is current, so a backend that folded to a merely *equivalent* answer --
same tasks in a different order, an integer where a string was -- would break
that comparison while looking correct in isolation.

So the statements live once, in `internal/indexstore/sqlcore`, written in
SQLite's idiom. `internal/indexstore/sqlite` and `internal/indexstore/postgres`
are `Dialect` implementations over that corpus, and each backend package
contributes only what is genuinely its own.

`sqlcore.Dialect` is the complete, closed list of what a backend may change. It
is short on purpose: a backend needing something not on it is a compile error
rather than a silent behavioral difference.

## What actually differs

Everything below is the whole set. Anything not listed is identical by
construction.

| Concern | SQLite | PostgreSQL |
| --- | --- | --- |
| Placeholders | `?` | `$n` |
| Storage types | `TEXT` / `INTEGER` / `BLOB` | `TEXT COLLATE "C"` / `BIGINT` / `BYTEA` |
| Write transaction | `BEGIN IMMEDIATE` | `BEGIN ISOLATION LEVEL SERIALIZABLE` |
| Substring search | `instr(h, n)` | `strpos(h, n)` |
| Two-argument scalars | `MIN(a,b)` / `MAX(a,b)` | `LEAST(a,b)` / `GREATEST(a,b)` |
| Ignore-on-conflict | `INSERT OR IGNORE` | `INSERT ... ON CONFLICT DO NOTHING` |
| Full text | FTS5 `MATCH`, when the build has it | `tsvector @@ tsquery` over a GIN index |
| Post-migration check | `PRAGMA foreign_key_check` | none needed; FKs validate per statement |
| Migration ledger | `INTEGER PRIMARY KEY` | `BIGINT` (`INTEGER` is 32-bit and a ns timestamp overflows it) |

Three decisions inside that table are load-bearing enough to state plainly.

### Flag columns stay integral

SQLite has no boolean type; 0/1 flags are `INTEGER`. The PostgreSQL mirror keeps
them `BIGINT` rather than promoting them to `BOOLEAN`. That keeps the two
schemas structurally identical, so predicates like `deleted=0` are written once
and port unchanged, and it removes an entire class of per-column judgement --
there are ~30 integral columns and deciding which are "really" booleans is
exactly the kind of call that goes wrong silently.

Some call sites bind a Go `bool` to those columns. SQLite's driver accepts it;
PostgreSQL will not encode a bool into a bigint, so `dialect.CoerceArg` narrows
it. That is sound only because **no parameter in the corpus appears in boolean
expression position**, where a bool would be correct and an integer wrong. One
place would otherwise have -- the include-deleted predicate in `ListComments` --
and it is written `?=1` for exactly this reason.

### Text is byte-ordered, and that is enforced

This store's projections are **ordered data**: replay order, cursor paging, and
digest inputs are all `ORDER BY <text column>`, and SQLite compares text
bytewise. A PostgreSQL database created under a glibc locale such as
`en_US.utf8` orders those same columns differently and would produce a
projection that is internally consistent and quietly different from every other
backend -- byte-identity would fail, and it would fail for a reason nobody would
look for.

Two defenses, because this one is silent:

1. Every text column in `internal/indexstore/postgres/migrations/` is declared
   `COLLATE "C"`, so ordering is a property of the schema rather than of how the
   operator ran `initdb`.
2. `Open` refuses an index whose text columns are not `COLLATE "C"`, so a
   database migrated by a hand-edited or older set is rejected rather than
   served. `TestRejectsNonByteOrderedText` proves the guard fires by mutating a
   column back.

Note this hazard is *masked* on Alpine/musl images, whose `en_US.utf8` behaves
like `C`. Testing only there would have hidden it.

### Search accelerates on both backends, and ranks on neither

**No backend ever ranks.** This is the fact the whole design rests on, and it is
easy to miss because it is unusual. Relevance, matched fields, snippets, and
tie-breaking are computed in Go by `internal/search.Score` over the canonical
search document: an integer sum of per-field weights (title 8, description 4,
design 3, notes 2, comments 1) counted per occurrence, with the task ID breaking
ties. FTS5's `bm25()` and PostgreSQL's `ts_rank_cd()` are never called.

That is why the usual cross-backend search problem does not arise here. BM25 and
cover density genuinely disagree, and a store that delegated ranking to its
engine would have to choose between a fast Postgres search and a portable one.
This store delegates only **candidate selection** -- "which rows contain all of
these hashed terms?" -- which is a question both engines answer identically
because it has one right answer.

So each backend's full-text engine is a filter in front of a shared ranker:

| | Candidate filter | Ranking |
| --- | --- | --- |
| SQLite, FTS5 available | `hashed_tokens MATCH 'h1 AND h2'` | `internal/search.Score` |
| SQLite, no FTS5 | `instr(hashed_tokens, ' h1 ') > 0` per term | `internal/search.Score` |
| PostgreSQL, accelerated | `hashed_lexemes @@ 'h1 & h2'::tsquery` | `internal/search.Score` |
| PostgreSQL, `force_fallback` | `strpos(hashed_tokens, ' h1 ') > 0` per term | `internal/search.Score` |

All four rows return the same hits, in the same order, with the same scores and
snippets. `TestSearchIsByteIdenticalAcrossBackendsAndSearchModes` compares all
four fingerprints byte for byte, and a probe that widened the PostgreSQL
predicate from `&` to `|` fails it.

Because acceleration changes no answer, `require_fts5` is now **satisfiable on
PostgreSQL** rather than refused. It asks "must this deployment have accelerated
search?", and PostgreSQL can now say yes. `force_fallback` remains the way to
turn the accelerator off, and it too returns identical results.

#### The accelerator does not parse its tokens

The GIN column is built with `array_to_tsvector(string_to_array(hashed_tokens, ' '))`,
not the more obvious `to_tsvector('simple', hashed_tokens)`. Stored tokens are
sha256 hex, and PostgreSQL's default text-search parser reads a hash whose head
has scientific-notation shape as **two** lexemes -- `sha256("z9")` is
`91154e3dc6d41b78...` and parses as `'91154e3'` + `'dc6d41b78...'`.

Being precise about this, because the reason is not what it first looks like:
**the parsing spelling still matches correctly**, since `to_tsquery` splits the
same string the same way, and it passes every behavioral test in the suite. It
is avoided for three reasons that cost nothing to avoid -- it makes correctness
depend on PostgreSQL's number grammar and on two functions continuing to agree
about it, it inflates a document to as many as 2N lexemes against `tsvector`'s
size and position ceilings, and it erases token boundaries so a phrase query can
straddle two different hashes. `array_to_tsvector` takes lexemes verbatim, the
query side casts straight to `tsquery` which also does not parse, and both are
`IMMUTABLE` so the column can be `GENERATED ... STORED` and indexed.

Since every behavioral test passes either way, the choice is pinned
structurally: `TestAcceleratorStoresOneLexemePerTerm` asserts one stored lexeme
per hashed term, and fails under the parsing spelling.

#### Where the table lives

`task_search_fts` is created by `EnsureSearchIndex`, not by a migration file, for
the same reason SQLite's virtual table is: whether the accelerator exists is a
property of the running engine and the operator's `SearchMode`, not of the schema
version. It also keeps the two migration sets equal in count, which
`TestSchemaVersionParity` requires. Its four base columns are spelled exactly as
SQLite's are, so every shared statement -- the projection write, the generation
reset, and the FTS/document identity check in `integrity.go` -- runs verbatim on
both backends.

## Migrations

`internal/indexstore/postgres/migrations/` mirrors the SQLite set one file per
version. The two sets must always have the same **count**, because a store's
schema version is the number of its migrations and callers compare versions
across backends; `TestSchemaVersionParity` holds that.

The historical data backfills in the SQLite set (versions 3, 5, 6, 7, 8) are
no-ops on PostgreSQL: no PostgreSQL index predates them, so there is never data
for them to convert.

**Deviation from the plan.** §8 named `migrations/sqlite/` and
`migrations/postgres/` at the repository root. The as-built convention is
package-embedded migrations, and `go:embed` cannot reach outside its package
directory, so both sets live beside the backend that owns them. Same two sets,
different path.

## `cmd/manifest-indexer`

The coordinator half of the hosted split. It opens either backend from
configuration, follows the configured relays, folds into the projection, and
serves the readiness/status surface. It holds **no signing key**.

```yaml
repository: 30617:<pubkey>:manifest
relays:
  - wss://relay.sharegap.net
  - wss://nos.lol
backend: postgres          # or: sqlite
dsn: postgres://indexer:...@db.internal:5432/manifest
health_addr: 127.0.0.1:8474
```

`MANIFEST_INDEXER_DSN`, `MANIFEST_INDEXER_BACKEND`, `MANIFEST_INDEXER_HEALTH_ADDR`,
`MANIFEST_REPO_ADDR`, and `NOSTR_RELAY` override the file, so a deployment need
not put a password on disk. The DSN is never logged or echoed: `-check` output
omits it and the status surface carries only a redacted `postgres://host/db`
descriptor.

Configuration is validated before anything is opened. A configuration naming no
repository, no relays, or a backend whose connection details are missing --
or one that sets `dsn` while selecting `sqlite`, which means the operator
believes they configured PostgreSQL -- is refused. An indexer that came up
healthy while indexing nothing is one an operator discovers from a caller's
error report.

## Running it

```
make acceptance-postgres
```

provisions a disposable C-collated PostgreSQL and runs the store conformance
suite plus the cross-backend proof. It is part of `make check`.

It is a separate target because it needs Docker, and `go test ./...` must stay
runnable without it: the PostgreSQL tests **skip** when `MANIFEST_POSTGRES_DSN`
is unset rather than failing.

## Acceptance

| Criterion | Where |
| --- | --- |
| Conformance harness passes on PostgreSQL | `postgres.TestStoreConformance` |
| SQLite and PostgreSQL produce byte-identical `ProjectionSnapshot` bytes from one canonical stream | `indexer.TestSQLiteAndPostgresProjectByteIdentically` |
| Schema version round-trips identically | `postgres.TestSchemaVersionParity` |
| `manifest-indexer` starts, ingests, serves reads | `cmd/manifest-indexer` config contract + `make test-binaries` |

The cross-backend test compares the **serialized** snapshot, because bytes are
what callers actually exchange, and asserts the corpus was non-empty so
byte-equality cannot pass vacuously.
