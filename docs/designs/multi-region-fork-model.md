# Multi-region is by fork (Fork-Per-Region)

Status: decided (nostrig-ntu1, Phase 3 operational hardening workstream nostrig-3j4).

This is the canonical record of one decision: **how Manifest runs in more than one
region.** The design docs and acceptance ledgers that used to file this as an open
"multi-region replication" question now point here. The short answer is that there
is no multi-region *replication* — there is **Fork-Per-Region**.

## The decision

A second region is a **second deployment** — a *fork* — not a replica of the first.
Each fork is self-contained and has no authority over any other:

- **Separate deployment.** Its own coordinator process, its own index, its own
  hosting. Nothing in one fork's runtime path reaches into another's.
- **Separate coordination epoch.** The repository policy names a single
  coordination-epoch authority and fails closed (`ErrCoordinationEpochUnsafe`)
  unless exactly one signer owns it. Each fork owns *its own* epoch; no epoch spans
  two forks.
- **Separate signer.** A fork is provisioned with its own signing identity. It never
  holds, borrows, or hands off another fork's key.
- **Separate policy hierarchy.** Each fork has its own signed policy root. There is
  no shared root under which two forks are branches of one authority; they are two
  authorities.

Wherever an earlier draft implied that a single logical deployment could stretch
across regions and let two of them accept writes, read this instead: **anyone who
wants two regions writing gets two logical deployments.**

## What is explicitly declined, and why

Two models were considered and are **declined**:

1. **Signed merge rule** — a protocol rule that reconciles two divergent
   coordination authorities into one canonical history. This does not exist, and
   building it would be a *protocol* change, not a deployment one. The schema has no
   record type that expresses "these two epoch authorities agree, and here is the
   merge," and the policy fails closed against any authority it cannot verify against
   a single signer. Inventing joint authority means inventing both the schema and the
   trust rules the policy is deliberately built to refuse.

2. **Elective failover with epoch handover** — one region electively surrendering
   its epoch to another during a partition. This is the same problem wearing a
   procedure: at the moment of handover there are, however briefly, two claimants to
   one epoch, and no verifier can check which one a given event was authored under.
   The fail-closed epoch check is exactly the guard that would have to be weakened to
   allow it.

The reason both fail is the same and is worth stating once: **"who wins when two
regions diverge" is a signed coordination-authority question, not an infrastructure
one.** In this system authority is signed policy. Answering the question in
infrastructure — by replicating a coordinator across regions — would bake an
unverifiable answer into plumbing, where no verifier could check it. Fork-Per-Region
answers it by never letting divergence arise under one authority: each fork has
exactly one authority, and two forks never share one.

## How two forks may interact

They may **observe** each other and they may **not author** for each other.

- Forks may share a **relay set**. Nostr relays are public event stores; a fork can
  subscribe to another fork's public events over a shared relay just as any client
  can. This is read-only observation and it is safe.
- No fork can **author under another fork's epoch.** An event signed by fork A's
  signer is admitted only under fork A's policy; fork B's fold rejects it as
  unauthorized, because B's authority is B's signer alone.

The practical consequence, worth making explicit so nobody builds on a false
assumption: **there is no "cross-region query" or "cross-region write" feature, and
there will not be one.** A reader who sees two forks sharing relays must not conclude
that their histories are a single queryable corpus with one authority. They are two
corpora that happen to be visible over the same transport. Anything that needs one
authoritative answer belongs to one fork.

## Operational guidance: provisioning a second region

To stand up a second region:

1. **Mint a new signer.** The new fork gets its own signing identity. Do not reuse or
   copy the first region's key.
2. **Establish a new coordination epoch** owned by that signer, and a new signed
   policy root. The new fork is a new authority from its first event.
3. **Point it at whatever relays and remotes you choose to share.** Sharing transport
   is fine; it grants observation, not authority.

What is **local to each fork** (never shared as authority): the coordination epoch,
the signer, the policy hierarchy, and the index. What **may be shared** (transport
only): the Nostr relay set and any git remotes used to move public artifacts. Sharing
a relay or a remote moves *events and bytes*; it never moves *authority*.

## What this does not change

Backup/restore (`docs/designs/backup-restore-archive-v1.md`) and the multi-relay
discipline in `docs/designs/indexer-resilience.md` already let any single deployment
be reconstructed from relays and archives. A second region is reconstructed the same
way — from its own relays and its own archives, under its own authority. Nothing here
introduces a new recovery path; it removes a speculative one.
