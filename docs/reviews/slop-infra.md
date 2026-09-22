# Slop Audit — Infrastructure, Test Harness, Agent Artifacts

**Scope:** `Dockerfile`, `docker-compose.yml`, `deploy/`, `scripts/`, `.github/workflows/`, `config/`, `Makefile`, `test/acceptance/`, `test/compat/`, `test/sdkcontract/`, `internal/testsupport/`, `docs/`, `AGENTS.md`, `CLAUDE.md`, `IDENTIFIERS.md`, `README.md`, `skills/`, `.claude/commands/`.

**Method:** read-only. Every finding below was verified against file contents read during this audit; line numbers are cited from the files as they stand. Out of scope: Nostr protocol semantics, stubs/missing features, application code under `internal/` other than `testsupport`.

**What this is not:** a bug hunt. Everything here works. The question asked of each item was "is this the right *shape*, and does a better-shaped thing already exist?"

## Findings not reported, and why

Two things the brief asked about turned out to be clean, and saying so is part of the result.

- **`exec.Command("docker")` in acceptance tests** — `test/acceptance/live_test.go:170-178` and `test/acceptance/three_agent_live_test.go:979-985` are both `runCompose`/`runComposeCommand` wrappers that call `CombinedOutput()` and check **only the error**. The output is used solely as failure context in `t.Fatalf`/`fmt.Errorf`. Nothing is scraped, split, or pattern-matched. Per the stated guard this is legitimate and not fragile. Not reported. (Log scraping *does* occur, but in a **script** — see L-3.)
- **Root-level agent litter** — a sweep for `*_COMPLETE.md`, `*_SUMMARY.md`, `RECENT_CHANGES.md`, `Untitled*.md`, `*HANDOFF*`, `*.orig`, `*.rej`, `*.bak` across the tree (excluding `third_party/`, `build/`, `node_modules/`) returned **zero** matches at root and in `docs/`. No `prompt-exports/` directory exists. The root `.test` binaries (`protocol.test`, `taskfabric.test`, 60 MB combined) are correctly covered by `.gitignore:9` and are untracked. Clean.
- **`sed -i` config mutation** — a grep for `sed -i`, `sed --in-place`, `>> .env`, `>> docker-compose`, `tee -a *.service` across `*.sh`, `Makefile`, `*.yml`, `*.go` returned **zero** matches. No unit or Dockerfile is mutated in place. (A non-in-place `sed` translation table does exist — see L-3.)
- **Dockerfile multi-stage / digest pinning / non-root / stale doc references** — excluded by the brief, and the three doc paths cited in Dockerfile comments (`docs/designs/gonostr-subscription-race.md:12`, `docs/legal/bd-binary-name-review.md:25`, and `docs/designs/collaboration-api-v1.md` in the API unit) all **exist**. No secrets in `ENV`/`ARG`. There is exactly one `Dockerfile` in the repo, so no second-Dockerfile drift.

---

## Findings

| # | Sev | Code | File:lines | Observed |
|---|-----|------|------------|----------|
| S-1 | structural | S2/I1 | `Makefile:141-142`, `Makefile:531,533`, `.github/workflows/ci.yml` (absent) | The vendored-fork integrity gate is invoked by nothing automatic |
| S-2 | structural | I1 | `Dockerfile:17-32,39-40` vs `Makefile:65-70`, `deploy/systemd/manifest-api.service:18-19` | Image builds 2 of 4 binaries; a shipped systemd unit needs a third |
| S-3 | structural | I1/CI | `Makefile:613-614`, `Makefile:618-632`, `ci.yml:284-293,330-346` | Three build paths for one image; the scanned artifact is not the published one |
| S-4 | structural | I2 | `deploy/systemd/nostrig-serve@.service:1-44` | 44-line verbatim duplicate of `manifest-serve@.service` |
| S-5 | structural | S4 | `scripts/run-bd-compat-live.sh` vs `scripts/run-team-acceptance-live.sh` | Two ~90%-identical scripts that have already drifted |
| S-6 | structural | CI | `ci.yml:19-27,59-67,104-112,137-145,163-171` | Checkout+Go setup copy-pasted 5×; pnpm+Node 2× |
| D-1 | drift | S2 | `scripts/validate-deployment.sh:10-16,46-48` | "Validation" asserts a file contains literals typed into the validator |
| D-2 | drift | I2 | `test/acceptance/compose.yaml:1`, `docker-compose.yml:34,60` | Pre-rename project and volume names pinned by compatibility |
| D-3 | drift | I2 | `config/manifest-acl.example.json`, `config/nostrig-acl*.example.json` | Three ACL examples, two name prefixes, three placeholder conventions |
| D-4 | drift | I2 | `internal/envutil/env.go:25-41` vs `docker-compose.yml:53,57`, `scripts/validate-deployment.sh:31-35`, `scripts/run-disposable-signet-acceptance.sh:9-16` | One deprecation policy, three implementations, one warning |
| D-5 | drift | I2 | `test/acceptance/compose.yaml:6,11,16` vs `Makefile:447`, 3 scripts | The relay endpoint triple is written out in five places |
| D-6 | drift | I2 | `test/acceptance/compose.yaml:31`, `scripts/run-disposable-signet-acceptance.sh:8`, `Makefile:48` | One variable, two defaults, and a port collision between them |
| D-7 | drift | C6 | `skills/nostrig-agent/SKILL.md:2,11` | Skill directory and `name:` carry the old project name |
| C-1 | confidence | S2 | `test/compat/beads/golden/live-relay-{roundtrip,restart}/*.stderr` (13 files) | 13 zero-byte goldens where the harness has a declarative "empty" |
| C-2 | confidence | S2 | `test/compat/beads/golden/stub-matrix/*` (12), `process-stub-matrix/dolt-json.stderr` | Refusal *prose* byte-compared as a contract; one golden duplicated across dirs |
| C-3 | confidence | S2 | `test/compat/beads/golden/live-relay-readback/` (3 files, 74 bytes) | A "readback" scenario whose list golden has no rows |
| C-4 | confidence | S2 | `test/compat/beads/golden/` (165 files) | 14 distinct duplicate-content groups covering 55 files |
| C-5 | confidence | S2 | `test/acceptance/three_agent_live_test.go:147-156` | Busy-sleeps on the wall clock to mint distinct second-resolution timestamps |
| C-6 | confidence | S2 | 5 sites (see below) | Five hand-rolled deadline-poll loops, five intervals, no shared helper |
| C-7 | confidence | I3 | `Makefile:580`, `scripts/run-disposable-signet-acceptance.sh:67` | `sleep 4` as relay readiness; `sleep 11` hardcoding a dependency's internal window |
| L-1 | load | C6 | `CLAUDE.md` (whole file), `AGENTS.md:3-13,39-84` | The beads/session block exists four times, once byte-identically with a parent file |
| L-2 | load | C6 | `.claude/commands/*.md` (847 lines), `.claude/settings.json` | Tool-managed generated files committed to a shared repo; empty settings |
| L-3 | load | I3 | `scripts/run-disposable-signet-acceptance.sh:58-59,93-99` | Log-scraped identity; six-expression `sed` URL translation table |
| L-4 | load | I3 | `Makefile:628-629` | `grep -Eo` regex extracting a field from a JSON file, with `jq` already required elsewhere |
| L-5 | load | C6 | `ci.yml:175-181` | A seven-line narrative comment with no job under it |
| L-6 | load | C6 | `docs/designs/gonostr-blossom-test-decoupling.patch` | Untracked, unregistered, referenced by nothing |
| L-7 | load | I3 | `docs/designs/*.patch` (12), `scripts/verify-nostr-fork.sh:13-26` | A patch series whose order lives in a shell array, stored in a docs directory |
| L-8 | load | I1 | `scripts/run-disposable-signet-acceptance.sh:116-123` | Digest pinning dropped and a toolchain installed from the network mid-test |
| L-9 | load | I3 | `scripts/verify-nostr-fork.sh:44,52` | Second `trap ... EXIT` replaces the first; the scratch dir leaks |
| X-1 | cosmetic | I3 | `Makefile:60,356` | One 600-character `.PHONY` line, a second `.PHONY` 300 lines later, one target in neither |

---

### S-1 — The vendored-fork integrity gate runs nowhere

**Observed.** `scripts/verify-nostr-fork.sh` reconstructs `third_party/fiatjaf.com/nostr` as "pinned upstream release + exactly these 12 registered patches" and diffs it against the tree (`verify-nostr-fork.sh:50-67`). It is the only mechanism that answers "does this fork contain anything beyond the change we think it does?" (`verify-nostr-fork.sh:5-6`). It is exposed as `make nostr-fork-verify` (`Makefile:141-142`), and the comment directly above it states it is deliberately excluded from `check` because it may need the network (`Makefile:138-140`). It is also absent from `test-full` (`Makefile:533`) and — verified by grep — appears **nowhere** in `.github/workflows/ci.yml`. The only instruction that it should ever run is prose: "run it when touching the fork or before a release."

**Correct shape.** The stated blocker is network access, and the gate itself already handles that: `verify-nostr-fork.sh:41-47` only fetches when `$(go env GOMODCACHE)/fiatjaf.com/nostr@$VERSION` is absent. CI already runs `actions/setup-go` with `cache-dependency-path: go.sum` (`ci.yml:23-26`), i.e. it already has network and a warm module cache. The gate belongs as a step in the existing `quality` job alongside `make check` (`ci.yml:28-29`), or as its own job with the same independence rationale already written for `compat-live` (`ci.yml:93-98`).

**Cost.** False confidence, and the largest one in the repo. The patch series includes `nip44-extended-length-padding.patch` — a change to a cryptographic padding routine — and nine patches to the Blossom authorization and upload handlers. Nothing mechanically prevents an edit landing directly in `third_party/` and being indistinguishable from upstream. The gate's own comment says tidiness "demonstrably does not hold on its own" (`Makefile:90-95`), which is exactly the argument for wiring this one in. L-6 is the predicted failure mode already realised: an unregistered patch is sitting in the patch directory right now and nothing noticed.

### S-2 — One image, two of four binaries, and a unit for a binary nobody builds

**Observed.** `make build` produces four binaries: `manifest`, `bd`, `manifest-api`, `manifest-indexer`, plus a `nostrig` symlink (`Makefile:65-71`). The `Dockerfile` builds exactly two — `manifest` (line 22) and `bd` (line 32) — and copies both into the runtime stage (lines 39-40) with a `nostrig` symlink (line 41). `deploy/systemd/manifest-api.service:18-19` runs `/usr/local/bin/manifest-api`, and `Makefile:7-9` explains at length that `manifest-api` is a separate binary precisely because it is a **separate trust surface**: "it holds no signing key, reads a read-only projection, and serves nobody the coordinator serves." No image, compose service, or packaging target ships it. `manifest-indexer` (`Makefile:11-15`, described as the binary a hosted deployment needs) is likewise unpackaged.

**Correct shape.** The reasoning for splitting the binaries is already written in `Makefile:7-15` and enforced in the systemd hardening (`manifest-api.service:3-6`: no signing key, `ProtectSystem=strict`, empty `CapabilityBoundingSet`). That reasoning applies identically at the image boundary. The Dockerfile's existing build stage is already reusable: add `--target` stages, or drive `IMAGE_NAME`/`CMD_DIR` from the Makefile variables that already exist (`Makefile:16-19`) to produce one image per binary. Shipping `bd` inside the coordinator image is the clearest case — `Dockerfile:23-26` justifies it as "for local and CI use", but CI builds `bd` from source via `make test-binaries` (`ci.yml:35-36`) and never uses the image for it.

**Cost.** Security surface and a packaging gap. The coordinator image carries a second CLI that the entrypoint never invokes, widening what an attacker with execution in that container can reach. Meanwhile the one service whose whole design argument is isolation has a hardened unit file and no artifact to run under it — the hardening is aspirational. A reader of `deploy/` reasonably concludes `manifest-api` is deployable; it is not, by any path in this repo.

### S-3 — Three ways to build the image; the scanned artifact is not the published one

**Observed.** `Makefile:613-614` builds with `docker build`. `Makefile:618-632` builds with `docker buildx build --output type=oci` plus SBOM and provenance, gated on `bd-name-review-gate`. `ci.yml:284-285` runs `make release-image`, then `ci.yml:287-293` scans the resulting `build/manifest.oci.tar` with Trivy and `ci.yml:295-304` uploads it. The `publish` job then **builds the image again from scratch** with `docker/build-push-action` (`ci.yml:330-338`), pushes it, and scans that different result (`ci.yml:340-346`). The OCI archive that `image` produced, scanned, and uploaded is discarded. Separately `make image` (`Makefile:613`) is referenced only by `docs/build.md:63` and by nothing automated.

**Correct shape.** Build once, publish by digest. `release-image` already records the immutable manifest digest to `build/image-digest.txt` (`Makefile:628-631`), which is exactly the handle needed: the `publish` job should consume the `image` job's uploaded artifact (`ci.yml:298-303` already uploads `manifest.oci.tar` and `image-digest.txt`) and push it with `docker buildx imagetools` or `crane push`, rather than re-running the build. The `image:` target itself is redundant with `release-image` and can be deleted or aliased.

**Cost.** False confidence and churn. The Trivy gate at `ci.yml:287-293` certifies a tarball that is thrown away; the image users pull is a second, independently-produced artifact whose provenance attestations come from a different builder invocation with different flags (`--sbom=generator=...` and `--platform linux/amd64` in the Makefile vs `sbom: true` and no platform pin in the action). Two build paths for one output is two things to keep in sync, and the `bd`-naming gate wired into `release-image` (`Makefile:618`) is a property of only one of them.

### S-4 — `nostrig-serve@.service` is a verbatim copy of its replacement

**Observed.** Substituting `nostrig`→`manifest` and `NOSTRIG_`→`MANIFEST_` through `deploy/systemd/nostrig-serve@.service` produces a file that differs from `deploy/systemd/manifest-serve@.service` in **exactly one token**: the parenthetical "(deprecated compatibility alias)" in `Description=`. Forty-three of forty-four lines are duplicated, including all fourteen hardening directives (`NoNewPrivileges` through `RestrictAddressFamilies`, lines 29-41 / 28-40).

**Correct shape.** The compatibility the file provides is already delivered twice elsewhere: the binary symlink `ln -s manifest /usr/local/bin/nostrig` (`Dockerfile:41`, and `Makefile:71` for local builds) means `nostrig serve` already works, and `internal/envutil/env.go:25-41` already resolves every `NOSTRIG_*` variable to its `MANIFEST_*` equivalent automatically. What remains unique to this file is the unit *name* and the `/etc/nostrig/` credential paths — which systemd expresses declaratively as `Alias=nostrig-serve@.service` in the `[Install]` section of `manifest-serve@.service`, no second file required. If the legacy `/etc/nostrig/` paths must be honoured, that is a `Environment=`/`LoadCredential=` override drop-in (`/etc/systemd/system/manifest-serve@.service.d/legacy.conf`), not a fork of the unit.

**Cost.** Drift, and specifically security drift. Fourteen hardening directives now exist in two places. Any future hardening change — adding `ProtectProc=`, tightening `SystemCallFilter=` (which `manifest-api.service:47` already has and neither serve unit does) — must be made twice, and a reviewer has no mechanical signal when it is made once. The deprecated copy is the one more likely to be forgotten and the one running on older deployments.

### S-5 — Two live-tier scripts, one script's worth of logic, already drifting

**Observed.** `scripts/run-bd-compat-live.sh` and `scripts/run-team-acceptance-live.sh` share, essentially verbatim: the `set -euo pipefail`/`umask 077`/`repo_root` preamble (lines 13-21 / 15-21), the relay constant (both line 31), the `fail()` helper (both 33-36), the three-line Docker availability triad (both 38-40), the `rm -rf`/`mkdir -p` artifact reset (44-45 / 43-44), the three `SIGNET_*` placeholder exports (50-52 / 49-51), the `compose()` wrapper (54-56 / 53-55), the `teardown()` trap that captures logs then `down -v --remove-orphans` (58-67 / 57-64), and the `nc -z` readiness loop over ports 17001-17003 (75-81 / 73-79). What differs is: the env-var prefix, the project name, one extra `[ -x "$binary" ]` check, one `nsec1` placeholder string, the `go test` invocation, and a `-update` guard.

They have **already drifted**: `run-team-acceptance-live.sh:94-98` ends with a check that the test log contains no `--- SKIP`, with the comment "A skip is not a pass." `run-bd-compat-live.sh` has no equivalent — despite its own header (lines 5-7) making precisely that argument: "A live tier that skipped ... would report success for a run that certified nothing, which is the one outcome it exists to prevent."

**Correct shape.** One parameterized runner. Everything that differs is a value: tier name, artifact root, timeout, test package, `-run` pattern, environment variables to export, and an optional required binary. A single `scripts/run-live-tier.sh <tier>` with a small case block, or a sourced `scripts/lib/live-tier.sh` providing `require_docker`, `wait_relays`, `teardown`, and `assert_no_skip`, covers both call sites. `Makefile:380` and `Makefile:357` already invoke them through named targets, so the call sites are stable.

**Cost.** Drift and false confidence, demonstrated rather than hypothetical. The compat-live tier can currently report PASS on a run in which every scenario skipped, and its own comment says that is the one outcome it exists to prevent. That is the cost of copying: the fix was written once and the copy did not receive it.

### S-6 — CI repeats its setup five times

**Observed.** `ci.yml` defines eight jobs. The pair `actions/checkout` + `actions/setup-go` (with `go-version: 1.25.12` and `cache-dependency-path: go.sum`) appears identically at lines 19-26, 59-66, 104-111, 137-144, and 163-170 — five times, fifteen lines each. The pair `pnpm/action-setup@...v4.1.0` + `actions/setup-node` appears at 200-210 and 228-238. `retention-days: 14` appears seven times. The Go version `1.25.12` is written five times in this file and again at `Makefile:49` and `Dockerfile:3`.

**Correct shape.** A composite action at `.github/actions/setup-go/action.yml` reduces each of the five blocks to a single `uses: ./.github/actions/setup-go`, and pins the version in one place. GitHub composite actions are the standard mechanism and require no new tooling. The Go version itself should come from `go.mod`'s `toolchain` line via `go-version-file: go.mod` — `actions/setup-go` supports it, and the repo already uses the file-based form for Node (`node-version-file: web/.node-version`, `ci.yml:208,236`), so the pattern is established in this same file.

**Cost.** Churn and drift. A Go bump is a seven-line edit across three files today; the `node-version-file` treatment it already applies to Node makes it a one-line edit. Actions are correctly SHA-pinned, which means each pin must also be updated five times.

### D-1 — `validate-deployment.sh` asserts the validator's own contents

**Observed.** `scripts/validate-deployment.sh:10-16` runs `jq -e` asserting that `deploy/bahia/service-create.json` has `.jsonrpc == "2.0"`, `.method == "service/create"`, `.params.name == "manifest"`, `.params.repo_url == "https://git.sharegap.net/cascadia/nostrig"`, and `.params.runtime_type == "compose"`. Those five values are a transcription of five of the file's six fields. Lines 46-48 do the same in the other direction with `grep -Fq`: two of them assert that literal configuration lines exist in `manifest-serve@.service`, and the third asserts that the string `Deprecated compatibility unit` — a **comment** — exists in `nostrig-serve@.service`. Lines 19-25 and 37-43 then repeat the same five-variable environment block verbatim.

**Correct shape.** Two different things are conflated here and want separating. The genuinely mechanical checks are the ones that ask a tool a question the repo cannot answer by inspection: `docker compose config --quiet` (line 28) is one — it proves the file parses and interpolates. Line 29's `compose_config | grep -Fq 'mode: "0400"'` should ask the same tool structurally: `docker compose config --format json | jq -e '.services["manifest-serve"].secrets[0].mode == 256'` — and `jq` is already a hard requirement of this script at line 8. The literal-equality assertions at 10-16 and 46-48 assert nothing a diff would not; if the intent is "these values are load-bearing and must not change silently," the mechanism for that is a code owner rule or a schema, not a second copy of the values. Asserting a deprecation *comment* exists (line 48) has no defensible form and should simply be deleted.

**Cost.** False confidence and churn. A script named `validate-deployment.sh`, wired into `acceptance-smoke` (`Makefile:415`) and therefore into the CI `extended` job, reports "deployment manifests: valid" on the strength of checks that cannot fail except by deliberate edit — and when someone does make that edit, they must make it twice. The `repo_url` assertion is the sharpest illustration: the URL is currently correct, but pinning it in a test means a repository move becomes a deployment-validation failure, which is not information.

### D-2 — Pre-rename identifiers pinned by compatibility

**Observed.** `test/acceptance/compose.yaml:1` declares `name: nostrig-acceptance`, which determines the Docker network, container, and volume names the whole harness operates against. `docker-compose.yml:33-34` retains the volume `nostrig-state` with the comment "Retain the legacy volume name so existing Compose deployments keep state," and declares it at line 60. `deploy/bahia/service-create.json:7-8` names `repo_url: .../cascadia/nostrig` and `artifact_repo: ghcr.io/chebizarro/nostrig` while `params.name` is `manifest`.

**Correct shape.** "Needs review" for the production volume — `docker-compose.yml:33` gives a real reason (an in-place rename orphans operator state) and the correct fix is a documented migration, which is larger than what exists. The **test** compose project name has no such constraint: nothing persists across runs, both live scripts already pass `-p "$project"` with a per-PID name (`run-bd-compat-live.sh:25,55`; `run-team-acceptance-live.sh:25,54`) which **overrides** `name:` entirely, and `run-disposable-signet-acceptance.sh` does not, so it is the only consumer that sees `nostrig-acceptance`. The `name:` key is therefore both stale and inconsistently honoured; deleting it makes the project name always explicit.

**Cost.** Cognitive load and inconsistency. A reader tracing why a volume is called `nostrig-acceptance_relay-1-data` finds a name that two of three consumers override. The bahia descriptor is the more confusing case: one JSON object in which the service is `manifest` and its artifact repository is `nostrig`.

### D-3 — Three ACL examples, two prefixes, three placeholder conventions

**Observed.** `config/` contains `manifest-acl.example.json`, `nostrig-acl.example.json`, and `nostrig-acl-signed-grants.example.json`. The first two describe the same structure (`callers`, `roles`, `repositories`, `close_policy`) and differ in exactly two ways: the second carries `"mode": "legacy-static"`, and the example pubkey is `aaaa…aaaa` in one and `79be667e…81798` in the other. That second value is the secp256k1 generator point's x-coordinate; `nostrig-acl-signed-grants.example.json` uses it too, alongside `c6047f94…09ee5` (2G). So the repo demonstrates the same field with three different placeholder conventions across three files under two product names. Only `manifest-acl.example.json` is referenced by tooling (`scripts/validate-deployment.sh:24,42`).

**Correct shape.** One file per *mode*, under the current name: `config/manifest-acl.example.json` (which already carries no `mode`, i.e. the default) and `config/manifest-acl-signed-grants.example.json`. `nostrig-acl.example.json` adds nothing the first does not, beyond an explicit `"mode": "legacy-static"` that could be a commented line in the single example. Placeholder pubkeys should use one convention; the repeated-character form (`aaaa…`) already used by `manifest-acl.example.json` and by `scripts/validate-deployment.sh:19-20` is unmistakably not a real key, whereas a valid curve point invites someone to treat it as meaningful.

**Cost.** Cognitive load and a small correctness hazard. An operator choosing a starting point has three files and no signal which is current; two of them are named for a product that no longer exists in any binary, env var, or systemd unit. Generator-point placeholders are real, valid pubkeys, so a copy-paste produces a config that loads and grants a role to a key nobody controls.

### D-4 — One deprecation policy, three implementations, one warning

**Observed.** `internal/envutil/env.go:25-41` is the canonical mechanism: any `MANIFEST_X` lookup falls back to `NOSTRIG_X` and emits `warning: %s is deprecated; use %s instead` exactly once per key per process. It is generic — it covers every variable automatically. Two shell scripts re-implement it by hand for one variable each, reproducing the warning string verbatim: `scripts/validate-deployment.sh:31-35` for `*_PREFLIGHT_CONTAINER_READABILITY`, and `scripts/run-disposable-signet-acceptance.sh:9-16` for `*_ACCEPTANCE_RUN`. `docker-compose.yml:53` and `:57` implement it a third time as nested interpolation defaults — `${MANIFEST_SIGNER_CLIENT_SECRET_FILE:-${NOSTRIG_SIGNER_CLIENT_SECRET_FILE:-./secrets/...}}` — which resolves the fallback **silently**, with no deprecation warning at all. `docker-compose.yml:10-18` additionally lists six `MANIFEST_`/`NOSTRIG_` variable pairs to pass both names through.

**Correct shape.** `envutil.Lookup` is the single source and it is already generic. The shell copies exist because a script cannot call into Go — but neither script needs to: `run-disposable-signet-acceptance.sh` passes its value into a `go test` process (line 113) that reads it through `envutil` anyway, so the shell-side fallback is redundant work that fires a second warning. The compose nested-default chains are the ones that should change shape: passing only the canonical name through and letting the container's own `envutil` resolve the legacy one restores the warning and deletes the nesting. The `MANIFEST_`/`NOSTRIG_` pass-through pairs at lines 10-18 are legitimately needed (the variable must cross the container boundary before `envutil` can see it) — that part is not a finding.

**Cost.** Drift and silent behaviour. Three implementations of one policy means the deprecation can be removed in Go and keep working in YAML and shell. More concretely: the compose path is the *production* path, and it is the one that resolves a deprecated variable without telling anyone — so the deployments most in need of the migration warning are the ones that never see it.

### D-5 — The relay triple is written out five times

**Observed.** The disposable relay set is defined by `test/acceptance/compose.yaml:6,11,16` (`"17001:8080"`, `"17002:8080"`, `"17003:8080"`). The resulting URL list `ws://127.0.0.1:17001,ws://127.0.0.1:17002,ws://127.0.0.1:17003` is then written out by hand at `Makefile:447`, `scripts/run-bd-compat-live.sh:31`, `scripts/run-team-acceptance-live.sh:31`, and `scripts/run-disposable-signet-acceptance.sh:108`. The bare port numbers appear again in the readiness loops (`run-bd-compat-live.sh:75`, `run-team-acceptance-live.sh:73`) and a fourth time inside a `sed` table (`run-disposable-signet-acceptance.sh:94-99`). One port number therefore appears in six places, and the mapping from container port to host port exists in two independent encodings.

**Correct shape.** Compose already owns the mapping and can be asked for it: `docker compose -p "$project" -f "$compose_file" port relay-1 8080` returns the published `host:port` for a service, which is the mechanism for deriving rather than restating it. Failing that, a single `scripts/lib/relays.sh` defining `ACCEPTANCE_RELAY_PORTS` and `ACCEPTANCE_RELAYS`, sourced by the three scripts and read by the Makefile, collapses five statements into one. The `sed` table at `run-disposable-signet-acceptance.sh:94-99` disappears entirely under L-3's fix.

**Cost.** Drift and fragility. Changing a port to avoid a local conflict requires six coordinated edits, and the failure mode of missing one is a hang inside a live test rather than a clear error. It also blocks parallelism: the ports are fixed, so two live tiers cannot run concurrently on one machine even though both scripts carefully isolate their compose *project* (`-p "$project"`, line 25 in both) for exactly that reason — the isolation is defeated by the hardcoded host ports.

### D-6 — One variable, two defaults, and a collision between them

**Observed.** `test/acceptance/compose.yaml:31` publishes the Signet health port as `${SIGNET_HEALTH_HOST_PORT:-18080}`. `scripts/run-disposable-signet-acceptance.sh:8` sets `health_port=${SIGNET_HEALTH_HOST_PORT:-18081}` — a different default for the same variable — and then exports it (line 43) before `compose up` (line 45), so in practice the script's value wins and compose's default is dead. Independently, `Makefile:48` sets `WEB_E2E_RELAY_PORT ?= 18080`, which is compose's default for the Signet health port.

**Correct shape.** The default belongs in exactly one place. Compose's `${VAR:-default}` is the natural home since compose is what binds the port; the script should read `health_port=${SIGNET_HEALTH_HOST_PORT:-18080}` to match, or simply not default at all and let compose decide. For the collision, `Makefile:48` should move off 18080, or — better — `web-e2e-live` should publish on an ephemeral port and read it back with `docker port`, which also removes the fixed-name constraint noted in C-7.

**Cost.** Fragility with a confusing failure mode. Anyone who reads `compose.yaml` to learn where Signet's health endpoint lands learns the wrong number. And if the compose default is ever reached while a `web-e2e-live` relay is up, `docker compose up` fails with a port-in-use error from a file that has no visible relationship to the web test suite.

### D-7 — The agent skill is named for the old project

**Observed.** `skills/nostrig-agent/SKILL.md:2` declares `name: nostrig-agent` and the directory carries the same name, while line 11 titles the document "# Manifest Agent Workflow", line 3's description says "Execute authoritative fleet tasks through Manifest", and every command and variable in the body is `manifest`/`MANIFEST_*`. Line 19 explicitly frames `NOSTRIG_*` as "deprecated fallbacks".

**Correct shape.** Rename the directory and the `name:` field to `manifest-agent`. The frontmatter `name` is how the skill is addressed, so this is a one-line change plus a directory move; nothing in the repo references the string `nostrig-agent` outside the file itself (verified by grep over tracked files).

**Cost.** Cognitive load, aimed squarely at agents. This is the document that tells an agent which names are canonical, and its own identifier is the deprecated one — the single most confusing place for this particular inconsistency to survive.

### C-1 — Thirteen zero-byte goldens, next to a declarative "empty" the harness already supports

**Observed.** `test/compat/beads/golden/` contains 13 files of size zero: ten `.stderr` files under `live-relay-roundtrip/` and three under `live-relay-restart/`. The harness has a first-class way to express this: `CompareGolden` checks `expectation.Empty` before touching the filesystem (`test/compat/beads/golden.go:97-102`), and `UpdateGolden` refuses to write a file for it, with the comment "There is no file to refresh; an empty expectation is declared in the manifest" (`golden.go:123-129`). The mechanism is in active use — `"empty": true` appears in `live-relay-readback.json:26,47,61`, `process-stub-matrix.json:21,52`, `formula-molecule.json:30,67,110,147,179`, and others. The two `live-relay-*` scenarios simply did not use it.

**Correct shape.** Cited in the same package: replace the 13 golden references with `"empty": true`, exactly as `live-relay-readback.json:26` already does for the same kind of stream, and delete the files.

**Cost.** Cognitive load and a weaker assertion. Thirteen files exist whose entire content is their own absence; a reviewer must open each to learn it says nothing. The declarative form is also stricter in one respect that matters: `UpdateGolden` will *refuse* to absorb unexpected output into an `Empty` expectation ("fix the scenario, not the golden", `golden.go:127`), whereas a `-update` run against a zero-byte file will happily overwrite it with whatever appeared.

### C-2 — Refusal prose byte-compared as a contract

**Observed.** `test/compat/beads/golden/stub-matrix/` holds 12 files, each a single-line JSON object of ~300 bytes, e.g. `compact.stderr`: `{"schema":"manifest.bd.error.v1","command":"compact","error":{"code":"not_implemented","message":"compact is not implemented: the compatibility shell does not delete durable evidence","remediation":"close or archive tasks instead; signed history remains addressable","ambiguous":false,"request_event_id":""}}`. All twelve share the same schema, the same `code`, and the same empty `ambiguous`/`request_event_id`; they vary only in `command` and two prose strings. The assertion applied to them is `bytes.Equal(want, actual)` (`golden.go:114`). `process-stub-matrix/dolt-json.stderr` is **byte-identical** to `stub-matrix/dolt.stderr` (verified by checksum), and `process-stub-matrix/dolt-text.stderr` is the same message rendered as two `bd:` lines.

**Correct shape.** The refusal *contract* is `schema`, `command`, and `code` — those are what an integrator can depend on and what a compatibility gate should assert. A table-driven test over `{command, expected_code}` expresses that in a dozen lines and lets the prose change freely. The prose belongs where it is authored, in the refusal registry in `cmd/bd`, with at most one golden retained to pin the *envelope* shape (the `manifest.bd.error.v1` field set) — which is the property genuinely worth freezing.

**Cost.** Churn and false confidence. Rewording a `remediation` string to be more helpful currently fails the compatibility gate in CI, which trains contributors to run `-update` — and `-update` rewrites the expectation from whatever the code just emitted (`golden.go:122-129`), so what the corpus actually certifies is "the code still says what it said last time." The duplicated `dolt` golden means one message must be updated in two scenario directories or the two silently diverge.

### C-3 — A "readback" scenario that reads nothing back

**Observed.** `test/compat/beads/golden/live-relay-readback/` contains three files totalling 74 bytes: `create-source-workspace.stdout` is `workspace\tsource` (17 bytes), `sync-source.stdout` is `coverage\tcomplete` (18 bytes), and `source-list.stdout` is `id\tstatus\tpriority\tpinned\thooked\ttitle` (39 bytes) — a **bare header row with zero data rows**. The scenario is one of three live-relay scenarios and the only one whose name promises readback; the other two (`live-relay-roundtrip`, 43 files / 9.2 KB; `live-relay-restart`, 14 files / 1.9 KB) do carry populated listings.

**Correct shape.** Either the scenario should assert a populated listing — `live-relay-roundtrip/list-created.stdout` shows what that looks like in the same corpus — or, if the property under test is genuinely "a freshly synced empty workspace lists nothing," the scenario should say so in its name and the header-only golden should be paired with an assertion that a subsequent create *does* appear. As written, the strongest statement it makes is that the table header has not changed.

**Cost.** False confidence. The scenario runs in the nightly `compat-live` job (`ci.yml:99-123`), consumes a three-relay Docker stack, and would pass unchanged if relay readback were completely broken, because the only row it compares is the header.

### C-4 — Fifty-five of 165 goldens are duplicates of another golden

**Observed.** A content checksum across `test/compat/beads/golden/` (165 files, 608 KB) found 14 groups of byte-identical files covering 55 files. The largest: 13 empty `.stderr` files (C-1); 12 copies of `coverage\tcomplete` as `sync-*.stdout` across `live-relay-readback`, `live-relay-restart`, and `live-relay-roundtrip`; 4 identical `create-*.stdout`; 3 identical `claim*.stdout` spanning `agent-fleet` and `solo-lifecycle`; 3 identical `index-coordinator-*.stdout`; 3 identical export goldens shared between `interchange-roundtrip` and `process-smoke`; and 2 identical `show-text.stdout` shared between `process-smoke` and `solo-lifecycle`. A size histogram shows 38 of 165 files are 25 bytes or smaller.

**Correct shape.** Two mechanisms already exist in the harness and cover most of this. `expectation.Empty` handles the 13 empty files (C-1). For the rest, `Expectation.Golden` is resolved through `resolveCorpusPath(root, ...)` (`golden.go:103`) — a *path*, not a per-scenario convention — so nothing prevents several scenarios from pointing at one shared golden such as `golden/shared/sync-complete.stdout`. Twelve copies of an 18-byte constant is the clearest candidate.

**Cost.** Load, and a diluted signal. A third of the corpus is restatement; `-update` regenerates all of it, so a reviewer reading a refresh diff cannot easily tell a meaningful change from noise. The goldens shared across *scenarios* are the more interesting case: when `agent-fleet/claim-first.stdout`, `agent-fleet/claim-second.stdout`, and `solo-lifecycle/claim.stdout` are the same bytes, three scenarios are asserting one fact and the corpus count overstates coverage.

### C-5 — Busy-sleeping on the wall clock to get distinct timestamps

**Observed.** `test/acceptance/three_agent_live_test.go:147-156`:

```go
func (r *acceptanceCommandRunner) nextTime() time.Time {
	r.t.Helper()
	for {
		now := time.Now().UTC()
		if now.Unix() > r.lastTimestamp {
			r.lastTimestamp = now.Unix()
			return now
		}
		time.Sleep(50 * time.Millisecond)
	}
}
```

Its only caller is `run()` at line 163, which passes the result to `BuildContextVMCommand(method, r.serverPubkey, params, r.nextTime())` as the event's `created_at`. The test issues well over a dozen commands through `run()`, and the ceremony is structured as a linear sequence of steps. The requirement being satisfied is strict monotonicity at one-second resolution.

**Correct shape.** The value must be strictly increasing; it does not need to be the current wall clock. A counter satisfies the requirement with no sleeping: `r.lastTimestamp = max(time.Now().Unix(), r.lastTimestamp+1); return time.Unix(r.lastTimestamp, 0).UTC()`. This is a pure subtraction — the loop and the `time.Sleep` both disappear.

**Cost.** Fragility and wall-clock waste in a tier that already costs minutes. Every command issued within the same second as its predecessor blocks up to a full second; across a linear ceremony of a dozen-plus commands that is a large fraction of the test's runtime spent sleeping, inside a job with `timeout-minutes: 30` (`ci.yml:134`). It is also the one sleep here that is not a poll with a deadline — it has no upper bound and no failure path.

### C-6 — Five hand-rolled deadline-poll loops, five intervals, no shared helper

**Observed.** Five sites implement the same `for time.Now().Before(deadline) { probe; time.Sleep(interval) }` shape with five different intervals and five different failure messages: `test/acceptance/three_agent_live_test.go:503` (25 ms, polling a journal file for a phase), `:380` (200 ms, polling for a task revision), `:438` (200 ms, polling for quality state), `test/acceptance/live_test.go:147` (1 s, polling for signer reconnection), and `test/acceptance/team/live_test.go:68` (2 s, polling for a complete index refresh). There is no shared helper. Note the repo does **not** depend on testify, so `require.Eventually` is not available.

**Correct shape.** `internal/testsupport/liveacceptance` is the package for exactly this and already contains two context-aware waiters: `WaitRelay` / `WaitRelays` (`relay.go:50,87`) and `Service.WaitReady` (`service.go:88`). A `liveacceptance.Await(ctx, interval, func() (bool, error))` alongside them would absorb all five call sites and give one consistent timeout-diagnostic. Three of the five already live in packages that import `liveacceptance`.

**Cost.** Drift and poor diagnostics. Five copies means five chances for the deadline handling to be subtly different — and they already are: `three_agent_live_test.go:380` and `:438` fall out of the loop and return a stale value on timeout, while `live_test.go:144-146` calls `t.Fatalf`. A shared helper also makes the interval a tuning parameter rather than a magic number chosen five times.

### C-7 — Fixed sleeps standing in for readiness

**Observed.** `Makefile:577-581`: `web-e2e-live` starts a relay container and then `@sleep 4` before running Playwright. Nothing probes the relay. `scripts/run-disposable-signet-acceptance.sh:65-67`: after a genuine health poll (lines 47-54), the script does a naked `sleep 11` with the comment "Signet intentionally ignores management events during its ten-second post-start replay-safety window. Provision only after that boundary."

**Correct shape.** For the Makefile: the repo has three better readiness idioms already, in ascending order of strength — the `nc -z` deadline loop at `scripts/run-bd-compat-live.sh:75-81`, the `curl --retry-connrefused` pattern at `deploy/systemd/manifest-serve@.service:22`, and `liveacceptance.WaitRelays` (`internal/testsupport/liveacceptance/relay.go:87`), which proves the relay actually accepts a signed publication rather than merely accepting a TCP connection. Any of the three is correct; `sleep 4` is not. For the `sleep 11`: the condition is "Signet has left its replay window," and the observable form is "a provision call is no longer ignored" — retrying `signetctl provision` (line 69-76) against a deadline tests the actual condition. The health endpoint at line 47 is already polled and is the natural place to expose the boundary if Signet reports it.

**Cost.** Fragility and false confidence. A fixed 4-second wait is simultaneously too long on a fast machine and too short on a loaded CI runner, and when it is too short the failure surfaces as an opaque Playwright error rather than "the relay never came up." The `sleep 11` is worse in kind: it hardcodes an external dependency's internal timing constant, so if Signet changes that window to twelve seconds this test begins failing intermittently with no indication why, and the only record of the coupling is a code comment.

### L-1 — The beads/session block exists four times

**Observed.** `CLAUDE.md` in this repo is **byte-identical** to `/Users/bizarro/Documents/Projects/CLAUDE.md` (both md5 `ed4d5cdde962d2042023dfed31da96f2`). Both are loaded into every agent session in this directory, so the same ~2 KB of instructions is presented twice verbatim. `AGENTS.md:39-84` carries the same content again, but inside a tool-managed region: `<!-- BEGIN BEADS INTEGRATION v:1 profile:minimal hash:ca08a54f -->` … `<!-- END BEADS INTEGRATION -->`. And `AGENTS.md:3-13` restates the "Quick Reference" command list a fourth time, hand-written, immediately above the managed block that contains it. Both `CLAUDE.md` copies also retain unfilled template sections: "## Build & Test — _Add your build and test commands here_" followed by `# npm install` / `# npm test`, plus "_Add a brief overview of your project architecture_" and "_Add your project-specific conventions here_".

**Correct shape.** The single managed block is `AGENTS.md:39-84` — it is versioned (`v:1`), profiled (`profile:minimal`), and content-hashed (`hash:ca08a54f`), i.e. explicitly designed to be regenerated by `bd` rather than hand-edited. Everything else is a copy: `AGENTS.md:3-13` should be deleted as a subset of the block below it, and the repo `CLAUDE.md` should be reduced to a pointer at `AGENTS.md` (or a symlink), removing both the duplication with `AGENTS.md` and the byte-identity with the parent file.

**Cost.** Cognitive load aimed at every agent session, and a live misinstruction. The `npm install` / `npm test` placeholder is the concrete harm: this is a Go repo with a 637-line Makefile whose real entry point is `make check` (`Makefile:531`), and the agent-facing build documentation suggests npm. The four-way duplication compounds it — `bd` can regenerate the hash-stamped block at will, and the three hand-copies will not follow, leaving an agent to reconcile instructions that no longer agree.

### L-2 — Tool-managed generated files committed to a shared repo

**Observed.** `.claude/commands/` holds six tracked files totalling 847 lines, every one carrying `repoprompt_managed: true` and `repoprompt_skills_version: 6` in its frontmatter. Their content is generic RepoPrompt CLI workflow instruction (build, investigate, oracle-export, refactor, reminder, review); none references this project. `.claude/settings.json` is tracked and contains `{"hooks": {}}` — a configuration that configures nothing.

**Correct shape.** These are regenerated by their owning tool, as the `repoprompt_managed` flag and version number state. Their home is user scope (`~/.claude/commands/`), where one copy serves every repo and the tool can bump them from version 6 to 7 without a commit. If a project-scoped copy is wanted, `.claude/commands/` belongs in `.gitignore` alongside the other local-tooling entries already there (`.idea/`, `.vscode/`, `.claude` is already in `.dockerignore:3`). `.claude/settings.json` should simply be deleted.

**Cost.** Churn and load. 847 lines of generated content sit in the shared history, will produce a diff on every tool upgrade, and instruct every contributor to use a specific commercial CLI regardless of whether they have it. The empty settings file is pure noise that implies configuration exists.

### L-3 — Log scraping for an identity, and a six-expression URL translation table

**Observed.** `scripts/run-disposable-signet-acceptance.sh:58-59` obtains the bunker's public key — a 64-hex identity the rest of the run depends on — by piping container logs through `sed -n 's/.*p-tag=\([0-9a-f][0-9a-f]*\)).*/\1/p' | tail -n 1`, i.e. by pattern-matching a log line's prose for a `p-tag=…)` fragment, then validating the length at lines 60-63. Lines 93-99 then rewrite the returned bunker URL with six `sed` expressions mapping `relay-1|2|3:8080` to `127.0.0.1:1700{1,2,3}` — in both plain and percent-encoded (`ws%3A%2F%2Frelay-1%3A8080`) forms, because the hostname appears inside a URL query parameter.

**Correct shape.** Both disappear. For the identity: `signetctl` is already available and already invoked inside the container twice (lines 69-76 `provision`, 86-91 `set-policy`), and the script already parses its structured output with `jq` (line 80). The pubkey should come from a `signetctl` query or the `/health` endpoint already being polled at line 47 — a value the tool reports, not a value recovered from its logging. For the URL: the rewrite exists only because the Go test runs on the host network (`docker run --network host`, line 116) while the bunker URL names compose-internal hostnames. Attaching that container to the compose network instead (`--network nostrig-acceptance_default`, or `docker compose run`) makes `ws://relay-1:8080` resolve natively and deletes all six expressions plus the 17001-17003 coupling in D-5.

**Cost.** Fragility and security surface. Log formats are not an interface; a change to Signet's startup logging — adding a field, dropping the parenthesis, emitting the line twice — breaks the run, and the `tail -n 1` means a restart mid-run silently selects a different key. The URL table is worse in maintenance terms: it must be kept consistent across two encodings and three hostnames, and a missed variant produces a test that connects to nothing and times out rather than failing clearly. The host-network workaround also forces the Docker socket mount at line 117.

### L-4 — A regex extracting a field from a JSON file

**Observed.** `Makefile:628-629` recovers the image digest from BuildKit's `--metadata-file` output with `grep -Eo '"containerimage.digest"[[:space:]]*:[[:space:]]*"sha256:[0-9a-f]{64}"' $(IMAGE_METADATA) | head -n 1 | cut -d '"' -f 4`. The input is JSON.

**Correct shape.** `jq -r '."containerimage.digest"' $(IMAGE_METADATA)`. `jq` is already a hard dependency of the deployment path — `scripts/validate-deployment.sh:8` does `command -v jq >/dev/null` and lines 10-16 and 79-80 use it — so this introduces nothing new. Alternatively `docker buildx imagetools inspect` reports the digest directly.

**Cost.** Fragility, though bounded. The guard at line 630 (`@test -s $(IMAGE_DIGEST)`) means a schema change fails loudly rather than producing a wrong digest, which is the right failure. What remains is the load: a reader must decode a regex to learn that the target reads one JSON field, and the regex hardcodes assumptions about whitespace and key ordering that the format does not guarantee.

### L-5 — A CI comment with no job under it

**Observed.** `.github/workflows/ci.yml:175-181` is a seven-line comment block headed "The relay-only web client" that describes the `web` job ("This job is now live-tier + artifact: `web-e2e-live` certifies the wire path…"). It is immediately followed at line 183 by a different comment block describing the TypeScript SDK, and then by `sdk-ts:` at line 192. The `web:` job it describes is at line 220 and carries no comment of its own. The orphaned block also cites a beads issue id, `(nostrig-umte)`, as its justification — the same id appears at `Makefile:539`, where the reasoning is written out in full.

**Correct shape.** Move the block to sit directly above `web:` at line 220, or delete it — the substantive version of the same argument already exists at `Makefile:535-545`, which explains the fold-into-`check` decision and its cause at length.

**Cost.** Cognitive load and active misdirection. A reader scanning the file attributes the web-client commentary to the `sdk-ts` job that follows it. Narrative comments that document a job's *history* rather than its behaviour are the ones most likely to end up detached like this when jobs are reordered.

### L-6 — An untracked, unregistered patch in the patch directory

**Observed.** `docs/designs/gonostr-blossom-test-decoupling.patch` (237 lines, patching `nipb0/blossom/blossom_test.go`) is the repository's **only** untracked file (`git status --short` reports exactly one `??` entry). It is absent from the `PATCHES` array in `scripts/verify-nostr-fork.sh:13-26`, which registers the other twelve, and a grep across the tree finds no reference to it from any script, Makefile target, or document.

**Correct shape.** Deletion, or registration. If the change is live in `third_party/`, it belongs in the `PATCHES` array at `verify-nostr-fork.sh:13-26` and committed — that array is the registry and its entries are checked for existence at lines 29-31. If it is not live, it is a leftover from a session and should be removed. There is no third state in which a patch file in this directory is meaningful.

**Cost.** Confusion, and evidence that S-1's cost is real. A reader finds thirteen patches in one directory with no way to tell that one of them is inert. Because the fork integrity gate runs nowhere, nothing has objected in the time this file has sat here — and if the patch *is* applied to the fork, the fork currently contains an unregistered modification that the gate would reject.

### L-7 — A patch series stored as documentation, ordered by a shell array

**Observed.** Twelve `.patch` files live in `docs/designs/` alongside 80-odd design documents. They are build inputs, not documents: `scripts/verify-nostr-fork.sh:56-59` applies them in sequence with `patch -p1` to reconstruct the expected fork. Their **order is significant** (several patch the same files — four touch `khatru/blossom/authorization.go`, three touch `handlers.go`) and that order exists only as the literal ordering of a bash array at `verify-nostr-fork.sh:13-26`. `verify-nostr-fork.sh:8` directs readers to `third_party/README.md` for "why each patch exists and its tracking issue" — a third location, separate from both the patches and the order.

**Correct shape.** "Needs review" on the directory move, since relocating twelve files touches the script, `third_party/README.md`, and the two design documents that cite patch paths (`gonostr-subscription-race.md:114,214,248` and `nip44-extended-length-branch.md:85`) — larger than what exists. The smaller correct change is available now: the ordering is a quilt-style series, and a `series` file listing the twelve names in order — read by the script instead of a hardcoded array — puts the order next to the patches and makes adding one a single-file edit.

**Cost.** Cognitive load and a fragile invariant. Patch order is a real correctness property encoded incidentally in shell syntax, with no comment marking it as ordered; an alphabetical "tidy-up" of that array would break the reconstruction. Storing build inputs under `docs/` also means routine documentation operations (moving, renaming, linting) can break the fork gate.

### L-8 — Digest pinning dropped and a toolchain fetched mid-test

**Observed.** `scripts/run-disposable-signet-acceptance.sh:116-123` runs the acceptance suite inside `golang:1.25.12-alpine3.24` — by tag, with no digest — and the container's first act is `apk add --no-cache docker-cli-compose gcc musl-dev` over the network, followed by `go test`. `Dockerfile:3` pins the identical base image by digest: `golang:1.25.12-alpine3.24@sha256:56961d79ea8129efddcc0b8643fd8a5416b4e6228cfd477e3fd61deb2672c587`.

**Correct shape.** Reuse the pin that already exists at `Dockerfile:3`. For the packages, the repo's own pattern is a build stage that installs them once — the same Dockerfile demonstrates it at lines 34-37 — so a small harness image, or a `--target` stage in the existing Dockerfile, replaces the runtime `apk add`.

**Cost.** Non-hermeticity and drift. The rest of the repo pins rigorously — base images by digest (`Dockerfile:1,3,34`), actions by SHA (`ci.yml` throughout), the SBOM generator by digest (`Makefile:58`), `--frozen-lockfile` for both pnpm projects (`Makefile:600`, `ci.yml:212-215`). This one path opts out of all of it and additionally requires Alpine's package mirrors to be reachable for the test to start, so the harness can fail for reasons unrelated to what it certifies.

### L-9 — Two `EXIT` traps; the first is silently discarded

**Observed.** `scripts/verify-nostr-fork.sh:44` installs `trap 'rm -rf "$scratch"' EXIT` inside the conditional that fetches the pristine module, and line 52 installs `trap 'rm -rf "$work"' EXIT` unconditionally. The second call **replaces** the first — bash keeps one handler per signal — so `$scratch` is never removed when the fetch path is taken.

**Correct shape.** One handler covering both: `cleanup() { rm -rf "${scratch:-}" "${work:-}"; }; trap cleanup EXIT`, declared once before either directory is created. The two live scripts already use the single-`teardown`-function form (`run-bd-compat-live.sh:58-67`, `run-team-acceptance-live.sh:57-64`).

**Cost.** Minor, and only on the cold-cache path: a `mktemp -d` containing a throwaway Go module leaks per run. Listed because it is the exact failure mode that "each script hand-rolls its own cleanup" produces (S-5), rather than for its own impact.

### X-1 — `.PHONY` as a 600-character line, declared twice, incomplete

**Observed.** `Makefile:60` is a single `.PHONY` line naming 48 targets. `Makefile:356` adds a second `.PHONY: acceptance-team-live` three hundred lines later. `acceptance-postgres` (defined at `Makefile:506` and a member of `check` at line 531) appears in neither.

**Correct shape.** A `.PHONY:` line beside each target definition — the pattern `Makefile:356` already uses — so adding a target cannot forget it, or a single generated `.PHONY: $(PHONY)` accumulated with `PHONY += name` at each definition.

**Cost.** Cosmetic. A real file named `acceptance-postgres` would shadow the target, which is unlikely; the practical cost is that the 48-name line is unreviewable in a diff and the split declaration makes the omission invisible.

---

## Top 5

1. **S-1 — The vendored-fork integrity gate runs nowhere.** `scripts/verify-nostr-fork.sh` is the only thing that proves `third_party/fiatjaf.com/nostr` is upstream plus twelve known patches — including a NIP-44 cryptographic padding patch — and it is absent from `check` (`Makefile:531`), `test-full` (`Makefile:533`), and all of `ci.yml`. Its stated reason for exclusion (may need the network) is already handled by its own module-cache check at `verify-nostr-fork.sh:41-47`, and CI already has network and a warm Go cache. L-6 is this cost already materialising: an unregistered patch sits in the patch directory right now and nothing has objected.

2. **S-3 — The image that is scanned is not the image that is published.** `ci.yml:284-293` builds an OCI archive via `make release-image` and gates it on Trivy; `ci.yml:330-346` then rebuilds the image from scratch with `docker/build-push-action` under different flags, pushes *that*, and discards the scanned artifact. Combined with `make image` (`Makefile:613`) there are three build paths for one output. The fix is already half-built: `release-image` records the immutable digest at `Makefile:628-631`, so `publish` should push the artifact `image` already produced and certified.

3. **L-1 — The agent instruction block exists four times, and one copy is wrong.** The repo's `CLAUDE.md` is byte-identical to the parent `Projects/CLAUDE.md` (both md5 `ed4d5cdd…`), so agents read it twice; `AGENTS.md:39-84` holds the same content inside a hash-stamped tool-managed region; and `AGENTS.md:3-13` restates it a fourth time by hand. Both `CLAUDE.md` copies tell agents the build commands are `npm install` / `npm test` in a Go repo whose real gate is `make check`. The single managed block `<!-- BEGIN BEADS INTEGRATION v:1 profile:minimal hash:ca08a54f -->` is the one source; the other three are copies that `bd` cannot update.

4. **S-4 + S-5 — Copy-paste at the deployment and harness layer, already drifted.** `nostrig-serve@.service` duplicates 43 of 44 lines of `manifest-serve@.service`, including all fourteen hardening directives, when systemd `Alias=` plus the existing binary symlink (`Dockerfile:41`) and `envutil.Lookup` (`env.go:25-41`) already deliver the compatibility. `run-bd-compat-live.sh` and `run-team-acceptance-live.sh` duplicate ~90% of each other and have measurably diverged: only the team script asserts "a skip is not a pass" (`run-team-acceptance-live.sh:94-98`), while the compat script's own header makes that exact argument and omits the check — so it can currently report PASS on a run that certified nothing.

5. **C-1 + C-2 + C-3 — The compat corpus largely ratifies its own output.** Thirteen goldens are zero-byte files in a harness whose `golden.go:97-102` already provides a declarative `"empty": true` used by ten other scenarios; twelve `stub-matrix` goldens byte-compare ~300 bytes of refusal *prose* whose only load-bearing fields are `schema`, `command`, and `code`; `live-relay-readback` spends a three-relay Docker stack in the nightly job to compare 74 bytes, one file of which is a table header with no rows. Fifty-five of the 165 goldens are byte-identical to another golden. Because the assertion is `bytes.Equal` (`golden.go:114`) and `-update` rewrites from observed output, what a prose change trains contributors to do is regenerate — after which the corpus certifies that the code still says what it said last time.
