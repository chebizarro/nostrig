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

### 2.7 Browser redirect UX: deferred, by decision

The v1 flow is **CLI-driven**: `manifest app install --app … --scope-profile …
--target … --team …` produces two signatures (consent, then grant) and submits
them together. Everything it does is signed Nostr.

The browser redirect/callback UX is a **follow-up**, not an oversight. It adds an
HTTP origin, a session, and a callback URL to a path that currently has none of
them, and the redirect URI patterns registered in §1.3 exist precisely for it —
nothing in v1 resolves or contacts them. A named follow-up bead is filed by the
operator.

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

## 3–5. Remaining items

Not yet started; briefs follow one at a time. Public GraphQL documentation,
SDKs, and the workstream acceptance gate.
