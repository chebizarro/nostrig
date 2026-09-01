# `bd` binary name review

status: pending
reviewer: TBD
decided_on: TBD

The three fields above are machine-checkable. `scripts/validate-bd-name-release.sh`
reads them and blocks release packaging while `status` is anything other than
`approved`. An `approved` status additionally requires a named reviewer and a
decision date, because an approval without attribution is not an approval.

## What is unresolved

Manifest builds a compatibility shell whose binary is named `bd`, matching the
Beads command that existing agent workflows invoke. Compiling and shipping that
binary are different questions:

- Whether "bd" is a protected mark of the Beads project or any third party.
- Whether distributing a differently-implemented binary under that name is
  permissible, and under what attribution.
- Whether package registries, marketplaces, or distribution channels have their
  own naming rules that this would violate.
- Whether an alternative name, or an opt-in alias installed by the operator
  rather than shipped by us, is the safer default.

None of these are engineering questions and none are answered by the code
passing its tests.

## What is decided

- The source tree contains `cmd/bd` and it is built and tested normally.
- `make build`, `make install`, `make check`, `make test-binaries`, and CI all
  build the binary. Local engineering use is not gated.
- `make release-image` and any release-artifact workflow depend on
  `bd-name-review-gate` and therefore fail while this document says `pending`.
- The gate fails closed: a missing document, a missing `status:` line, or an
  unrecognized status all block release.

## What changing this document means

Editing `status:` to `approved` asserts that the naming question has been
resolved by someone accountable for it. It is not a build fix and should not be
done to unblock a pipeline. If release is urgent and review is not complete, the
correct move is to ship `manifest` only and leave `bd` unreleased.

## Related

- `docs/designs/bd-compatibility-contract.md` — the frozen compatibility contract.
- `scripts/validate-bd-name-release.sh` — the gate implementation.
- `Makefile` — `bd-name-review-gate`, `release-image`.
