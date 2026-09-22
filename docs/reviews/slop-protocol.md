# Slop Audit — `internal/protocol` and the schema-consumer packages

**Date:** 2026-09-21
**Scope:** `internal/protocol` (~23k LOC non-test), `internal/materializer`, `internal/formula`,
`internal/taskmodel`, `internal/teampolicy`, `internal/cycle`, `internal/savedview`,
`internal/tasktemplate`.
**Mode:** read-only. No code was modified.
**Question asked:** not "is it broken" — it isn't, tests are green — but "is it the *wrong shape*":
kludges standing in for the correct implementation, and quality patterns that impose avoidable
maintenance cost.

Every finding below states (1) the correct shape, cited to a primitive that already exists in this
repo or the stdlib, and (2) the cost of leaving it. Findings where the correct shape would be
*larger* than what exists are marked **needs review** rather than prescribed.

---

## What came back clean

Worth stating up front, because it narrows the result to real signal. Across all eight packages
(non-test files) there are **zero** occurrences of:

- `//nolint` directives
- `recover()`
- `context.Background()` buried in call chains
- `fmt.Print*` / `log.Print*` used as logging (C5)
- `interface{}` (the codebase consistently uses `any`, and almost always a concrete struct)
- regexes longer than 80 characters — the only two regexes in scope are
  `internal/protocol/blossom.go:8` (`([a-f0-9]{64})(\..+)?$`) and its test twin (S8: none)

The slop here is **structural and duplicative**, not defensive or evasive.

---

## Findings

| # | Sev | Code | Location | Observed |
|---|-----|------|----------|----------|
| 1 | **High** | S4 | `protocol/{conversation_origins,intake_configuration,retention_policy,sla_policy,abuse_budget,notification_preferences}.go` | 6 copies of the singleton-entity coordinate parser, already drifted into 3 behaviours |
| 2 | **High** | C1 | 8 sites across `protocol/`, `materializer/`, `formula/` | Kind `30617` as a bare literal while `gonostr.KindRepositoryAnnouncement` exists and is already imported |
| 3 | **High** | S4 | `protocol/team_policy.go:1201,1225,1245,1269` + 4 more | 8-member "bounded sorted-unique validated set" clone family |
| 4 | **High** | S5 | `protocol/formula.go:606,612` | `cloneFormula` runs a *validating* canonicalizer and discards its error |
| 5 | Med | S4 | `protocol/cycle.go:580`, `template.go:286`, `workflow.go:182` | 3 byte-identical scope-anchor decomposers |
| 6 | Med | S4 | `savedview/canonical.go:137,146`; `tasktemplate/canonical.go:116`; `notification/canonical.go:416,425` | `digestJSON` and `sortedUnique` triplicated verbatim, error strings included |
| 7 | Med | S4 | ~20 sites in `protocol/` | Open-coded "is this coordinate anchored in this repository" block |
| 8 | Med | S7 | `protocol/{cycle,template,workflow,project,saved_view}.go` | 8 zero-policy aliases of `teamPolicyIdentifier`, one 3 hops deep |
| 9 | Med | S1 | `protocol/dashboard.go:456` | Inline IIFE re-parses a coordinate that was parsed on the line above |
| 10 | Med | S1 | 4 parsers in `protocol/` | `len(parts) < 2` guards on a state the preceding call made impossible |
| 11 | Med | S5 | `formula/compiler.go:479-483` | `cloneProto` deep-copies via JSON round-trip, both errors discarded |
| 12 | Med | S9 | `taskmodel/model.go:644-648` | `json.Marshal` called twice per comparison inside a sort comparator |
| 13 | Low | S4 | `taskmodel/model.go:1000` vs `1010-1014` | Two different equality mechanisms for the same type, adjacent |
| 14 | Low | S5 | `tasktemplate/form.go:35`; `materializer/compensation.go:271,393` | Digest/decode errors dropped into a success-shaped result |
| 15 | Low | S5 | `materializer/sets.go:167,185` | Dead `_ = add` compiler-appeasement |
| 16 | Low | S3 | `savedview/canonical.go:17-21`, `tasktemplate/canonical.go:18-22` | Same 5-line rationale essay pasted in two packages |
| 17 | Low | C2 | 51 sites in `protocol/` | `%v` on an error where the same package uses `%w` 302 times |
| 18 | *needs review* | S2 | 6 negative table tests in `protocol/` | Assert only `err == nil` → fail; the case name carries the meaning |

---

### 1. **High · S4** — Six copies of the singleton-entity coordinate parser, already drifted

`internal/protocol/conversation_origins.go:41`, `intake_configuration.go:100`,
`retention_policy.go:164`, `sla_policy.go:61`, `abuse_budget.go:138`,
`notification_preferences.go:345`

**Observed.** Six exported functions with the identical signature
`(coordinate string) (owner, repository string, err error)` implement the same six steps: split the
coordinate, call `parseEntityCoordinate`, assert the entity ID is the singleton constant, recover the
author, prove the author is the repository owner. Four of them
(`conversation_origins`, `retention_policy`, `sla_policy`, `abuse_budget`) are byte-identical apart
from the entity constant and the noun in the error string:

```go
parts := strings.SplitN(coordinate, ":", 3)
repository, id, err := parseEntityCoordinate(coordinate, EntityAbuseBudget)
if err != nil { return "", "", err }
if id != AbuseBudgetEntityID { return "", "", fmt.Errorf("abuse budget coordinate id must be current") }
owner, err = RepositoryCoordinateOwner(repository)
if err != nil { return "", "", err }
if len(parts) < 2 || parts[1] != owner {
    return "", "", fmt.Errorf("abuse budget coordinate author is not repository owner")
}
```

The drift has already happened, which is the point. `intake_configuration.go:100` expresses the same
rule differently (`owner = parts[1]`, compared against a separately-named `repositoryOwner`, no
length guard). And `notification_preferences.go:345` is a *third* behaviour: it never proves the
author is the repository owner at all — it only checks `lowerHexID(owner)` — while uniquely adding a
`validateRepositoryCoordinate(repository)` call the other five omit. Three semantics behind one
naming convention.

**Correct shape.** `parseEntityCoordinate` (`internal/protocol/team_policy.go:500`) already computes
`parts := strings.SplitN(coordinate, ":", 3)` at line 505 and already has the author in
`parts[1]` — it just throws it away, returning only `(scope, id)`. Widen it to
`(author, scope, id string, err error)` and add one shared
`parseOwnerScopedEntityCoordinate(coordinate string, entityType EntityType, entityID string)` beside
it. The six call sites collapse to one line each, the redundant re-split disappears, and whether
`notification_preferences` is meant to be the odd one out becomes a visible decision instead of an
invisible one.

**Cost.** Drift that has already occurred and will continue: a rule tightened in one parser silently
leaves five siblings on the old rule. Each new singleton entity adds a seventh copy by template.
Because these parsers gate *who is allowed to author a policy document*, the divergence sits directly
on the authorization surface — a reader auditing "does every policy coordinate prove owner
authorship?" must read six functions and will find that one says no.

---

### 2. **High · C1** — Kind `30617` written as a literal while the named constant is already imported

Code sites (comments excluded):

| File:line | Form |
|---|---|
| `internal/protocol/cycle.go:586` | `case 30617:` |
| `internal/protocol/template.go:292` | `case 30617:` |
| `internal/protocol/workflow.go:188` | `case 30617:` |
| `internal/protocol/validate.go:935-936` | `if kind != 30617 {` |
| `internal/protocol/team_policy.go:583` | `canonicalCoordinateSet("repository_scopes", …, 30617)` |
| `internal/protocol/team_policy.go:1120` | `canonicalCoordinateSet("repository_scopes", …, 30617)` |
| `internal/materializer/canonical.go:105-106` | `parts[0] != "30617"` — *string* form |
| `internal/formula/compiler.go:524` | `repository := "30617:" + syntheticOwner + ":local"` |

(Out of scope but same defect, listed for completeness: `internal/dependency/policy.go:171`.)

**Observed.** The tell is line 586-588 of `cycle.go`, where both styles appear inside a single
`switch`:

```go
switch kind {
case 30617:
    return scope, "", nil
case KindCollaborationEntity:
```

So the file knows kind constants are the convention and uses one in the very next case arm.

**Correct shape.** `gonostr.KindRepositoryAnnouncement Kind = 30617` is defined at
`third_party/fiatjaf.com/nostr/kinds.go:538`, and `internal/protocol` **already imports**
`gonostr "fiatjaf.com/nostr"` in several files. No new dependency, no import cycle. Alternatively,
re-export it from `internal/protocol/kinds.go`, which already houses exactly this case: `KindGiftWrap
= 1059` and `KindAppInstallChallenge = 27235` are foreign kinds named there with a comment saying
they exist "so the signer and the verifier cannot drift apart about which kind" — the repository
kind deserves the same treatment. `internal/nostr/kinds.go:11` has its own
`KindRepositoryAnnouncement = 30617`, but `internal/nostr` imports `internal/protocol`, so protocol
cannot use it; that is precisely why the constant belongs in `protocol/kinds.go` or comes from
`gonostr`.

**Cost.** Grep-invisibility: a search for `KindRepositoryAnnouncement` finds the converter and the
development-automation source but not the schema layer that actually validates every repository
coordinate. Two encodings of the same fact (`30617` and `"30617"`) that no compiler relates. The
string form in `materializer/canonical.go:105` means the materializer's notion of a repository
coordinate cannot be changed in lockstep with the protocol's.

---

### 3. **High · S4** — Eight-member "bounded sorted-unique validated set" clone family

`internal/protocol/team_policy.go:1201` (`canonicalCoordinateSet`), `:1225` (`canonicalEventIDSet`),
`:1245` (`canonicalTaskScopes`), `:1269` (`canonicalMethodScopes`);
`notification.go:1202` (`sortedUniqueReasons`); `notification_preferences.go:796`
(`sortedUniqueStrings`); `template.go:1046` (`canonicalTemplateIdentifierSet`);
`saved_view.go:1445` (`canonicalSavedViewTerms`).

**Observed.** All eight are the same seven-line skeleton — empty→`nil`, over-limit→error, copy,
`sort.Strings`, then one loop that validates each element and compares it to its predecessor for
duplicates. Only the per-element predicate and the error wording differ:

```go
// team_policy.go:1245
out := append([]string(nil), values...)
sort.Strings(out)
for index, value := range out {
    if !validIdentifier(value) { return nil, fmt.Errorf("task_scopes contains an invalid task id") }
    if index > 0 && out[index-1] == value {
        return nil, fmt.Errorf("task_scopes contains a duplicate task id %q", value)
    }
}
```

`canonicalCoordinateSet` swaps in a kind check, `canonicalEventIDSet` swaps in `lowerHexID`,
`canonicalMethodScopes` swaps in `canonicalMethodName`, `canonicalTemplateIdentifierSet` swaps in
`templateIdentifier`, `sortedUniqueReasons` swaps in `notificationReasonCode`. Identical control
flow, eight times.

**Correct shape.** One unexported helper in the package:

```go
func canonicalSet(field string, values []string, max int, valid func(string) error) ([]string, error)
```

Each of the eight becomes a two-line call. The element predicates all already exist as named
functions (`validIdentifier`, `lowerHexID`, `canonicalMethodName`, `templateIdentifier`,
`notificationReasonCode`), so this is a pure extraction — no new abstraction is invented, and the
"which limit constant applies here" decision stays at the call site where it is readable.
`canonicalSavedViewNumbers` (`saved_view.go:1425`) is the `[]int32` sibling and can either stay or
take a generic parameter; that call is a judgement, not a defect.

**Cost.** Eight places to fix a normalization rule. The `nil`-on-empty convention, the
sort-then-adjacent-compare duplicate strategy, and the "is over-limit checked before or after
dedup?" ordering are re-decided in each copy — and `canonicalSavedViewTerms:1446` already diverges
by erroring on empty input instead of returning `nil`. Cognitive load: a reviewer cannot tell at a
glance whether a given set canonicalizer is the standard one or a variant, so every one must be read
in full.

---

### 4. **High · S5** — `cloneFormula` runs a validating canonicalizer and swallows its error

`internal/protocol/formula.go:589-614`, specifically lines 606 and 612.

**Observed.** `cloneFormula` is a deep-copy helper called once, at `CanonicalFormulaV1`
(`formula.go:139`), before any validation. Its neighbouring lines copy JSON fields the obvious way
(`append(json.RawMessage(nil), input.Variables[index].Default...)`). But two lines reach for a
*validator* instead of a copier and discard its error:

```go
gate.Configuration, _ = canonicalFormulaBindings(gate.Configuration)   // :606
...
output.Components[index].Bindings, _ = canonicalFormulaBindings(input.Components[index].Bindings)  // :612
```

`canonicalFormulaBindings` (`formula.go:433`) returns `nil, error` on a bad binding name or
non-canonical JSON. So on invalid input the "clone" silently *erases* the map rather than copying
it. The work is also redundant: the same function is called again, with the error properly checked,
at `formula.go:349` for the gate configuration and at ~`:250` for component bindings.

**Correct shape.** Deletion. Replace both lines with a plain map copy in the idiom the surrounding
lines already use, and let the real canonicalization at `:349` and `:250` own validation — which it
already does. A function named `clone*` should not be able to change the value it clones.

**Cost.** False confidence and a shape lie. Any future caller of `cloneFormula` that does *not*
subsequently re-canonicalize gets a formula with its bindings quietly deleted and no error. Today
the two downstream canonicalizations mask it, so the defect is invisible to the test suite and will
stay invisible until someone reuses the clone helper — exactly the failure mode that makes swallowed
errors expensive.

---

### 5. **Med · S4** — Three byte-identical scope-anchor decomposers

`internal/protocol/cycle.go:580` (`CycleScopeAnchor`), `template.go:286` (`TemplateAnchor`),
`workflow.go:182` (`WorkflowConfigurationAnchor`).

**Observed.** The three bodies are identical token-for-token except for the word "cycle" / "template"
/ "workflow" inside three error strings:

```go
kind, err := coordinateKind(scope)
if err != nil { return "", "", fmt.Errorf("workflow scope: %w", err) }
switch kind {
case 30617:
    return scope, "", nil
case KindCollaborationEntity:
    anchor, anchorErr := TeamAnchorRepository(scope)
    if anchorErr != nil { return "", "", fmt.Errorf("workflow scope: %w", anchorErr) }
    return anchor, scope, nil
default:
    return "", "", fmt.Errorf("workflow scope must be a repository or team coordinate")
}
```

The three functions immediately above them (`cycle.go:~565`, `template.go:~275`, `workflow.go:~170`,
each ending `"<noun> team is not anchored in repository %s"`) are a second identical triplet.

**Correct shape.** One unexported `scopeAnchor(label, scope string) (repository, team string, err
error)` taking the noun as a parameter, with the three exported names kept as one-line wrappers if
the public surface must be preserved. This also removes three of the eight `case 30617:` sites in
finding 2 at a stroke.

**Cost.** Churn multiplier: adding a third legal scope kind (an organization scope, say) is a
three-file edit that is trivially forgettable in one. Cognitive load: a reader comparing cycle,
template, and workflow scoping must diff three functions to discover that the answer is "they are
the same".

---

### 6. **Med · S4** — `digestJSON` and `sortedUnique` triplicated verbatim across packages

`internal/savedview/canonical.go:137` and `:146`; `internal/tasktemplate/canonical.go:116`;
`internal/notification/canonical.go:416` and `:425`; `internal/protocol/notification_preferences.go:796`.

**Observed.** `digestJSON` appears three times, identical but for the error string
("encode canonical value" / "encode evaluation value" / …):

```go
func digestJSON(value any) (string, error) {
    encoded, err := json.Marshal(value)
    if err != nil { return "", fmt.Errorf("encode canonical value: %w", err) }
    digest := sha256.Sum256(encoded)
    return hex.EncodeToString(digest[:]), nil
}
```

`sortedUnique` appears three times *including its error strings* — `"collection contains an empty
value"` and `"collection repeats %q"` are literally the same text in `savedview/canonical.go:146`,
`notification/canonical.go:425`, and (renamed `sortedUniqueStrings`)
`protocol/notification_preferences.go:796`. There is also a fourth `digestJSON` variant at
`internal/api/graphql/contract.go:528` with signature `(value any) string` — same body, error
dropped.

**Correct shape.** These packages all already import `internal/protocol`
(`savedview/canonical.go:10`, `tasktemplate/canonical.go:11`). Export one
`protocol.DigestJSON` and one `protocol.SortedUniqueStrings` — the latter is the degenerate case of
the `canonicalSet` helper proposed in finding 3 — and delete the four copies. The identical error
strings are the proof that this was copy-paste, not convergent design.

**Cost.** These functions define *digest identity*: `EvaluationInputDigest`
(`savedview/canonical.go:118`) and `RecurrenceRequestDigest` (`tasktemplate/canonical.go:73`) both
document themselves as the contract a port must reproduce ("so a port can hash the same bytes this
implementation does"). A stable cross-package hash contract implemented by three independently
editable copies is a drift hazard aimed squarely at the thing the comments promise is stable.

---

### 7. **Med · S4** — The "anchored in repository" check, open-coded ~20 times

Representative sites in `internal/protocol`: `notification.go:853,862,871,880`;
`saved_view.go:1366,1374,1382`; `dashboard.go:457,470,481`; `project.go:373`;
`notification_preferences.go:450`; `intake_request.go:401,608`; `intake_decision.go:705`;
`customer.go:375`; `view_user_intent.go:224`; `cycle.go:573`; `template.go:279`; `workflow.go:175`.

**Observed.** The same three-statement block, repeated with a different parser and noun each time.
Four consecutive instances in one function (`notification.go:849-881`):

```go
repository, err := ProjectCoordinateRepository(pins.Subject)
if err != nil { return …, fmt.Errorf("subject: %w", err) }
if repository != evidence.Repository {
    return …, fmt.Errorf("subject project is not anchored in repository %s", evidence.Repository)
}
```

The string `"is not anchored in repository"` appears at 50+ sites repo-wide, ~20 of them in
`internal/protocol`.

**Correct shape.** The per-family extractors already exist and already have a uniform signature
`func(string) (string, error)`: `ProjectCoordinateRepository` (`project.go:344`),
`CycleCoordinateRepository` (`cycle.go:639`), `SavedViewCoordinateRepository`
(`saved_view.go:815`), `TeamAnchorRepository` (`team_policy.go:488`), `IntakeCoordinateRepository`
(`intake_request.go:332`), `CustomerCoordinateRepository` (`customer.go:127`),
`AppRegistrationCoordinateRepository` (`app_registration.go:278`). That uniformity is the whole
enabling condition for:

```go
func requireAnchor(label, coordinate, repository string, parse func(string) (string, error)) error
```

Twenty three-line blocks become twenty one-line calls.

**Cost.** Load, not correctness — but substantial load in a 23k-LOC package. It also obscures
coverage: answering "which coordinate fields are anchor-checked and which are not?" currently
requires reading every validator, because an omission looks exactly like ordinary code that isn't
there. A named helper makes the absence conspicuous.

---

### 8. **Med · S7** — Eight zero-policy aliases of `teamPolicyIdentifier`

`internal/protocol/cycle.go:1304`, `:1318`; `template.go:1070`, `:1075`, `:1081`;
`workflow.go:672`, `:674`; `project.go:652`, `:654`; `saved_view.go:1716`; `formula.go:552`;
`namespace.go:129`.

**Observed.** A family of one-line functions that own no policy whatsoever:

```go
func cycleIdentifier(value string) bool     { return teamPolicyIdentifier(value) }
func templateIdentifier(value string) bool  { return teamPolicyIdentifier(value) }
func workflowIdentifier(value string) bool  { return teamPolicyIdentifier(value) }
func projectIdentifier(value string) bool   { return teamPolicyIdentifier(value) }
func savedViewIdentifier(value string) bool { return teamPolicyIdentifier(value) }
func workflowDisplayName(value string) bool { return teamPolicyDisplayName(value) }
func projectDisplayName(value string) bool  { return teamPolicyDisplayName(value) }
func cycleDigest(value string) bool         { return lowerHexID(value) }
func formulaStepKey(value string) bool      { return formulaIdentifier(value) }
func templateText(value string, maxBytes int) bool { return intakeText(value, maxBytes) }
```

`TemplateIdentifierValue` (`template.go:1070`) makes it three hops:
`TemplateIdentifierValue` → `templateIdentifier` → `teamPolicyIdentifier`.
`ValidateRepositoryCoordinate` (`namespace.go:129`) is an exported alias of the unexported
`validateRepositoryCoordinate` in the same package.

**Correct shape.** Deletion, with two named exceptions kept. `templateIdentifier` carries a real
comment explaining *why* it delegates ("a template scope nests a team coordinate, so the
vocabularies have to agree"), and `TemplateIdentifierValue` is documented as deliberately exported
so an external evaluator is held to the identical rule. Those two are load-bearing. The other eight
have no comment and no divergence: call `teamPolicyIdentifier` / `teamPolicyDisplayName` /
`lowerHexID` directly, or — if the per-family naming is genuinely wanted — collapse to a single
`canonicalIdentifier` and drop the team-policy-specific name that all of them inherit anyway.

**Cost.** False confidence, and it is the expensive kind. The aliases *imply* each entity family owns
a tunable grammar; in fact editing `teamPolicyIdentifier` silently redefines what a legal cycle ID,
template ID, workflow ID, project ID, and saved-view ID are, across five schemas, with no call site
naming the shared rule. A maintainer asked to loosen cycle IDs will find `cycleIdentifier`, edit it,
and either break four other schemas or add a ninth alias to avoid doing so.

---

### 9. **Med · S1** — Inline IIFE re-parsing a coordinate parsed on the previous line

`internal/protocol/dashboard.go:452-458`

**Observed.**

```go
if _, _, _, _, err := ParseCycleCoordinate(question.Cycle); err != nil {
    return fmt.Errorf("widget %q %s question requires a cycle coordinate: %v", widget.ID, question.Kind, err)
}
if repo, err := func() (string, error) { _, r, _, _, e := ParseCycleCoordinate(question.Cycle); return r, e }(); err == nil && repo != repository {
    return fmt.Errorf("widget %q cycle is not anchored in repository %s", widget.ID, repository)
}
```

The first statement parses and discards all four values. The second declares an anonymous
single-use function whose only purpose is to reshape a 5-value return into a 2-value one, re-parses
the same string, and then guards on `err == nil` for an error the line above already proved is nil.

**Correct shape.** `CycleCoordinateRepository` (`internal/protocol/cycle.go:639`) is *exactly* this
function and is already exported:

```go
func CycleCoordinateRepository(coordinate string) (string, error) {
    _, repository, _, _, err := ParseCycleCoordinate(coordinate)
    return repository, err
}
```

Both statements collapse into one call to it. The neighbouring case arm at `dashboard.go:465` uses
the direct multi-return form and the arm at `:475` uses `ParseSavedViewCoordinate` inline — so three
adjacent branches solve the same problem three ways.

**Cost.** Cognitive load out of all proportion to the work done: a reader must decode a closure to
learn that it means "get the repository". The dead `err == nil` guard is a validated-impossible-state
that reads like a real condition, so a future editor cannot tell whether the nil case is meaningful.
It is also the clearest single example in the package of a kludge standing in for an existing helper.

---

### 10. **Med · S1** — `len(parts) < 2` guards on a state the preceding call made impossible

`internal/protocol/conversation_origins.go:54`, `retention_policy.go:177`, `sla_policy.go:74`,
`abuse_budget.go:151`

**Observed.** Each of the four checks `if len(parts) < 2 || parts[1] != owner` — but `parts` comes
from `strings.SplitN(coordinate, ":", 3)` and the check only runs *after*
`parseEntityCoordinate` returned successfully, which itself indexes `parts[2]`
(`team_policy.go:513`) with no guard at all, having established via `coordinateKind` that the string
is a three-segment coordinate. If `len(parts) < 2` were reachable, `parseEntityCoordinate` would
have panicked first.

The inconsistency is the tell: the same repository both indexes `parts[2]` unguarded and guards
`parts[1]` — in code paths where the second runs strictly after the first.

**Correct shape.** Delete the `len(parts) < 2` disjunct. Better: it disappears entirely under
finding 1, since a widened `parseEntityCoordinate` returns the author directly and no caller
re-splits.

**Cost.** Defensive ceremony that teaches the wrong lesson. It signals to a reader that `parts` is
untrusted here, which is false, and it will be copied into the seventh singleton-entity parser.
Meanwhile the *genuinely* unguarded index at `team_policy.go:513` looks less safe than it is by
comparison.

---

### 11. **Med · S5** — `cloneProto` deep-copies via JSON round-trip, discarding both errors

`internal/formula/compiler.go:479-483`

**Observed.**

```go
func cloneProto(input ProtoV1) ProtoV1 {
    raw, _ := json.Marshal(input)
    var output ProtoV1
    _ = json.Unmarshal(raw, &output)
    return output
}
```

On any marshal or unmarshal failure this returns a zero-valued `ProtoV1` with no signal. `ProtoV1`
carries `json.RawMessage` fields (via `canonicalBindingMap`, `compiler.go:486`), and `json.Marshal`
*does* error on an invalid `RawMessage` — so the failure mode is reachable in principle, and it
produces an empty proto that downstream code treats as a real one.

**Correct shape.** The same package already demonstrates the explicit idiom — `canonicalizeProto`
(`compiler.go:447`) walks the structure field by field. `internal/protocol/formula.go:589`
(`cloneFormula`) and `internal/materializer/canonical.go:48` (`cloneEvent`) both deep-copy by
explicit field assignment plus `append([]T(nil), src...)`. Use that idiom, or at minimum return
`(ProtoV1, error)`.

**Cost.** Fragility plus a silent-zero failure mode. JSON round-tripping as a copy mechanism also
quietly drops any field without a JSON tag and normalizes numbers through `float64`, so the "clone"
is not guaranteed to equal its input — a property no reader would expect from a function named
`clone`.

---

### 12. **Med · S9** — `json.Marshal` inside a sort comparator

`internal/taskmodel/model.go:643-649`

**Observed.**

```go
func sortArtifacts(refs []ArtifactDocument) {
    sort.SliceStable(refs, func(i, j int) bool {
        left, _ := json.Marshal(refs[i])
        right, _ := json.Marshal(refs[j])
        return string(left) < string(right)
    })
}
```

Two marshals and two string allocations per comparison — O(n log n) marshals for an O(n) amount of
distinct data — with both errors discarded.

**Correct shape.** Decorate-sort-undecorate: marshal each element once into a parallel
`[]struct{key string; ref ArtifactDocument}`, sort on `key`, write back. Or compare the fields that
define artifact identity directly (`validateArtifacts` at `model.go:651` shows the struct is small
and its significant fields are known). The doc comment's goal — "two writers that recorded the same
artifacts in different orders produce the same document" — is met identically by either.

**Cost.** Efficiency, and shape: encoding is being used as a comparison primitive. The discarded
errors mean an unmarshalable artifact sorts as the empty string and silently lands first, so a
malformed element changes the order of well-formed ones — the opposite of the determinism the
comment promises.

---

### 13. **Low · S4** — Two equality mechanisms for the same type, ten lines apart

`internal/taskmodel/model.go:998-1001` vs `:1003-1015`

**Observed.** `MaterialEqual` compares two `materialDocument` results with `reflect.DeepEqual`.
`MaterialChangedFields`, immediately below, compares the *same* two values by marshalling both to
JSON, unmarshalling each into a `map[string]json.RawMessage`, and diffing keys — with all four
errors discarded (`:1010-1014`).

**Correct shape.** One comparison basis. If field-level granularity is needed, derive both answers
from the map diff (`MaterialEqual` = "diff is empty"); if not, use reflection in both. Either way the
two functions should not be able to disagree about whether two documents are equal.

**Cost.** Drift between two answers to the same question. `reflect.DeepEqual` and JSON-key equality
differ on `omitempty` zero values, on `nil` versus empty slices, and on numeric representation — so
`MaterialEqual` can report "equal" while `MaterialChangedFields` returns a non-empty list, or the
reverse. Low severity only because the blast radius is one package.

---

### 14. **Low · S5** — Errors dropped into success-shaped results

`internal/tasktemplate/form.go:35`; `internal/materializer/compensation.go:271`, `:393`

**Observed.**

```go
// form.go:35 — inside the FormComplete branch
validation.AnswersDigest, _ = answersDigest(stated)
return validation
```

A `FormValidation` reporting `Outcome: FormComplete` is returned with a silently-empty
`AnswersDigest` if digesting failed. In `compensation.go` the pattern is decode-shaped:

```go
var alias string
_ = json.Unmarshal(op.Value, &alias)
if alias != "" && … {          // undecodable is silently treated as absent
```

**Correct shape.** `answersDigest` (`tasktemplate/canonical.go:109`) already returns an error and the
enclosing function already has refusal machinery — `refuse(ReasonFactsInvalid, …)`
(`tasktemplate/types.go:370`) — used a few lines away at `form.go:107`. Route the error there. For
the two `compensation.go` sites, either check the error or add a one-line comment stating that
undecodable is deliberately equivalent to absent; right now the intent is unrecoverable from the
code.

**Cost.** False confidence in an evidence field. `AnswersDigest` exists so a consumer can verify
which answers were validated; an empty one attached to a `FormComplete` outcome is worse than an
error, because it is indistinguishable from "no answers".

---

### 15. **Low · S5** — Dead `_ = add`

`internal/materializer/sets.go:167` and `:185`

**Observed.** `add, exists := element.adds[dot]` binds `add`, which is never read; eighteen lines
later `_ = add` exists purely to silence the compiler.

**Correct shape.** Deletion: `if _, exists := element.adds[dot]; !exists {` at `:167`, and remove
line 185.

**Cost.** Small but pure noise — a reader must scan the intervening block to confirm `add` is
genuinely unused, and the `_ = add` line invites the reading that it is a placeholder for work not
yet done.

---

### 16. **Low · S3** — The same rationale essay pasted into two packages

`internal/savedview/canonical.go:17-21` and `internal/tasktemplate/canonical.go:18-22`

**Observed.** Near-verbatim:

> *"Canonicalizing rather than requiring canonical input is deliberate here, and the opposite of the
> rule for signed payloads: facts are assembled by a reader from whatever order a store happened to
> return, and the guarantee that matters is that two readers who hold the same facts in different
> orders produce the same answer and the same digest."*

versus

> *"Canonicalizing rather than demanding canonical input is deliberate and is the opposite of the
> rule for signed payloads: a run assembles these facts from whatever order a store returned them in,
> and the guarantee that matters is that two runners holding the same facts in different orders
> produce the same plan and the same digest."*

Same argument, reworded. Comment density across non-test `internal/protocol` is 17% (4,148 of 23,219
lines).

**Correct shape.** State the rule once — a package doc comment on `internal/protocol`, or a short
`docs/protocol/` note — and have both sites reference it in one line. Note that most prose in these
packages is *good*: the `DomainRetention` comment (`protocol/kinds.go:~85`) and the
`VerifyRolloverPlan` comment (`cycle/rollover.go:~160`) each record a non-obvious decision and why
the alternative fails. This finding is narrowly about the duplicated paragraph, not about commenting
style.

**Cost.** Drift in documentation rather than code: the two copies already differ in wording, and
when the rule changes one will be updated. A reader who finds both cannot tell whether the
differences are meaningful.

---

### 17. **Low · C2** — `%v` on errors where the same package uses `%w`

`internal/protocol`: 51 sites (`template.go:1030,1040`; `dashboard.go:410,454,467,479`; and ~45
more) against 302 uses of `%w`. `internal/materializer`: 11 `%v` against 3 `%w`.

**Observed.** Within a single function, both conventions appear:
`dashboard.go:454` wraps with `%v` while `dashboard.go:457` in the adjacent arm uses a plain message,
and `saved_view.go:1362` uses `%w` for the structurally identical case.

**Correct shape.** `%w`. The package already defines sentinel errors — `ErrInvalidEvent`,
`ErrUnsupportedKind`, `ErrUnsupportedSchema` (`protocol/validate.go:35-37`),
`ErrCoordinationEpochUnsafe` (`repository_policy.go:45`), `ErrAttachmentExpiryBinding`
(`sealed_attachment.go:16`) — so an unwrappable chain is a real loss of capability, not a style
preference.

**Cost.** Low today: no in-scope package calls `errors.Is`/`errors.As` on these errors (only
`internal/formula` uses them at all, 4 sites). The cost is optionality — a caller who later wants to
distinguish "unsupported schema" from "malformed field" across 51 paths cannot, and the 302 `%w`
sites create a reasonable expectation that they can. `internal/tasktemplate`'s 16 `%v` uses are
*not* a defect: they feed `refuse(ReasonX, …)`, which deliberately converts to a typed refusal
reason rather than wrapping.

---

### 18. ***needs review*** **· S2** — Negative table tests assert only that an error occurred

`internal/protocol/app_registration_test.go:108-118`; `saved_view_test.go:279-287`;
`notification_test.go:108-124`, `:403-417`; `intake_test.go:228-266`;
`notification_preferences_test.go:339-375`

**Observed.** Six tables of named mutations, each asserting only non-nil:

```go
for name, mutate := range cases {
    payload := f.personalPayload()
    mutate(&payload)
    if _, err := CanonicalSavedViewV1(payload); err == nil {
        t.Fatal("a malformed saved view was accepted")
    }
}
```

A case named `"duplicate label"` passes if the payload is refused for *any* reason. Should the shared
fixture drift so that every payload is invalid for an unrelated reason, all cases still pass and the
table stops testing what its names claim.

**Why "needs review" rather than a prescription.** The obvious fix — assert on the error *message* —
is worse (it is the implementation-coupling this audit exists to find). The right fix is refusal
reason codes, and `internal/protocol` does not have them: it uses bare `fmt.Errorf` with three
coarse sentinels. Other packages in scope *do* — `materializer` has
`reject(CodeInvalidValue, …)` / `CodeIllegalTransition` (`materializer/reducers.go:24,120`) and
`tasktemplate` has `refuse(ReasonTemplateInvalid, …)` (`tasktemplate/types.go:370`). Extending that
model to `internal/protocol` is a larger change than the current code, across a 23k-LOC package and
its vector fixtures. Per the audit rule, that is a decision for the owners, not a finding.

**Cost if left.** Confidence-shaped rather than correctness-shaped: a large, reassuring-looking
refusal suite whose per-case meaning is carried entirely by the case name and not by any assertion.

---

## Top 5 by severity

1. **#1 — Six drifted copies of the singleton-entity coordinate parser** (S4).
   `conversation_origins.go:41`, `intake_configuration.go:100`, `retention_policy.go:164`,
   `sla_policy.go:61`, `abuse_budget.go:138`, `notification_preferences.go:345`. Already three
   different behaviours behind one naming convention, on the authorship-authorization path. Fix by
   widening `parseEntityCoordinate` (`team_policy.go:500`) to return the author it already computes.

2. **#2 — Kind `30617` as a bare literal at 8 sites** (C1). `gonostr.KindRepositoryAnnouncement`
   exists at `third_party/fiatjaf.com/nostr/kinds.go:538` and `internal/protocol` already imports
   `gonostr`. `cycle.go:586` uses the literal and the named `KindCollaborationEntity` in adjacent
   arms of one `switch`. Two encodings (`30617` and `"30617"`) that no compiler relates.

3. **#3 — Eight-member sorted-unique-set clone family** (S4). `team_policy.go:1201/1225/1245/1269`,
   `notification.go:1202`, `notification_preferences.go:796`, `template.go:1046`,
   `saved_view.go:1445`. One `canonicalSet(field, values, max, valid)` replaces all eight; every
   element predicate already exists as a named function.

4. **#4 — `cloneFormula` swallows a validating canonicalizer's error** (S5).
   `protocol/formula.go:606,612`. A `clone*` function that silently erases the bindings map on
   invalid input. Currently masked by re-canonicalization at `:349` and `:250` — which also makes
   the two calls redundant. Fix is deletion.

5. **#5 — Three byte-identical scope-anchor decomposers** (S4). `cycle.go:580`, `template.go:286`,
   `workflow.go:182`, plus a second identical triplet directly above them. Collapsing these also
   removes three of the eight literal-`30617` sites in finding 2.

---

## Method note

All findings were verified against source lines read directly; file:line references were checked
after the fact. Three read-only explore probes were dispatched during the audit — one surfaced the
swallowed-error set in `formula`/`taskmodel` that an over-narrow grep of mine had missed (its
claims were re-verified at source before inclusion), one produced the S2 test material in
finding 18, and one degenerated into a repetition loop and was discarded without using its output.
Two candidate findings were investigated and **dropped** after reading the source, and are recorded
here so they are not re-raised:

- `materializer/bootstrap.go:61-62` compares a checkpoint to its rebuild via `json.Marshal` with
  discarded errors. Checked `TaskCheckpointV3`/`TaskStateV3` (`protocol/schemas.go:68-175`): no
  `json.RawMessage` fields, and Go marshals map keys in sorted order — the marshal cannot fail and
  the comparison is deterministic. Not a defect.
- `cycle/rollover.go` calls `protocol.CanonicalCycleV1` four times (`:106`, `:153`, `:172`, `:192`).
  Read in full: each call is on a distinct value, and the whole-payload comparison strategy is
  explicitly justified in the `VerifyRolloverPlan` comment. Not redundant validation.
