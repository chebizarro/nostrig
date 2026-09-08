# API ecosystem rollout (`nostrig-8h5`)

Phase 3 workstream: public API documentation, SDKs, and OAuth-style delegated
apps. This document records what has landed, and — more importantly — the
decisions each item is bound by, so a later revision has to argue with the
reasoning rather than merely edit the code.

**Standing constraint (Nostr-first directive, §11–§12 of the
[replacement plan](nostrig-linear-beads-replacement-plan.md)).** Everything here
serves THIRD-PARTY INTEGRATIONS ONLY. Manifest state changes exclusively through
caller-signed Nostr operations from granted principals via the coordinator; the
collaboration API is never a substitute for that path, and the web client never
depends on it. Nothing in this workstream introduces a new Nostr kind: the app
family is a schema under the existing kind-30910 collaboration entity, exactly
as `customer`, `sla-policy`, `routing-rules`, `dashboard`, and
`identity-authority` are.

**Phase 3 acceptance criterion owned here:** *API applications cannot exceed
their referenced grant scopes.*

---

## 1. App registrations as signed state (`nostrig-29zn`) — landed

### 1.1 The entity

`manifest.app-registration.v1`, carried by kind 30910, one replaceable lineage
per app under the `app:<repository>:<app-id>` `d` value. It follows the
customer-directory shape (repository-scoped, per-entity lineage, root/update/
terminal actions) rather than the saved-view/dashboard scope-forked shape,
because there is no such thing as a personal or team app: a registration is
repository-wide state about who may integrate.

| Field | Meaning |
|---|---|
| `id` / `app_coordinate` | Canonical lowercase identifier and the coordinate its lineage lives at |
| `action` | `register` (root) → `update`\* → `revoke` (terminal tombstone) |
| `name` | Display label a consent screen shows |
| `homepage_url` | Canonical absolute HTTPS URL, origin-allowlisted |
| `redirect_uri_patterns` | 1–16 canonical HTTPS patterns, origin-allowlisted |
| `contact_pubkey` | The public key the app's operator answers on |
| `scope_profiles` | 1–6 members of the closed v1 vocabulary below |
| `origins_event_id` | The exact allowlist revision the URLs were admitted under |
| `revoked_at` | Set exactly on a `revoke` revision |

**There is no client secret, and no field one could live in.** Signed state is
public to everyone who can read the entity, so a secret in it would be a secret
published to every relay carrying the repository. This is the identity-authority
precedent applied verbatim: secrets stay local to the operator holding them, and
what is signed is the public identity they authenticate against. The family
decodes strictly, so a document carrying `client_secret` is *refused* rather
than published with a key the protocol ignores
(`TestAppRegistrationRefusesAnyClientSecretField`).

**Owner-signed.** `DecideAppRegistration` admits the repository owner and nobody
else — deliberately narrower than the customer directory's owner-or-
administrative-grant rule. A registration decides which third parties may ever
*ask* a member of this repository for authority; an administrative grant that
could register an app would be an administrative grant that could introduce an
integration the owner never saw.

**Revocation is terminal.** A tombstone may change nothing but `revoked_at`, and
a revoked id never accepts another revision — so a revoked app id can never be
re-registered into a new app that inherits the old one's installations. The
whole revision history stays readable; the identity is spent, not erased.

### 1.2 Origin allowlist: the choice, and why

The homepage and every redirect pattern must belong to an HTTPS origin the
repository owner has vouched for in signed state.

**Decision: reuse the existing `manifest.conversation-origins.v1` entity as the
repository's single signed HTTPS-origin allowlist**, rather than adding a second
`manifest.app-origins.v1` entity that would answer the same question.

Why reuse:

- It already *is* "the set of external HTTPS origins this repository's owner
  vouches for". It is owner-signed, projected, has a registry method
  (`conversation/origins-set`), a CLI, and a migration.
- Two allowlists would give a repository two answers to one question, and an
  operator who allowlisted an origin in one place would be surprised by a
  refusal from the other. Divergence between them would be silent.

The cost is acknowledged: allowlisting `https://support.slack.com` for
conversation links also permits an app homepage there. That is tolerable because
an app registration is owner-signed anyway — the allowlist is not an
authorization boundary against the owner, it is a bounded-vocabulary discipline
so a registration cannot smuggle an arbitrary URL into signed state that consent
screens later render. **If the two uses ever need to diverge, the answer is a
new schema name (`manifest.app-origins.v1`) and a new `origins_event_id` pin —
not a new field on either existing schema.**

**The pin, not the current list.** A registration names the exact allowlist
revision it was authored against, exactly as a conversation link does. Without
the pin, a registration admitted today would be re-derived tomorrow against a
different allowlist and replay would disagree with live ingestion about the same
signed bytes. Two enforcement points, deliberately different:

- **Coordinator (submission).** The pin must be the *current* projected
  revision; a superseded pin is stale evidence and is refused
  (`stale_app_origins`).
- **Indexer (ingest and replay).** The pin must be *retained* and not published
  after the registration; the origins are then checked against that exact
  revision. A pin that has not arrived yet is `pending_parents`, never denied —
  evidence that has not arrived is not evidence against. When the allowlist does
  arrive, `refreshRepositoryAppRegistrations` re-folds every lineage, which is
  what keeps live ingestion and rebuild from disagreeing about one corpus.

**Revocation is exempt.** Its predecessor already passed, its tombstone may
change nothing but `revoked_at`, and an app whose origin has since left the
allowlist is precisely the app an owner most needs to be able to retire.

### 1.3 Redirect URI pattern grammar

`https://host[:port]/path`, or the same with a single trailing `/*` matching any
suffix under that path. Deliberately tiny:

- **HTTPS only.** A cleartext redirect target is a credential handed to the
  network.
- **No wildcard host.** A wildcard host is a redirect to whatever an attacker can
  register under the domain.
- **No query, no fragment.** A pattern that constrained them would invite
  matching rules nobody agrees on.
- **No relative segments, no default `:443`, canonical form only.** Two spellings
  of one target would eventually be compared as two targets.

`AppRedirectURIAllowed` matches a concrete return URL ignoring query and
fragment (an installation carries them; a pattern may not describe them).

### 1.4 The closed v1 scope-profile vocabulary

A scope profile is a NAME for an exact set of registry methods. The table is
frozen: **an extension is a new schema name, never a new member of this list and
never a new method inside an existing profile.** Two deployments holding the same
profile name must admit the same methods, or an installation approved against one
meaning would execute under another.

| Profile | Methods | Registry methods admitted |
|---|---:|---|
| `comment:write` | 2 | `task/comment-add`, `task/note-add` |
| `notification:read` | 2 | `inbox/list`, `notify-prefs/get` |
| `project:read` | 6 | `initiative/list`, `project/get`, `project/health-list`, `project/list`, `project/rollup`, `roadmap/list` |
| `project:write` | 8 | `initiative/create`, `initiative/update`, `project/add-task`, `project/archive`, `project/create`, `project/health-add`, `project/remove-task`, `project/update` |
| `task:read` | 5 | `task/get`, `task/graph`, `task/history`, `task/list`, `task/search` |
| `task:write` | 18 | `task/archive`, `task/assign`, `task/claim`, `task/close`, `task/create`, `task/defer`, `task/duplicate`, `task/duplicate-merge`, `task/hook`, `task/pin`, `task/release`, `task/reopen`, `task/supersede`, `task/unarchive`, `task/undefer`, `task/unhook`, `task/unpin`, `task/update` |

Deliberate exclusions:

- **`task:write` excludes `task/delete`, `task/purge`, `task/restore`.** Deletion
  is not "writing a task". Folding it in would mean every app that files bugs
  could also destroy them.
- **`comment:write` excludes `task/comment-edit` and `task/comment-delete`.**
  Adding a comment is speech; rewriting or removing one is moderation.
- **No profile reaches `grant/*`, `identity/*`, `org/*`, `team/*`,
  `workflow/publish`, or `app/*`.** An app that could reach authority
  administration could mint its own authority.
- **Profiles are NOT hierarchical.** `task:write` does not imply `task:read`. An
  app needing both references both, so a consent screen names both.
- **No method appears in two profiles.** Revoking one profile cannot leave the
  same capability admitted by another.

`internal/protocol` cannot import the method registry, so the table is a list of
strings that would compile whatever it said. Three rule tests in
`internal/taskfabric` close that gap
(`app_scope_profile_test.go`): every profile method is a *canonical* registry
method identity (never an alias), the profiles partition the methods they name,
and none reaches authority administration.

### 1.5 The enforcement helper — the Phase 3 criterion

`taskfabric.AdmitScopeProfile(profile, GrantingAuthority)` is the whole
criterion in one pure function:

> A principal may hand out only authority it holds itself.

`GrantingAuthority` is the granting principal's own effective authority as
projected from signed grant state — `EffectiveRoles`, `MethodScopes`, and
whether they are the repository owner (implicit root authority no grant can
name). `AdmitsMethod` applies three fail-closed gates: the method must be a
canonical registry name, one of the principal's service roles must be allowed to
call it, and — when the grant narrows by method at all — it must be named in that
narrowing. An empty `MethodScopes` means "not narrowed by method", which is what
an unscoped grant means everywhere else in the registry.

A partially covered profile is refused **whole**: silently narrowing it would
grant an app a scope nobody named. The refusal carries the exact words, in one
place (`ScopeExceedingMessage`) so the grant path, the CLI, and the tests cannot
spell it three ways:

```
scope profile "task:write" exceeds the granting principal's own authority: the granting principal may not call task/archive, task/assign, …
```

An unknown profile name is refused by name with the whole accepted vocabulary
listed, because a caller told only that their profile was invalid cannot tell a
typo from a version skew.

The case that made this worth a helper rather than a role check:
`TestMethodScopedAuthorityCannotDelegateBeyondItsScopes` — an *admin* whose
grant is narrowed to four task-read methods must not delegate `task:read`, which
names five. A role-only check would admit everything.

**Item 2 (`nostrig-l4mh`) wires this into the grant path.** It is deliberately a
pure function of (authority, profile) with no store access and no clock, so the
same inputs always produce the same verdict and the same words.

### 1.6 Registry, projections, and surfaces

- **Methods:** `app/register`, `app/update`, `app/revoke`. Three, not one with a
  mode: a grant naming one must not admit the others, because introducing an
  integration and retiring one are different acts. Each carries CAS
  (`expected_event_id`) except the root, is `OfflineQueueNever` (its CAS basis
  and its allowlist evidence exist only at submission time), and its command must
  agree with the signed action (`requireAppRegistrationMethodScope`) so the three
  method scopes are not interchangeable at the wire.
- **Reads** are local projection reads, exactly as `customer list` / `customer
  get` are: they publish nothing, so they address no registry method. Visibility
  needs no per-record filter — a registration is repository-wide public metadata
  with no secret in it, and the read role ceiling is the whole rule.
- **Projections:** migration 25, `app_registration_revisions` /
  `app_registration_projections` / `app_registration_scope_profiles`. Losers are
  retained with their reason, so a caller holding a refused revision is told
  *why* rather than told it does not exist. Tombstones join the rebuild
  comparison snapshot: a rebuild that dropped a revocation would resurrect a
  revoked app and still compare equal.
- **CLI:** `manifest app register|update|list|show|revoke`. `revoke` builds the
  tombstone from the projected current revision rather than asking the operator
  to restate it — a revocation may change nothing but `revoked_at`, so restating
  by hand could only introduce a difference the protocol would then refuse.
  `register`/`update` default `origins_event_id` to the current projected
  allowlist revision.

### 1.7 Acceptance evidence

| Claim | Test |
|---|---|
| Owner registers an app | `TestAppRegistrationLifecycleWithCAS` |
| Scope profiles enforced by name; invalid profile lists the accepted names | `TestAppScopeProfileVocabularyIsClosedAndNamesItself`, `TestUnknownProfileIsRefusedWithTheAcceptedNamesListed` |
| A wider-than-authority profile is refused with the exceeding methods named | `TestScopeProfileWiderThanTheGrantingAuthorityIsRefusedByName`, `TestMethodScopedAuthorityCannotDelegateBeyondItsScopes` |
| Replay reconstructs; arrival order does not matter | `TestAppRegistrationReplayAndPermutationToIdenticalProjection` |
| Non-owner cannot register or revoke | `TestAppRegistrationAuthorizationIsOwnerOnly`, `TestAppRegistrationRefusesNonOwnerAndForeignRoot` |
| Off-allowlist origins refused, at submission and at ingest | `TestAppRegistrationOriginAllowlistIsEnforcedAtSubmission`, `TestAppRegistrationFoldQualifiesOriginEvidence` |
| Revocation survives an origin leaving the allowlist | `TestAppRevocationSurvivesAnOriginLeavingTheAllowlist` |
| No client secret can enter signed state | `TestAppRegistrationRefusesAnyClientSecretField` |
| The staged publication path accepts the bundle | `TestOperationlessEntityFamiliesEnterTheStagedOutbox/app registration` |
| Registry discipline (goldens, dispatch, param rules) | `TestMutationCatalogMatchesTheCheckedInContract`, `TestMutationContractExport`, `TestEveryRegisteredMethodReachesADispatchCase`, `TestAppCLIParametersMatchTheirMethodDescriptors` |

---

---

## 2. Delegated-app installation flow (`nostrig-l4mh`) — landed

### 2.1 An installation IS a grant

**Decision: an installation is an ordinary signed grant carrying one extra
block, not a parallel credential.** Grants are already how this protocol says
who may do what; a separate "app token" would be a second thing to revoke, a
second thing to expire, and a second thing to audit — and the second one always
drifts.

The block is `GrantAppInstallationV1`, and it exists to make three statements a
plain grant cannot:

| Field | What it makes possible |
|---|---|
| `app_coordinate` | Revoking the app registration renders every installation of it inert, with no grant touched |
| `scope_profiles` | Admission is decided by the frozen profile table, not by a method list that could drift from what a consent screen displayed |
| `app_event_id` | A later app update cannot widen an installation retroactively |
| `challenge_event_id` | The moment of consent stays findable in the audit |
| `installer_pubkey` | Who delegated this, recorded in signed state |

`scope_profiles` is a **set**, not a single profile, and that is forced by an
existing rule rather than chosen: a principal holds at most one live grant per
team, so an app needing to read tasks *and* write comments holds one
installation naming both profiles. Two installations would supersede each other.

### 2.2 Schema: v3, following the v2 precedent exactly

`manifest.security-grant.v3` and `manifest.role-grant-snapshot.v3` add the block.
This is the same shape the task-scope split already established (§"Task-scoped
grants use v2" in [guest-private-team-administration.md](guest-private-team-administration.md)):
a new schema name rather than an optional field on v2, because **a reader that
silently ignored the block would admit an app-scoped grant as an ordinary one** —
the exact widening this workstream exists to prevent. A grant with no
installation stays byte-compatible v1/v2 and keeps its existing scope digest, so
no migration is needed and every projection built before this workstream
compares equal (`TestGrantScopeDigestIsUnchangedWithoutAnInstallation`).

There is deliberately **no `manifest.security-delegate.v3`**. An installation
may not be delegated: an app that could sub-delegate could widen its own blast
radius past what the installer approved. The rule is enforced in
canonicalization (`parent_grant_id` must be empty).

Four more rules make the block a bounded delegation rather than a second way to
hold authority:

- **v3 and the block imply each other.** A v3 grant with no block claims a
  capability it does not carry.
- **Roles are exactly `{integration-bot}`.** An installation carrying `admin`
  would be an app with a human's authority.
- **Method scopes may only narrow the profile set,** never widen it. The profile
  is the authority for admission; a superset would be a second, drifting source
  of truth about what the installer consented to.
- **The installer may not be the target.** Installing an app onto your own key
  gives it your whole identity rather than a bounded delegation.

### 2.3 The registry ceiling: `integration-bot`, derived

`GrantRoleIntegrationBot` was reserved from Phase 2 with the note *"a descriptor
must list it explicitly before it authorizes anything."* Phase 3 gives it its own
service role, `RoleIntegrationBot`, mapped to nothing else — the same reasoning
that gave `notification-worker` its own role.

Its descriptor membership is **derived from the frozen v1 profile table** at
registry init rather than hand-listed on 41 descriptors. That is a deliberate
departure from the registry's usual explicitness: the property that matters is
an *equality* — the methods an installed app may ever reach ARE the union of the
v1 profiles — and an equality maintained by two hand-edited lists is an equality
that eventually is not one. `TestIntegrationBotCeilingIsExactlyTheProfileUnion`
states it in both directions anyway.

**The bypass this opens, and how it is closed:** an ordinary `grant/issue`
naming `integration-bot` would otherwise reach every profile method with no app,
no consent, and no revocation cascade. `resolveSignedAuthority` therefore
**drops `RoleIntegrationBot` unless the resolved grant carries an installation**.
The role is meaningless on its own (`TestReservedSignedRolesConferNothing`).

An installed app is bounded three times over, every narrowing fail-closed:
registry ceiling ∩ installed profile set ∩ the grant's own method scopes.

### 2.4 The consent challenge

`manifest.app-install-challenge.v1`, carried by kind **27235**. The NIP-98
authorization-artifact kind is reused rather than minted fresh because that is
exactly what it is for; cross-protocol confusion is blocked in the direction
that matters, since this verifier requires our schema in content and no HTTP-auth
token carries it.

It is **never manifest state**: not ingested, not projected, not published to a
relay as a fact about the repository. It travels inside the command to the
coordinator and confers nothing by itself.

The binding is `(repository, team, app_coordinate, app_event_id, scope_profiles,
installer_pubkey, target_pubkey, nonce, issued_at, expires_at)`, and the
coordinator refuses an install whose grant disagrees with **any** field — a
single mismatch is a different installation than the one a human approved.
`team` is in the binding even though it is not an app property: without it a
consent for one team could be replayed into another in the same repository.

**Honest statement about replay.** Freshness (ttl ≤ 600s, bounded nonce) is a
*submission-time* property and deliberately nothing else. A replay months later
fails every ttl, so the challenge can never be the replay-time authority — the
**signed grant is**. What the challenge proves is that a human said yes, once,
recently, to exactly this binding; the grant pins its event ID so that moment
stays auditable. Pretending otherwise would be a claim the code cannot keep.

### 2.5 `app/install`: its own method, and no uninstall

`app/install` is a separate registry method rather than a mode of `grant/issue`,
because **installing is a new capability**: a grant scoped to `grant/issue` lets
a principal add a teammate and must not thereby let them introduce an outside
integration.

**Retiring an installation reuses the ordinary `grant/revoke`,** and that
asymmetry is deliberate: revocation only ever narrows, so requiring a separate
`app/uninstall` would mean an administrator who can revoke grants could not
retire an installation — strictly worse for the operator and for safety.

**Rotation is revoke + install. There is no refresh-token surface**, and there
will not be one: a refresh credential would have its own lifetime, its own
revocation path, and its own way of outliving the grant it was minted from.
Re-preparing the same install command is idempotent (the bundle identity derives
from the command and the signed events, never from a clock).

### 2.6 The criterion, wired at both ends

**Install time** — `admitInstallAgainstInstallerAuthority` calls item 1's
`AdmitScopeProfiles` against the installer's own effective authority (roles AND
method scopes) read from projected grant state. The repository owner is the
implicit root authority no grant can name and short-circuits. A partially
covered profile set is refused **whole**: installing "the part they were allowed
to" would create an installation nobody consented to. The refusal carries item
1's exact words, naming the exceeding methods. An installed app may not install
another app.

**Runtime** — every authorization presenting an installation credential reads
`grant → app registration (current) → app registration (pinned) → profile set`
from projections. This is applied on **both** authorization entry points: the
relay command path (`authorize`) and the API path (`AuthorizeMethod`). The
second one is the surface a third-party integration actually calls, and it was
missed on the first pass — a narrowing applied only on the relay path would have
left the API bounded by the registry ceiling alone (the whole profile union
rather than the profiles this installation was consented under) and would have
left app revocation with nothing to cascade through there.
`TestInstalledAppIsNarrowedOnTheAPIAuthorizationPathToo` fails if either path
loses it.

| Read | Question it answers | Failure mode |
|---|---|---|
| current projection | Is the app still live? | revoked ⇒ **denied**, with exact words |
| current projection | Is there evidence at all? | absent/incomplete ⇒ **unresolved**, never allowed |
| pinned revision | What was consented to? | unretained ⇒ unresolved; profile not declared ⇒ denied |
| frozen profile table | Is this method admitted? | outside ⇒ **denied**, naming what IS admitted |

The current projection decides *liveness*; the pinned revision decides *what was
consented to*. A stale pin is therefore fine and expected — the installer
approved the profiles the app declared at that revision, and app metadata
updates must not break every installation. This costs two projection reads per
authorized request, which is the price of a revocation that takes effect without
rewriting a grant.

### 2.7 Browser redirect UX: derived state, no minted credential

The v1 flow is **CLI-driven**: `manifest app install --app … --scope-profile …
--target … --team …` produces two signatures (consent, then grant) and submits
them together. Everything it does is signed Nostr.

The browser redirect/callback handshake (`nostrig-qdnq`) lands in two halves.
**The Go half is complete**: the state-token derivation, the narrowed consent
lifetime, and the refuse-before-mint redirect validation. The browser half — the
app registrations panel, the TypeScript challenge port, NIP-07/NIP-46 signing,
and the Playwright walkthrough — is a separately scoped follow-up, because the
web client never received the registrations panel §1 describes and building one
is not the same change as deciding what a state token is.

#### The state token is derived, never minted

An OAuth-style handshake needs one value the CLI flow never did: something tying
the browser that left to the browser that came back. The obvious design — a
coordinator endpoint that issues and burns single-use state tokens — is refused
here for the same reason §2 refuses refresh tokens. It would be a second
credential with its own lifetime, its own storage, and its own way of outliving
the grant it was minted from, and it would put a backend endpoint on a path
whose entire claim is that it has none.

So the token is **derived** from the consent that already exists:

```
state = SHA-256( framing ‖ challenge_digest ‖ redirect_uri )
```

The consent challenge already carries every property a state token needs, and
the token inherits all of them rather than restating any:

| Property | Inherited from |
|---|---|
| Single use | the challenge's 32-byte nonce |
| Bounded lifetime | `issued_at`/`expires_at` |
| Fixed subject | `installer_pubkey`, which the coordinator refuses a challenge from any other signer for |
| Fixed installation | `app_coordinate`, `app_event_id`, `scope_profiles`, `repository`, `team` |
| Fixed return target | the canonical `redirect_uri` in the preimage |

**A state token confers nothing.** Holding one authorizes no installation; the
authority is the signed grant and only ever the signed grant. It is a
correlation binding, and `TestRedirectStateTokenConfersNoScopeAuthority` pins
that by proving a valid token does not admit one method past the installer's own
ceiling — the refusal is still `ScopeExceedingMessage`'s exact words.

#### Refuse before mint

`MintAppInstallState` admits the return URL against the registration's patterns
**first**, and only then derives. A token that exists is a token that can leak,
be logged, or be handed to the wrong service, so none exists until the check that
would have refused it has run. The ordering is a tested property, not a comment:
a request malformed in both ways reports the redirect, which only redirect-first
ordering produces.

A concrete return URL is validated by the §1.3 grammar minus the wildcard, and
**query strings and fragments are refused**. `AppRedirectURIAllowed` ignores
query and fragment when matching, so two URLs the matcher calls identical would
digest differently; binding a token to a value with that ambiguity would make it
verify at one return URL and not another that admission considers the same
place. Per-installation correlation data belongs in the state token, which is
what it is for.

#### The lifetime narrows to five minutes

`MaxAppInstallRedirectTTLSeconds` is 300, against the protocol ceiling of 600.
This is the "a deployment may only narrow" pattern the NIP-98 freshness ceilings
use. The reason is specific: a CLI consent is signed and submitted by one
process in one step, while a redirect consent is parked in a URL across a
hand-off to a third-party service and back — a strictly larger window with
strictly more places to be logged. An over-limit challenge remains a perfectly
valid challenge on the wire; it is simply not admitted into this flow.

#### Replay converges, and does not refuse

Stated exactly, because the difference matters. A state token presented for a
different installer, target, app revision, scope set, nonce, validity window, or
redirect URI **is refused** — every one of those is inside the preimage.

An **identical** replay **converges**. Nothing burns the nonce, so presenting the
same consent twice is at-least-once delivery of one approval, and it resolves to
the one installation the installer approved rather than a second one — the same
property recurrence and the offline queue claim, in the same words and no
stronger ones. A true replay barrier would require issued-token storage, which
is the minted-credential design above, deliberately not built.
`TestRedirectInstallReplayConvergesOnOneInstallation` proves the convergence and
its bound: outside the consent window the same bytes are refused by the
unchanged freshness rule.

#### Scriptable validation

`manifest app redirect-validate <app-coordinate> --redirect-uri …` resolves the
registration from signed state and runs the same admission check, read-only and
signing nothing. A revoked registration admits no return URL, because its
installations are already inert.

A refusal is reported twice, and `--json` changes only the shape of stdout,
never the exit status: the envelope states `"admitted":false` with a reason, and
the command exits non-zero (`2` for a refused invocation or URL, `4` when no
registration resolves under the coordinate). Both signals are load-bearing —
a shell may branch on `$?` without parsing the body, and an integration may read
the reason without inspecting the exit code — so neither is allowed to say the
operation succeeded while the other refuses it.

### 2.8 Acceptance evidence

| Claim | Test |
|---|---|
| Owner installs an app scoped to `task:read`+`comment:write`; it calls their union and nothing else | `TestInstallationWithTwoProfilesAdmitsTheirUnionAndNothingMore` |
| Scope-exceeding install refused at grant time with the exceeding methods named | `TestInstallRefusesAScopeProfileWiderThanTheInstallerAuthority`, `TestPartiallyCoveredProfileSetIsRefusedWhole` |
| Owner can install any profile they hold | `TestRepositoryOwnerCanInstallEveryProfile` |
| Runtime refusal carries the coordinator's exact message | `TestInstalledAppRefusalCarriesTheExactCoordinatorMessage` |
| The narrowing binds on the API path too, not only the relay path | `TestInstalledAppIsNarrowedOnTheAPIAuthorizationPathToo` |
| App revocation renders existing installations inert | `TestAppRevocationRendersExistingInstallationsInert` |
| Rotation is revoke + install, idempotently | `TestInstallationRotationIsRevokePlusInstall` |
| Consent challenge verified: freshness, signer, every binding field | `TestAppInstallChallengeIsVerifiedBeforeAnInstallIsAccepted` |
| No profile admits destruction, so no installation can destroy | `TestNoProfileAdmitsDestructionSoNoInstallationCanDestroy` |
| Restart-safe: installation survives fold → projection → resolution | `TestInstallationSurvivesTheFoldProjectionAndResolution` |
| `integration-bot` is inert without an installation | `TestReservedSignedRolesConferNothing` |
| Registry ceiling equals the profile union, in both directions | `TestIntegrationBotCeilingIsExactlyTheProfileUnion` |
| No uninstall/refresh surface exists | `TestAppSurfaceHasNoUninstallOrRefreshCommand` |
| Installation-free grants keep their exact scope digest | `TestGrantScopeDigestIsUnchangedWithoutAnInstallation` |

---

## 3. Public GraphQL schema, contract docs, and versioning (`nostrig-6d9m`) — landed

### 3.1 What "v1" now means

The GraphQL surface is a **published contract**. Two artifacts hold it, and they
answer different questions on purpose:

| Artifact | What it is | Regenerated? |
|---|---|---|
| `testdata/schema-contract.v1.json` | the **current bytes** — one `schema_id` committing to the SDL, the mutation catalog, the read catalog, and the method manifest | on every intended change (review gate) |
| `testdata/schema-surface.v1.json` | the **v1 floor** — every type, field, argument, enum member, input field and registry method v1 promises | **never, inside v1** |

The contract fixture says *a change happened*. The floor says *whether it was
allowed*. Keeping them apart is what lets additive growth ship without ceremony
while making a breaking change impossible to land quietly: `-update-contract`
refuses to re-author the floor once it exists, so the only way past it is a new
schema name.

`schema_id` commits to the catalogs as well as the SDL because a client
generated from the SDL alone would still be wrong if the method contract moved
beneath it. The framing is length-prefixed per section, so a change in one
section cannot be cancelled by a change in another.

### 3.2 Breaking vs additive — the definition CI enforces

| | Change | Verdict |
|---|---|---|
| ❌ | remove a type, field, argument, enum member, input field, or registry method | **breaking** |
| ❌ | change a field's, argument's, or input field's type — including losing a `!` | **breaking** |
| ❌ | change a type's kind | **breaking** |
| ❌ | add a **non-null** argument or input field | **breaking** (every existing request omits it) |
| ❌ | make a method parameter required that was not | **breaking** (every existing client already builds the old request) |
| ✅ | add a type, an output field, an enum member, an **optional** argument or input field | additive |
| ✅ | add a whole new registry method | additive |

`CompareSchemaSurface` implements exactly this table, and
`TestCompatibilityComparatorClassifiesBreakingAndAdditiveChanges` asserts each
row in both directions — every breaking shape must be reported, every additive
shape must not be. The comparator is what the freeze test trusts, so it is tested
directly rather than only through the schema.

**Proven, not asserted.** Removing `Query.readCatalog` from the schema produces:

```
this change breaks the frozen v1 API floor:
  - field-removed Query.readCatalog: the v1 floor publishes this field
```

and `-update-contract` refuses to paper over it:

```
testdata/schema-surface.v1.json already exists: the v1 floor is frozen and may
not be re-authored.
```

### 3.3 The surface is introspected, not parsed

`SchemaSurface` derives from **real introspection of the compiled schema**, not
from a hand-rolled SDL parser: the server compiles this document with the same
library that answers `__schema`, so introspection is the only description
guaranteed to agree with what a client actually sees. Type references are
rendered back to GraphQL notation (`String`, `String!`, `[Thing!]!`), which makes
a nullability change a **value** change rather than a flag somebody has to
remember to compare.

The introspection query nests deeper than the per-request depth ceiling this API
enforces on callers, so the exporter compiles its own schema at a relaxed depth.
That ceiling bounds work a stranger can ask for; an export running in the
operator's own process is not that, and relaxing it there cannot relax it
anywhere a request is served.

### 3.4 Machine-readable outputs

`manifest-api export-schema --format sdl|json|catalog-manifest|contract`, plus
`--output <file>` and `--write-all <dir>`. It reads nothing but the binary — no
index, no relay, no signer — because a contract must be a property of a release,
not of an environment.

| Format | For |
|---|---|
| `sdl` | humans and tooling; byte-identical to what the server compiles |
| `json` | standard introspection dump, wrapped in `{"data": …}` for client generators |
| `catalog-manifest` | every method with canonical name, roles, declared/required params, and **scope-profile membership** |
| `contract` | the `schema_id` and its component digests, for pinning |

The **catalog manifest** is the one an app author needs: it restates the closed
v1 scope-profile vocabulary with each profile's method set, and tags every method
with the profiles admitting it. A client can therefore machine-check its
scope-profile plan against the wire contract instead of guessing —
`TestMethodManifestDescribesExactlyTheRegisteredMethods` proves the manifest
describes exactly the registered method set, that its profile membership matches
the frozen table, and that *a method admits `integration-bot` if and only if it
is in a profile*.

Published under the versioned path **`docs/api/v1/`** — versioned in the path so
a v2 contract is a new directory beside this one, never an edit to it. `make
api-schema` refreshes it (local-only, like `compat-update`); `make api-contract`
fails if the checked-in files are stale, because a stale published contract is
worse than none — it looks authoritative and is not.

### 3.5 Rate limiting: operational, deliberately NOT signed state

**Decision: per-installation rate limits are operational configuration.** Three
reasons, and the third settles it:

1. A limit describes **this service's capacity**, not the repository's shared
   truth. Two coordinators on different hardware must be allowed different
   limits; signing one would force the smaller one to lie or to fail requests
   the signed state said were fine.
2. It changes with **capacity planning**, not with authorization. Signed state
   that moves for operational reasons drags a revision pin, a projection, and a
   replay story behind every capacity change.
3. **A limit can only ever refuse.** Signed state exists to make authority
   verifiable against a shared record; nothing here grants anything, so there is
   nothing for a verifier to check. Signing a refusal is ceremony without a
   property.

The honest boundary: if a future revision needs **per-app** limits that a
repository owner sets and every coordinator must honour, that is a different
claim — it grants an app *more* than the default — and it belongs in signed
state under a new schema name, pinned by the installation exactly as the scope
profile is. It is deliberately not built now.

Mechanics: token bucket keyed by **(repository, installation grant event ID)**.
The grant is the identity rather than the app or the service key, because
rotating an installation (revoke + install) mints a new grant and **must** reset
the budget — otherwise a fresh installation inherits an allowance it never
earned, or is punished for its predecessor. Defaults 600/min with a 60 burst,
frozen ceilings 6000/min and 600. Bucket-table eviction drops the longest-idle
bucket and hands it back a full allowance, so memory pressure can only ever be
generous — an eviction policy that could deny would make memory pressure into an
authorization outcome.

Refusal is `RATE_LIMITED` with the exact words **`rate-limited, retry after Ns`**,
rounded up to a whole second so a client that obeys it is not refused again. It
is deliberately distinct from `FORBIDDEN`: the grant admits this request and will
admit it again shortly, so a client should **retry, not re-authorize**.

**Scope, stated precisely.** The limiter bounds **authorized work**: it charges
once per authorized field, for installations only. Three things it therefore
does not bound, each on purpose:

- *Ordinary human callers.* Limiting them here would rate-limit the operator's
  own tooling; their budgets are not this workstream's subject.
- *A request that authorizes nothing* — an introspection query, say. It spends no
  token because it resolves no authorized field. The per-request body, document,
  depth and cost ceilings still apply to it, and `DisableIntrospection` exists
  for a deployment that wants introspection off entirely.
- *Unauthenticated traffic.* This API has no anonymous path at all; abuse budgets
  for unauthenticated floods belong to the operational-hardening workstream.

The delegated-signer check inside a mutation is also uncharged: it is a second
authorization inside an already-charged request, and billing it again would
double-charge one call.

### 3.6 NIP-98 round-trip with an installation credential

The NIP-98 verifier already existed and is unchanged: it binds method, URL,
body digest, freshness, and single-occurrence security tags, and it builds the
compared URL from configuration alone so a proxy header cannot choose what a
signature is checked against. What item 3 adds is the **proof that it composes
with an installation credential**, end to end.

`TestNIP98InstallationCredentialAdmitsInProfileAndRefusesOutOfProfile` signs a
real NIP-98 event, authenticates it through the real `Authenticator`, and
authorizes through the real `taskfabric` seam with item 2's narrowing live.
Exactly two things are stubbed — the projected grant state and the projected app
registration — because a test that stubbed the authorizer would prove only that
the stub was called. In-profile methods admit; out-of-profile methods refuse
with `FORBIDDEN` carrying the **exact** scope-exceeding message.

**Kind 27235 now carries two things in one binary** — the NIP-98 HTTP
authorization event and the app-install consent challenge. Item 2 argued the
confusion was blocked; item 3 asserts it:
`TestHTTPAuthAndInstallChallengeCannotBeMistakenForEachOther` proves a consent
challenge cannot authenticate an HTTP request (it carries no `method` or `u`
tag, so it commits to no request at all) and an HTTP authorization event cannot
decode as a consent challenge (its content is not the challenge schema).

### 3.7 Deferrals, stated

- **Subscriptions and streaming are Nostr's job.** Per the Nostr-first directive,
  live updates come from relays, which every client can already read directly.
  The existing SSE `indexGeneration` stream stays a cursor-recovery aid for
  integrations and is explicitly **not** a second event bus; GraphQL
  subscriptions over this API are not planned for v1.
- **Browser redirect/callback UX for installation** is `nostrig-qdnq`, and its Go
  half has landed (§2.7): derived state tokens, the narrowed five-minute consent
  lifetime, and refuse-before-mint redirect validation. The registered redirect
  URI patterns are now resolved by `manifest app redirect-validate` and by the
  derivation path; nothing anywhere **contacts** them, which was always the
  actual constraint. The browser half is separately scoped.
- **TypeScript SDK** is item 4 territory. The catalog manifest published here is
  the input it will generate from.
- **Anonymous/unauthenticated abuse budgets** belong to operational hardening,
  not here.

### 3.8 Acceptance evidence

| Claim | Test |
|---|---|
| v1 contract bytes are stable | `TestSchemaContractBytesAreFrozen` |
| A breaking edit fails the freeze test | `TestCurrentSchemaIsCompatibleWithTheFrozenV1Floor` (scratch-and-revert proven; see §3.2) |
| Breaking vs additive is classified per the documented table | `TestCompatibilityComparatorClassifiesBreakingAndAdditiveChanges` |
| Catalog manifest matches the registered method set and the profile table | `TestMethodManifestDescribesExactlyTheRegisteredMethods`, `TestMethodManifestMatchesTheCheckedInContract` |
| Every export format renders; unknown format refused by name | `TestExportSchemaRendersEveryDocumentedFormat` |
| Published `docs/api/v1` files are current | `TestPublishedSchemaArtifactsAreCurrent` |
| Rate limiter enforces per-installation buckets, refills, isolates | `TestRateLimiterRefillsAndIsolatesInstallations` |
| Rotation resets the budget | `TestRotatingAnInstallationResetsItsBudget` |
| Limits bounded by ceilings; absent limiter fails open | `TestRateLimiterBoundsConfigurationAndFailsOpenWhenAbsent` |
| NIP-98 + installation admits in-profile, refuses out-of-profile with the exact message | `TestNIP98InstallationCredentialAdmitsInProfileAndRefusesOutOfProfile` |
| App revocation renders the API credential inert | `TestNIP98InstallationCredentialGoesInertWhenTheAppIsRevoked` |
| Rate limit refuses with a retry interval, not a denial | `TestInstallationRateLimitRefusesWithARetryInterval` |
| Kind 27235 cannot be confused across the two uses | `TestHTTPAuthAndInstallChallengeCannotBeMistakenForEachOther` |

---

## 4. Public SDK reference implementation (`nostrig-itjl`) — landed

### 4.1 Path and publication posture

**`sdk/go/manifest`**, importing as `github.com/chebizarro/nostrig/sdk/go/manifest`.

Versioned by language in the path so a future TypeScript SDK is a sibling
directory, never a rename. More importantly, the path is one a release can turn
into **its own Go module** by adding a `go.mod` beside it — without moving a
file. That is only true if the package imports nothing from this module, so:

> The SDK imports **nothing** outside its own subtree.
> `TestSDKDependsOnNothingInternal` enforces it by parsing every import.

Without that test the coupling would arrive by accident: importing `taskfabric`
for one constant is a two-line change that silently makes the SDK unpublishable
forever.

### 4.2 Generated, not written

`contract_gen.go` (1.5k lines) is rendered from the published artifacts:

```
docs/api/v1/{method-manifest,schema-contract}.json
  → sdk/go/manifest/contract/*.json      (embedded copy; go:embed cannot reach up)
  → sdk/go/manifest/contract_gen.go      (go generate)
```

It carries the closed scope-profile vocabulary with its method sets, a constant
per registry method, and per-method metadata including **which GraphQL fields
reach it**. Three tests hold the chain:

| Test | Proves |
|---|---|
| `TestGeneratedContractMatchesThePublishedManifest` | the generated Go is what the embedded contract renders |
| `TestEmbeddedContractMatchesThePublishedArtifacts` | the embedded copy is what the service publishes |
| `TestSDKWasGeneratedAgainstThisBuildsContract` *(service side)* | the SDK's `schema_id` is this build's |

**Proven by scratch-and-revert.** Dropping one field mapping from the service:

```
the SDK was generated against schema 9ee4bb9b…; this build publishes d5ceeead…
Refresh with `make api-schema` then `make sdk-contract`.
```

and staling the SDK's own copy:

```
contract_gen.go is stale.  Regenerate with: go generate ./sdk/go/manifest/...
contract/method-manifest.json differs from the published docs/api/v1/method-manifest.json.
```

### 4.3 A contract addition this item forced

Building the SDK surfaced a gap in the item-3 contract: **a client could not tell
which of its admitted methods this API actually serves.** The registry admits
more methods than the GraphQL surface exposes fields for.

So `MethodEntryV1` gained `graphql_fields` — additive, which the item-3 floor
permitted untouched while the bytes fixture correctly demanded acknowledgement.
Exactly the workflow item 3 was designed for, exercised for real.

The map is **declared** in `QueryFieldMethods()` and proven **behaviourally**:
`TestEveryPublishedQueryFieldAuthorizesAgainstItsDeclaredMethod` executes every
field against a recording authorizer and asserts the method it actually asked
about. That is stronger than parsing resolver source — it proves what the running
server does, and fails if a resolver is ever repointed.

**The gap it made visible — found here, and now CLOSED (`nostrig-rvzz`):**

| Profile | Methods that had no way to be reached on this API | Field added |
|---|---|---|
| `notification:read` | `inbox/list`, `notify-prefs/get` — **the entire profile** | `inbox`, `notificationPreferences` |
| `project:read` | `initiative/list`, `project/health-list`, `project/rollup`, `roadmap/list` | `initiatives`, `projectHealth`, `projectRollup`, `roadmap` |

An app installed with `notification:read` authorized perfectly and found nothing
to call. That was not introduced by the map; it was *revealed* by it, and the SDK
reported it as its own error type rather than sending a request that could not
work. The itjl SDK build is what surfaced it.

The assertion is now its own inverse on both sides. `TestEveryReadMethodAProfileAdmitsHasAGraphQLField`
(service) and `TestEveryProfileMethodIsServedByThisAPI` (SDK) forbid the gap
rather than pinning it, so a profile that outruns the surface fails the build.

Two notes on how the new fields carry authority, because reachability must not
cost containment:

- **`inbox` and `notificationPreferences` require repository-wide authority.** A
  notification stream is one person's whole stream across the repository, not a
  team's or a project's, and no filter could narrow it faithfully — so a grant
  naming only a team or a project is refused rather than answered with a page
  nothing narrowed. The owner is resolved from the root principal the request
  authorized as; an `owner` argument naming anybody else is refused by the landed
  dispatcher, unchanged.
- **`roadmap` now honours project-scope narrowing.** It did not before: the
  roadmap dispatcher was the one project listing that ignored
  `ProjectionVisibility` entirely, so a grant scoped to one project could have
  read every project's name, rank, and health out of the ordering. The narrowing
  was added to `project.ListRoadmap` and applied on the relay path as well as the
  API path, so closing the reachability gap tightened the relay surface too.

### 4.4 Two refusals, kept apart

| Error | Means | The fix |
|---|---|---|
| `*ScopeError` | the installation does not admit this method | widen the installed profiles |
| `*UnservedMethodError` | admitted, but this API exposes no way to reach it | relay-direct client, or the coordinator's ContextVM surface |

Collapsing them would send an integrator to widen a scope profile that was never
the obstacle. The served/unserved rule is derived from the published manifest
alone: **a mutation is reachable through `prepareMutation` whatever its name;
everything else needs a root Query field.**

*(First implementation used the manifest's `read` flag and was wrong: that flag
means "in the coordinator's projected read catalog", which at the time
`inbox/list` was not. Caught by the test that asserted the distinction. The rule
stays derived from fields rather than from that flag even now that `inbox/list`
and `notify-prefs/get` ARE in the catalog — being answerable by the coordinator
and being reachable through this API are two different facts, and the SDK must
keep answering the second one.)*

### 4.5 Client-side scope validation is convenience, not authority

**The coordinator is the only authority.** The check is advisory in exactly one
direction: it refuses what the coordinator would refuse, and never admits what
the coordinator would not. A local "yes" means nothing until the coordinator
agrees.

It runs **first** — before a signature is produced and before a byte is sent —
because a call the installation cannot make should cost nothing.
`TestScopeExceedingCallRefusesBeforeTheWire` asserts zero requests *and* zero
signer calls.

The wording is the coordinator's, byte for byte. The SDK cannot import it (§4.1),
so `test/sdkcontract` proves the two agree over **every non-empty subset** of the
profile vocabulary × a range of methods. Duplication that is merely intended
drifts; duplication that is tested does not. The same test pins the profile
table, all fourteen error codes, the NIP-98 constants, and that the SDK parses
the service's exact rate-limit wording.

### 4.6 Signer seam and rate limits

`type Signer func(ctx, UnsignedEvent) (SignedEvent, error)` — a function type on
purpose. A signature may come from a local key, a NIP-46 bunker, a hardware
device, or an operator's broker; this SDK chooses none of them and never sees key
material. It *does* verify the signer returned the event it was asked to sign —
the one part of the flow it cannot verify by construction — so a buggy signer
cannot produce a header authorizing a request nobody made.

Writes are **prepare → you sign → submit**. There is no one-call write, because a
one-call write would mean something other than the caller authored the change.
The fast-fail check binds *both* steps, so a scope-exceeding write reaches the
wire at neither.

`RATE_LIMITED` becomes `*RateLimitError` with `RetryAfter` parsed from the
service's exact wording. **The SDK does not retry.** A silent retry hides latency
(you would tune timeouts against a number that has nothing to do with the
service) and amplifies overload (a rate limit is the service saying it has less
capacity than you want; resending from every client at once is how a busy service
becomes an unavailable one). A message the SDK cannot parse yields a zero
duration rather than a guess.

### 4.7 Examples

Four programs — `tasks` (task:read + task:write), `comments` (comment:write),
`notifications` (notification:read), `projects` (project:read) — runnable against
any coordinator including a local harness. Each has a test that **runs** it
against a hermetic stand-in, because a program that compiles and panics on its
first call is not an example of anything.

`demo.Report` RETURNS an `*UnservedMethodError` rather than printing it, so every
example fails on one. It used to print: while the §4.3 gap was open, an example
that refused to run would have been an example of nothing. Now that no profile
method is unserved, an unserved one is a contract defect, and the examples are
what says so.

### 4.8 TypeScript SDK: LANDED (`nostrig-firt`)

Deferred here originally, and the deferral's reasoning held: it was built only
once the certification story existed. All three original points survive intact
and are now enforced rather than intended.

- **The browser peer does not need it, and must not have it.** The web client is
  a certified Nostr peer. It reads relays and signs events; a GraphQL client
  would be a second, weaker path to data it already has. The SDK is therefore a
  SEPARATE pnpm project with its own lockfile rather than a member of the web
  workspace — sharing a workspace is how a browser bundle acquires a dependency
  nobody decided to add.
- **The audience is non-browser Node integrations**, and the package says so in
  its own doc comment rather than only in a design document.
- **The certification story came first.** See §4.8.1.

#### 4.8.1 The certification: extend `test/sdkcontract`, not a parallel package

The item asked for an honest decision between extending `test/sdkcontract` and
standing up a parallel `test/tssdkcontract`. **Extending won**, for one reason
that outweighs the tidiness of a separate directory: *the refusal-wording matrix
must exist exactly once.*

`test/sdkcontract` is the only package in the tree permitted to import both
`internal/...` and the published SDK — that is its stated reason to exist. A
parallel package would need precisely the same imports and would rebuild
precisely the same matrix, and the two copies would then be free to drift apart
while both reported agreement. Recreating the exact failure the certification
exists to prevent, inside the certification, would have been self-defeating.

The cost is stated rather than hidden: that package now has two jobs. They are
separated by file, and the corpus is generated from the **coordinator** rather
than from the Go SDK — a corpus derived from the Go SDK would certify the
TypeScript SDK against the Go SDK's opinion, so a Go SDK defect would propagate
silently into the second client and both would agree on the wrong answer.

The mechanism is the one the repository already uses thirteen times for the
browser peer: Go emits a frozen corpus, TypeScript reads **that path** and must
reproduce it. Registered as the `sdk-contract` row in x7v.4's ledger, with the
Go end in `make acceptance-cross-language` and the TypeScript end in a new
required CI job.

#### 4.8.2 What the corpus carries, and why each part

| Section | Why a client that got it wrong would fail undiagnosably |
|---|---|
| scope table + refusal wording over **every non-empty profile subset** × 5 methods | a client explaining the rule in its own words explains it differently from the authority; the rendering of a SET is what gets got wrong |
| admitted union, carried once per set | a client handed the union on every row never has to compute it, so wrong union logic would still reproduce every message |
| error codes | a client branches on them |
| NIP-98 constants | a header built to different constants is rejected as unauthenticated with no hint why |
| rate-limit wording | the retry hint is parsed out of it |
| method reachability | it is what tells a client a call cannot work before it spends a signature |
| GraphQL documents | see below |

The `documents` section is the one part sourced from the reference Go SDK rather
than from the coordinator, and it is called out in the artifact rather than left
to be noticed. It is admissible for a specific reason: every document in it is
parsed against the real published SDL by
`TestEverySDKDocumentIsValidAgainstThePublishedSchema`, in the same package and
with the same representative variables. So the corpus carries documents that are
PROVEN valid against the schema, and a second-language client reproducing them
byte-for-byte inherits that proof — which is how this package gets SDL
validation without shipping a GraphQL parser to re-derive it.

#### 4.8.3 Fail-build on drift, without Node

The generator is a **Go** package living beside the TypeScript it emits. That
placement is the point: a contract change made by somebody with no Node
installed still regenerates and still fails `go test ./...` if the result was
not committed. Three of the four gates need no Node at all:

| Property | Gate |
|---|---|
| `src/contract.gen.ts` is generated from the current published contract | `go test ./sdk/ts/manifest/...` |
| `contract/*.json` match the published `docs/api/v1` artifacts | `go test ./sdk/ts/manifest/...` |
| No source imports anything outside the package | `go test ./sdk/ts/manifest/...` |
| Every certified fact is reproduced exactly | `make sdk-ts-test` (required CI job) |

The zero-internal-coupling rule is asserted from Go for the same reason. Its
one exemption — the corpus loader, which must reach into the Go tree to read the
corpus in place — is named explicitly in the rule, so it stays a decision rather
than a hole.

#### 4.8.4 Zero runtime dependencies

Not a Nostr library, not an HTTP client. Signing is a caller-supplied function
and the transport is the platform's own `fetch`; the only non-Node import in the
package is its own generated contract. Choosing a Nostr library would have been
choosing a signer on the caller's behalf, which is exactly what the `Signer`
seam exists to avoid.

### 4.9 Acceptance evidence

| Claim | Test |
|---|---|
| SDK compiles against v1 contract fixtures and fails on drift | `TestGeneratedContractMatchesThePublishedManifest`, `TestEmbeddedContractMatchesThePublishedArtifacts`, `TestSDKWasGeneratedAgainstThisBuildsContract` (scratch-and-revert proven, §4.2) |
| NIP-98 round-trip against a hermetic server | `TestNIP98HeaderBindsTheExactRequest` |
| A tampering signer is refused | `TestASignerThatChangesTheEventIsRefused` |
| Scope-exceeding call refuses with the exact message *before the wire* | `TestScopeExceedingCallRefusesBeforeTheWire` |
| Message byte-identical to the coordinator, over every profile subset | `TestScopeMessageIsByteIdenticalToTheCoordinator` |
| Full scope matrix | `TestScopeValidationMatrixMatchesTheContract` |
| Rate limit is a typed error and is not retried | `TestRateLimitedResponseIsATypedErrorAndIsNotRetried` |
| Admitted-but-unserved stays a distinct error type, and no profile method is in that state | `TestAdmittedButUnservedMethodIsADistinctError`, `TestEveryProfileMethodIsServedByThisAPI` |
| Every read a profile admits has a Query field | `TestEveryReadMethodAProfileAdmitsHasAGraphQLField` (service) |
| Mutation flow never signs for the caller | `TestMutationFlowIsPrepareThenSubmitAndNeverSignsForTheCaller` |
| SDK stays publishable on its own | `TestSDKDependsOnNothingInternal` |
| Published query fields authorize against their declared methods | `TestEveryPublishedQueryFieldAuthorizesAgainstItsDeclaredMethod` |
| Every example program runs, and fails on an unserved method | `TestExampleRunsAgainstAHermeticService` ×4 |

---

## 5. Ecosystem closure (`nostrig-cunn`) — landed

### 5.1 The criterion, proven end to end

> **Phase 3 criterion: "API applications cannot exceed their referenced grant scopes." — PASS**

`test/acceptance/apiecosystem` walks the whole chain from signed events and then
tries to break it. Nothing about the authority path is stubbed: a real signed
kind-30910 app registration measured against a real signed origin allowlist, a
real signed `security/grant.v3` carrying a real app block, folded by the real
security reducer, resolved by the real `teampolicy` resolver, decided by the real
`taskfabric` seam, reached over a real NIP-98 signature across real HTTP into the
real GraphQL server by the published Go SDK.

The headline number, logged by the walk itself:

```
criterion: 7 admitted, 136 refused (74 reaching the authorization gate), of 143 registry methods
```

Seven is exactly `|task:read ∪ comment:write|`. The count is asserted, not
sampled — a silently shrinking profile cannot pass by admitting fewer.

| Assertion | Test |
|---|---|
| Admitted for exactly its profile methods; every other registry method refused | `TestInstalledAppIsAdmittedForExactlyItsProfileMethods` |
| A profile the app **declared** but was not installed with is refused, with the exact wording | `TestDeclaringAProfileIsNotConsentToIt` |
| Rotation (revoke + install) retires the old grant and admits the new, without widening | `TestRotatingAnInstallationRetiresTheOldGrantAndAdmitsTheNew` |
| App revocation renders the installation inert — a decision, not pending evidence | `TestAppRevocationRendersTheInstallationInert` |
| Restart-safe: a second reader reaches identical answers from signed events alone | `TestASecondReaderReachesTheSameAnswersFromSignedEventsAlone` |
| Rebuild from retained history preserves the installation and does not widen it | `TestRebuildPreservesTheInstallationAndTheAppProjection` |
| The SDK reaches the coordinator over NIP-98 and is admitted in-profile | `TestTheGoSDKReachesTheCoordinatorOverNIP98` |
| A team-scoped installation may not answer repository-wide questions | `TestATeamScopedInstallationMayNotAnswerRepositoryWideQuestions` |
| Out-of-profile refused by the SDK **and** by the coordinator, with one wording | `TestOutOfProfileIsRefusedByTheSDKAndByTheCoordinatorWithOneWording` |
| App revocation is visible to the SDK on the wire | `TestAppRevocationIsVisibleToTheSDK` |

Two things the walk is deliberately careful about:

- **A client that lies is refused by the authority.** The out-of-profile test
  builds a second client that *claims* a profile it does not hold, gets past its
  own local check, and is refused by the coordinator with the identical message.
  That is the client-side check's whole justification: removing it would change
  nothing about what is permitted.
- **Pre-gate refusals are not counted as scope refusals.** Some methods refuse
  before the app gate because this walk does not supply the signed entity their
  own parameter contract requires. Demanding a specific reason from a request
  that never got there would be asserting something untrue, so the reason is
  asserted for exactly the 74 that reached the gate.

**Stubbed, and what it costs:** the *indexer's* authorizer admits every family
the walk publishes — who may register an app is decided in `internal/coordination`
and proven adversarially there (owner-only; admins refused). The GraphQL server
has no projection store, so an authorized read answers with an evidence refusal
rather than rows; that is the correct thing to assert on, because a refused
request never reaches the index at all.

### 5.2 What the gate caught

A gate that catches nothing has proven nothing. This one caught two real
defects, both invisible to every test that existed.

#### 5.2.1 The GraphQL list surface was unauthorizable under signed grants

`resolvers_read.go` injected `repo_addr` into the parameter map **after**
authorization. Every method whose repository is resolved from `repo_addr` — that
is, every list field — was therefore authorized against a parameter map naming
no repository, and refused with `repo_unresolved` before any grant was consulted.

Nothing caught it because the package's own tests authorize through stubs that
ignore parameters, and item 3's narrowing test passed `repo_addr` explicitly.
The first real round trip found it immediately.

Fixed by assembling the parameters once, before authorization, so authorization
and execution are asked about the same request. Verified by scratch-and-revert:
reverting the fix fails the acceptance walk.

#### 5.2.2 The SDK's GraphQL documents were never validated

The Go SDK asked for `evidence { complete }`. The schema publishes
`completeness`. Every hermetic SDK test passed anyway — a fake server that
echoes canned JSON never parses the query it was sent.

Fixed, and closed at the build gate: the documents now live in one exported
table and `TestEverySDKDocumentIsValidAgainstThePublishedSchema` parses every one
of them against the real compiled schema. A field the schema does not publish is
now a test failure rather than something an integrator discovers.

### 5.3 Contract discipline

- **v1 floor** (`schema-surface.v1.json`) — every type, field, argument, enum
  member, input field and method v1 promises. Never regenerated inside v1;
  `-update-contract` refuses to re-author it. A breaking change cannot be made
  to pass, which is the point.
- **Bytes fixture** (`schema-contract.v1.json`) — one `schema_id` over the SDL
  and all generated catalogs. Any change moves it and must be acknowledged.
- Breaking vs additive is defined in §3.2 and enforced by `CompareSchemaSurface`,
  itself tested row by row in both directions.
- Exercised for real in item 4: adding `graphql_fields` passed the floor
  untouched and correctly demanded a bytes acknowledgement.

### 5.4 Scope model

Closed v1 vocabulary — `task:read`, `task:write`, `project:read`,
`project:write`, `comment:write`, `notification:read` — frozen by schema name;
extension requires a new schema. Profiles **partition** the methods they name (no
method in two), so revoking one cannot leave a capability admitted by another.
Deliberate exclusions: no profile admits destruction (`task/delete`, `purge`,
`restore`), moderation (`comment-edit`, `comment-delete`), or any authority
administration. Profiles are not hierarchical.

The registry ceiling for `integration-bot` is **derived** from that table, and
the role is inert without an installation — otherwise a plain `grant/issue`
naming it would reach every profile method with no app, no consent, and no
revocation cascade.

### 5.5 Delegated-app installation

An installation **is** a grant carrying an app block (`security-grant.v3`), not a
parallel credential. The block makes revocation cascade, makes admission come
from the frozen profile table, and pins the registration revision the installer
consented to. Not delegable. Roles exactly `{integration-bot}`. Method scopes may
only narrow the profile set.

Consent is a signed kind-27235 challenge bound in every field; freshness is a
**submission-time** property and the signed grant is the replay-time authority.
Retiring an installation reuses `grant/revoke` — revocation only narrows, so
requiring a separate uninstall would be strictly worse. Rotation is revoke +
install; there is no refresh surface.

### 5.6 SDK matrix

| Language | Status |
|---|---|
| **Go** | **Landed** — `sdk/go/manifest`, generated from `docs/api/v1`, publishable as its own module, cross-checked byte-for-byte against the coordinator in `test/sdkcontract` |
| **TypeScript** | **Landed** — `sdk/ts/manifest`, for non-browser Node integrations only. Generated from `docs/api/v1` by a **Go** generator so drift fails the Go gate with no Node installed; zero runtime dependencies; publishable as its own npm package; certified against the coordinator-generated `sdk-contract` corpus that the Go SDK is also held to (§4.8). Deliberately NOT in the web pnpm workspace: the browser peer must not be able to acquire it by sharing one |

### 5.7 Rate-limit model

**Operational configuration, not signed state.** A limit describes this
service's capacity, moves with capacity planning, and can only ever refuse —
there is nothing for a verifier to check. Token bucket per (repository,
installation grant event ID), so rotation resets the budget. `RATE_LIMITED` with
`rate-limited, retry after Ns`, deliberately distinct from `FORBIDDEN`. The SDK
surfaces it as a typed error and does **not** retry.

**The boundary, stated:** per-app limits an owner sets and every coordinator must
honour *would* grant an app more than the default, and belong in signed state
under a new schema name, pinned by the installation. Deliberately not built.

### 5.8 NIP-98 with installation credentials

Unchanged verifier: method, URL, body digest, freshness, single-occurrence
security tags, URL rebuilt from configuration so no proxy header can choose what
a signature is checked against. The `grant` tag pins the installation grant, so
revoking it revokes the credential on the next request with nothing cached in
between. Kind 27235 now carries both this and the consent challenge; neither can
be mistaken for the other, asserted rather than argued.

### 5.9 Deferrals

| Item | Bead | Why |
|---|---|---|
| Browser install UI (panel, TS challenge port, NIP-07/NIP-46, Playwright) | `nostrig-qdnq` follow-up | The Go half landed in §2.7. The web client never received the §1 registrations panel, so the browser half is its own change: it needs the panel, a byte-exact TypeScript port of the challenge canonicalization, and a second-origin e2e fixture |
| ~~TypeScript SDK~~ | `nostrig-firt` | **LANDED.** Built once the certification story existed, which was the condition of the deferral. Certified against a coordinator-generated corpus both SDKs are held to; registered as the `sdk-contract` row in x7v.4's ledger — see §4.8 |
| ~~Query fields for `notification:read` and `project:read`'s rollup/health/roadmap/initiative reads~~ | `nostrig-rvzz` | **LANDED.** Six additive Query fields; the floor fixture was untouched and the bytes fixture regenerated. Both pinning tests inverted into prohibitions — see §4.3 |
| Streaming / subscriptions | — | Stays on Nostr per the directive. Relays are the event bus; the SSE generation stream is a cursor-recovery aid for integrations, not a second one |
| Abuse budgets for unauthenticated traffic | — | Operational hardening; this API has no anonymous path |

### 5.10 Workstream closure

All five items landed. The Phase 3 criterion this workstream owns is **PASS**,
proven end to end by `test/acceptance/apiecosystem` rather than asserted.
