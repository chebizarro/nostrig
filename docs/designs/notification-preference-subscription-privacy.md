# Notification-preference subscription privacy (nostrig-cejx)

Status: design only. No code, no bead state, no commit.

Origin: [sealed-content-adjacent-features.md](sealed-content-adjacent-features.md) §4.2,
which found that 6m5v's stated subject (a task-side `subscribers` set) does not
exist, and that the real subscription leak sits on the per-principal
kind-30910 notification-preferences record instead.

## The sentence this exists to make true

> Nobody but you and the machine that routes your notifications can learn which
> tasks you are watching.

Today that sentence is false at the wire, and — this is the part the origin memo
did not have — it is *already true at every other layer*. The leak is not an
accepted design position that the rest of the system is built around. It is a
single unencrypted field contradicting three separate places where this codebase
already decided subscriptions are private.

## Part 1 — The leak surface, verified

### 1.1 The record

`NotificationPreferencesV1` (`internal/protocol/notification_preferences.go:196`)
is the closed typed payload of a **kind-30910 addressable replaceable event**.
Every field is plaintext JSON in `Event.Content`: the entity is marshalled whole
and assigned to `Content` with no encryption branch anywhere on the path
(`internal/nostr/manifest_v3.go:114-140`, the shared
`BuildManifestCollaborationEntityEventAs`; the preferences builder at `:393`
delegates to it unchanged).

Fields that leak, with citations:

| Field | Line | What a reader learns |
| --- | --- | --- |
| `TaskSubscriptions []string` | `:213` | Up to 512 task IDs this pubkey watches (`MaxNotificationTaskSubscriptions = 512`, `:30`) |
| `ProjectFollows []string` | `:214` | Up to 256 project coordinates this pubkey follows (`MaxNotificationProjectFollows = 256`, `:31`) |
| `Mutes []NotificationMuteV1` | `:212` | Up to 128 subjects this pubkey has *silenced* — mute subjects are task and project IDs too (`:187-190`) |
| `Routes []NotificationRouteV1` | `:211` | Which channels this person is reachable on |
| `Enabled bool` | `:210` | Whether this person is receiving anything at all |
| `Owner string` | `:200` | The subject, restated (also the coordinate author) |

The mute list deserves naming alongside the subscription list and the origin
memo did not: a mute is an equally strong interest signal with a *negative*
valence, and "P muted task T on date D" is arguably more sensitive than "P
watches T".

The addressing makes the fetch trivial. The coordinate is
`30910:<pubkey>:notification-prefs:<repo>:current` — the `d` value is fixed at
`current` (`NotificationPreferencesEntityID`, `:221`) and anchored at the
repository, not at the owner. So an adversary who knows a pubkey and a
repository constructs the coordinate without searching, and one `REQ` returns
the whole interest profile. It is a replaceable event, so the relay serves the
newest revision by default — but retained predecessors (the projection keeps
revisions; see `LoadNotificationPreferencesRevision`,
`internal/taskfabric/notification_query.go:131`) mean a relay that retains
history yields the *diff series* too: when each subscription was added.

### 1.2 The canonicalizer offers no seam

`CanonicalNotificationPreferencesV1` (`:292`) validates and sorts. Sorting is
required for digest stability (`NotificationPreferencesDigest`, `:429`, is
sha256 over the canonical JSON) and it also means the wire form is the *sorted*
task-ID list — marginally worse than arrival order, since it removes the only
incidental noise. The only per-field validation on subscriptions is
`sortedUniqueTaskIdentifiers` plus the 512 cap (`:335-342`). There is no
visibility check, no team check, no encryption hook.

## Part 2 — Writers

**There is exactly one production writer.**

- CLI: `manifest notify-prefs set <file|->`
  (`cmd/manifest/notification_preferences_cli.go:79-101`). It requires a signer,
  derives the owner from that signer, and refuses a document whose `Owner` is
  not the signer (`:207`). The document is supplied *whole as a file*, not
  assembled from flags — deliberately, because a revision is complete state
  (`:71-77`).
- The command routes to `notify-prefs/set`
  (`internal/taskfabric/methods.go:1364`) →
  `PrepareNotificationPreferences`
  (`internal/taskfabric/notification_state_mutation.go:159`).
- GraphQL exposes **read only**: `resolvers_read.go:918-938` maps
  `notificationPreferences` → `notify-prefs/get`. There is no set resolver.
- App-install scopes admit `notify-prefs/get` under `notification:read` and no
  write counterpart (`internal/protocol/app_registration.go:150`,
  `web/src/domain/protocol/app-install.ts:72`).
- The web client has a notification *evaluator*
  (`web/src/domain/notification/evaluate.ts`) and types, but no writer: grep for
  `taskSubscriptions` in `web/src` outside tests returns nothing.

**There is no automatic subscribe.** No follow-on-comment, no follow-on-assign,
no template default seeds `TaskSubscriptions`. `DefaultNotificationPreferencesV1`
(`:229`) is explicitly "enabled, one immediate inbox route, no mutes, **no
subscriptions**, no follows". Every task ID in a published preferences record
got there because a human wrote it into a document and signed it.

That is load-bearing for the recommendation: one writer, holding the complete
state, already required to be the owner's own signer, is the cheapest possible
place to add an encryption step. There is no fan-out of call sites to migrate.

## Part 3 — Readers

1. **The rule evaluator.** `internal/notification/rules.go:93` —
   `if !containsString(preferences.TaskSubscriptions, comment.TaskID) { continue }`.
   The `ProjectFollows` twin is at `:111`. This is the only *semantic* consumer:
   it decides whether comment X on task T reaches pubkey P.
2. **The worker that feeds the evaluator.**
   `internal/notificationworker/facts.go:502-509` builds one `RecipientFacts`
   per candidate principal and attaches a clone of that principal's projected
   preferences payload. This is the crux: **the worker reads *other people's*
   preferences**, not just the caller's. Any scheme that makes preferences
   readable only by their owner breaks this path.
3. **The resolver that supplies the default.**
   `internal/indexer/notification_resolve.go:38-68` chooses between the
   projected document and the virtual default, and computes the digest that gets
   pinned into the derived rule revision as evidence.
4. **The owner-facing query.** `notify-prefs/get`
   (`internal/taskfabric/notification_query.go:113-186`).
5. **The projection stores.** `internal/indexstore/notification.go:107,131` and
   `internal/indexstore/sqlcore/notification.go:120,151`. Note both store only
   `len(TaskSubscriptions)` in the projection *digest* input, while
   `notification.go:131` copies the full slice into the record.
6. **Deep verification.** `internal/indexer/verify_deep.go:181` includes
   `notification-preferences` in the entity families it re-derives.

No dashboard, no analytics, no search consumer. The list is short, and only
readers (1)/(2) need the plaintext.

### 3.1 The contradiction that decides this design

`notificationOwnerParam` (`internal/taskfabric/notification_query.go:257-270`)
refuses any read where the named owner is not the caller:

> `notification state is readable only by its own owner` (`:267`)

and the exact-revision path repeats the refusal with its own comment — "naming
an exact revision must not become a way to read somebody else's preferences"
(`:141-145`).

So the API layer already treats a subscription list as private data, enforced in
two places, with prose explaining why. Meanwhile the same bytes are served to
anyone by any relay holding the event. **The access control is real and the
wire format defeats it.** This is not a leak the system consciously accepted; it
is an access-control decision that was never carried down to the transport.

The second contradiction is louder. Notification *deliveries* — the output of
these subscriptions — are NIP-59 gift-wrapped, and
`internal/nostr/manifest_v3.go:414-420` says why:

> Publishing it unwrapped would put a recipient, a repository, and a rule on a
> relay in plaintext, which is the one thing this domain exists to avoid.

The delivery says "P was notified about T". The preferences record says "P
watches T" — the same fact, ahead of time, in bulk, for all 512 tasks at once.
One is wrapped because plaintext there is "the one thing this domain exists to
avoid"; the other is not wrapped at all.

## Part 4 — The options, concretely

### (a) Seal the payload — and the two sub-shapes both fail

**(a1) Self-encryption** (NIP-44 to the owner's own key, the epoch-custody
at-rest shape from `epoch-key-custody.md`: conversation key
ECDH(own secret, own public)). Correct privacy, and it breaks reader (2)
outright. `facts.go:502` needs P's subscription list while running as somebody
else — usually as a worker triggered by a *third party's* comment. Self-sealed
preferences can only be evaluated by the owner's own client, which means
notifications only fire when the recipient is online and running a
relay-direct evaluator. That is not a degraded mode; it is a different product.

**(a2) Team-epoch-key sealing** (the `SealedContentV1` shape,
`content-encryption-boundary.md:41-56`). Mechanically the closest precedent, and
it defeats the purpose: every team member holds the epoch key, so every team
member reads every other member's watch list and mute list. The threat model for
"who is watching the security tasks" is largely *internal*. Also structurally
blocked — `content-encryption-boundary.md:122` requires `scope == team` for a
sealed record because "there is no epoch key for a personal, agent or repository
memory", and preferences are exactly a personal record anchored at a repository.

**(a3) The middle option the brief asks about — and it exists.** NIP-44's
conversation key is symmetric: `ECDH(owner_secret, coordinator_pub) ==
ECDH(coordinator_secret, owner_pub)`. So a *single* ciphertext sealed by the
owner to the coordinator's pubkey is readable by **exactly two parties**: the
owner (who can re-derive it from their own secret and the coordinator's public
key) and the coordinator. No third member, no relay, no observer.

This is not speculative in this tree. The pieces are present:
- The worker already holds a stable signing identity — `DeliverySigner`
  (`internal/notificationworker/submit.go:27-28`, key retrieved at `:87`) — and
  already performs NIP-44/NIP-59 sealing on the delivery path.
- The repository policy already pins a coordinator pubkey
  (`internal/developmentautomation/config.go:25,134`;
  `runtime.go:263` refuses to run when "configured coordinator does not match
  signed policy"), so "which key do I seal to" has a signed, verifiable answer
  rather than a configured guess.
- `epoch-key-custody.md` is the precedent for the *shape* — key material sealed
  to a named signer, unwrapped only by that signer, never rendered.

The gift-wrap variant the brief names (NIP-59 wrap addressed to the coordinator)
is strictly worse here than plain NIP-44 sealing of the content field: a gift
wrap is a separate kind-1059 event, which would take the preferences document
*out* of the addressable-replaceable coordinate space and destroy the
replaceable-succession model (`ValidateNotificationPreferencesSuccession`,
`:370`), CAS (`notificationSuccessionCAS`,
`notification_state_mutation.go:200`), and the owner's ability to find their own
current document by coordinate. Seal the field, keep the envelope.

### (b) Invert onto tasks

Recreates precisely the problem bs6q identified and 6m5v ran aground on: a
subscriber set is set-valued content on a shared task, and set-valued task
content cannot be encrypted under this codebase's own rules —
`TestEveryORSetFieldRefusesSealing` and the sealable-field vocabulary pinned by
`TestSealableVocabularyIsExactlyTheDesignedSet` (see
`task-content-encryption.md:188`, "labels are plaintext and unfixable"). The
finding still applies unchanged: an OR-set needs deterministic element identity
for convergence, and deterministic identity over ciphertext either leaks the
plaintext (deterministic AEAD) or breaks merge. **(b) is foreclosed by existing
frozen tests, not merely unattractive.**

It is also a *weaker* privacy result even if it worked: it converts "given a
pubkey, learn everything" into "given a task, learn who watches it" — better,
but the union over all tasks reconstructs most of the original profile for
anyone who can enumerate tasks, which in a public repository is everyone.

### (c) Accept the leak — what an attacker actually gains

Naming it concretely, as the brief asks:

1. **Zero-cost targeted profiling.** No enumeration, no search, no correlation
   work. One coordinate, one `REQ`, complete answer. Compare the labels leak
   (bs6q), which requires the adversary to already hold the tasks.
2. **Content correlation without task access.** Task IDs are stable and appear
   in public operation events; a watcher list of 40 IDs intersected with any
   public signal about those tasks (a public repo, a leaked ID, a customer
   reference) classifies the *person*: "P watches the incident tasks", "P
   watches every task in the acquisition project".
3. **Timing correlation from retained revisions.** Each revision is a separately
   retained signed event with its own `created_at` and `previous_event_id`
   (`:205`). A relay retaining history yields *the order and time of every
   subscription change* — "P subscribed to task T eleven hours before the
   disclosure", "six people added the same task ID within an hour" (an incident
   forming, visible from outside).
4. **The mute list as an inverse signal.** "P muted the tasks for the project P
   is nominally leading."
5. **Survival of every other mitigation.** Seal the task title, body, all five
   prose fields — the task's *ID* still sits in every watcher's public record.
   Sealing tasks does not narrow this at all.
6. **Post-departure persistence.** Relay events are not retractable in any
   meaningful sense; a removed member's historical interest profile stays
   published.

The origin memo's judgment — stronger than the labels case — holds and is if
anything understated, because of (3): the labels leak is static, this one is a
*timeline*.

## Part 5 — What Manifest currently promises

The system has already made a written commitment, and it is not "accept".

`notifications-inbox-rollout.md:187`, under a heading literally titled
"Privacy, rollback, and limits":

> **Private teams:** preference documents are public to everyone who can read
> the entity. Task and project subscriptions for a private team therefore
> **cannot be admitted until encrypted entity state exists**. This limits
> private-team preferences rather than leaking them.

Three consequences:

1. The leak is **documented and acknowledged**, so this is not a discovery of an
   unknown exposure. Option (c) is not a new position; it is the current one.
2. The commitment **names encryption as the exit condition**, and encrypted
   entity state now exists (`SealedContentV1`, epoch custody, the delivery
   gift-wrap path). The stated precondition for fixing this has been met since
   4tlr/d7ar landed. Continuing to accept is no longer the same decision that
   was made when this sentence was written.
3. The claim "this limits private-team preferences rather than leaking them" is
   **not enforced anywhere in the code** — see §7.1.

`content-encryption-boundary.md:175-212` enumerates residual leaks
("Owner, scope, scope_ref, expiry and sensitivity are plaintext",
"`source_task_ids` / `source_event_ids` stay plaintext ... left in the clear
knowingly"). Notification preferences appear **nowhere** in that list. So the
canonical "what sealing does not hide" document does not name this leak, while
the notifications rollout doc names it as temporary. Nothing forecloses (a3).

## Part 6 — Recommendation: (d), a narrowed (a3), staged

**Seal only the interest fields, to the coordinator, keeping the envelope
addressable.** Concretely:

1. Introduce an optional `sealed_interests` sub-object on
   `NotificationPreferencesV1`, following the `SealedContentV1` precedent
   (`content-encryption-boundary.md:41`): a typed object carrying
   `{ recipient (coordinator pubkey), policy_event_id, ciphertext }`, where the
   plaintext is `{ task_subscriptions, project_follows, mutes }`.
2. When `sealed_interests` is present, `task_subscriptions`, `project_follows`
   and `mutes` must be **absent** from the outer payload — the same
   present-or-absent exclusivity `content-encryption-boundary.md:119` uses for
   sealed memory title/body/tags. Enforced in
   `CanonicalNotificationPreferencesV1`, so a client cannot write both.
3. Carry the binding **inside** the plaintext (`:77-88`): the sealed object
   repeats `owner` and `repository`, so a ciphertext cannot be lifted from one
   person's record into another's. This is the splicing defence that document
   already argues for, and it applies verbatim here.
4. `Routes` and `Enabled` stay plaintext. They are reachability and a master
   switch, not an interest profile, and the evaluator's cheapest short-circuit
   ("this person is disabled") should not require a decryption.
5. The coordinator decrypts in exactly one place — where the projection is built
   or where `facts.go:502` attaches `RecipientFacts.Preferences` — so
   `rules.go:93` is untouched. The pure evaluator keeps taking a plaintext
   payload and stays a pure function, which is what `web/src/domain/notification`
   parity depends on.

Why (d) over each alternative:

- **over (c):** what the attacker gains is a timeline-grade interest profile at
  zero cost (§4c), the system's own API layer already refuses to serve this data
  cross-principal (§3.1), and the one written commitment on the subject names
  encryption as the exit condition and calls the current state a limit, not a
  design (§5).
- **over (a1):** preserves reader (2). The worker still routes.
- **over (a2):** a teammate is the likeliest adversary; team-epoch sealing
  admits exactly them.
- **over (b):** foreclosed by frozen OR-set tests, and weaker even if it worked.

Costs, stated rather than discovered later:

- **Coordinator rotation is a rewrite.** A new coordinator key means every owner
  must re-seal. Mitigate by binding to the *policy-pinned* coordinator and
  treating rotation as a preference-revision campaign — acceptable because it is
  rare, and because the same problem is already solved for epoch rotation.
- **Trust moves to the coordinator.** The honest framing is "no member sees
  another member's subscriptions, and the router sees what it must to route",
  not "nobody sees". Say that in the user-facing text; do not claim more.
- **A relay-direct client loses cross-recipient derivation.** It can still
  derive its *own* inbox — it holds its own secret and the coordinator's public
  key, so it re-derives its own conversation key. It can no longer derive
  anyone else's, which it had no business doing.
- **The digest.** `NotificationPreferencesDigest` (`:429`) is sha256 over the
  canonical payload and is pinned into rule revisions as evidence. Over a sealed
  payload it must be taken over the *sealed* canonical form (ciphertext
  included), or the evidence chain silently reintroduces a plaintext-derived
  digest — the exact mistake `content-encryption-boundary.md:126` warns about.
  Note a residual: a digest over a *plaintext* single-element subscription set
  would be guessable; over the ciphertext it is not, which is a second reason to
  digest the sealed form.
- **Sealing hides nothing about size.** Ciphertext length bounds the list size,
  as `content-encryption-boundary.md:203` already concedes for memories. Pad to
  a small ladder or accept and document it.

**Staging.** Land the schema and the exclusivity rule first (protocol +
canonicalizer + succession), then the CLI seal step in the single writer, then
the coordinator-side decrypt in the facts builder, with plaintext preferences
remaining valid and readable throughout. Nothing in the wire format needs a flag
day: an unsealed record stays legal, and the fields are optional in both
directions.

> **Corrigendum — coordinator cutover grace period (nostrig-mh8h).** The single
> writer now reads `NOTIFY_PREFS_REQUIRE_COORDINATOR`, a boolean environment
> variable whose current default is `false`. During the grace period, a
> `manifest notify-prefs set` invocation without `--coordinator` still writes the
> unsealed document but warns on stderr that task subscriptions are published in
> plaintext. Setting the variable to `true` makes the same invocation fail with
> the typed usage refusal `notification_prefs_plaintext_refused`; supplying
> `--coordinator` continues to seal the interest fields before publication. The
> planned cutover is to flip the default to `true` after deployed writers have
> been updated to pass the policy-pinned coordinator, making plaintext writes an
> explicit legacy opt-out rather than the default path.

## Part 7 — Surprises

Where the code contradicts the brief.

**7.1 The documented private-team limit is not enforced.**
`notifications-inbox-rollout.md:187` states that task and project subscriptions
"cannot be admitted" for a private team. Nothing enforces this.
`CanonicalNotificationPreferencesV1` (`:292-360`) checks schema, action,
repository, policy pins, owner hex, route non-emptiness, mute canonicality, and
the two size caps. `ProjectFollows` gets one real check — that the follow is
anchored in the same repository (`:355-358`). `TaskSubscriptions` gets *no*
check beyond identifier shape and the 512 cap. `PrepareNotificationPreferences`
(`notification_state_mutation.go:159-215`) checks CAS, succession and owner
identity, and never consults team visibility. A private-team task ID may be
written into a public preferences record today, by the ordinary CLI, with no
refusal. **The document describes a guard that does not exist.** This is a
defect independent of the encryption question and worth filing on its own —
either enforce it or delete the claim.

**7.2 The access control already exists; only the transport leaks.** The brief
frames this as an open question about whether subscriptions should be private.
The codebase has already answered: `notification_query.go:267` refuses
cross-principal reads with the message "notification state is readable only by
its own owner", and repeats the refusal on the exact-revision path with a
comment explaining the attack it is blocking. Sealing the wire form is not a new
policy; it is making the transport agree with the API.

**7.3 The delivery path is already gift-wrapped, for this exact reason.**
`internal/nostr/manifest_v3.go:414-420` calls plaintext deliveries "the one
thing this domain exists to avoid". The same domain publishes the subscription
list that generates those deliveries in the clear. The precedent for (d) is
inside the same package as the leak.

**7.4 Mutes leak too, and nobody has said so.** The origin memo names
`TaskSubscriptions` and adds `ProjectFollows` as an aside. `Mutes` (`:212`,
vocabulary at `:160-190`) carries up to 128 task/project subjects with negative
valence and is at least as sensitive. Any fix that seals subscriptions and
leaves mutes plaintext fixes about two-thirds of the problem.

**7.5 Retained revisions turn a snapshot leak into a timeline leak.** The origin
memo describes "one fetch reveals everything". Because preferences are a
succession chain with `previous_event_id` (`:205`) and the projection retains
revisions (`LoadNotificationPreferencesRevision`,
`notification_query.go:131`), a history-retaining relay yields *when each
subscription appeared*. That is materially worse than the static profile the
brief assumes, and it is the strongest single argument against (c).

**7.6 Kind 30910 is not "the preferences kind".** The brief reads as though
30910 identifies this record. It is the shared `KindCollaborationEntity` for
every addressable Manifest entity — repository policy, workflows, intake config,
inbox state, view intents, notification preferences. Grepping `30910` finds
dozens of unrelated call sites. The record is identified by its `d` value
(`notification-prefs:<repo>:current`) and `topic` tag, not its kind. Anything
written about "the 30910 leak" must be scoped to the entity type or it will read
as a claim about the whole entity system.

**7.7 There is no automatic subscribe, so the leak is fully voluntary today —
and that is a reason to fix it now.** Every task ID in a preferences record was
typed by a human into a document. There is no seed, no follow-on-comment, no
template default (`DefaultNotificationPreferencesV1`, `:229`, is explicitly
empty). Which means subscription lists are currently *small*, migration is
*cheap*, and the moment a "watch this task" button ships in the web UI the lists
become large, automatic, and behaviourally revealing. The window for a low-cost
fix is open specifically because the feature is not yet convenient.

## Follow-ups worth filing separately

1. **Private-team subscription guard is documented but absent** (§7.1) — bug.
2. **`Mutes` leaks on the same record** (§7.4) — fold into the same fix or file
   as a sibling.
3. **`content-encryption-boundary.md` residual-leak list omits notification
   preferences** (§5) — doc defect; the canonical "what sealing does not hide"
   inventory is incomplete.
