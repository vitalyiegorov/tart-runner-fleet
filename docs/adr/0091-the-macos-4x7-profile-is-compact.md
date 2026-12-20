# ADR 0091: The macOS 4x7 profile is `compact`

## Status

Accepted. Amends the profile vocabulary of
[ADR 0032](0032-resource-explicit-runner-labels.md) and the recipe in
[`BASE_IMAGE.md`](../BASE_IMAGE.md). Changes no admission rule: the scheduler reads
the configured vector, never a name. Amended 2026-12-20: writes use `compact`.

## Context

`rnw-community/mobile-ci` v5 removes Maestro. The profile named `maestro` stays: it
is the 4 vCPU / 7 GiB macOS shape, and iOS builds and the native Swift lane still run
on it. Its name now describes a tool nothing uses.

The name lives in places with different costs to change:

- the Go field and the on-disk key `macosBurst.maestro`, which every node's file
  carries and every release decodes with `DisallowUnknownFields`;
- the `fleet.v1` policy key, whose field names the contract preserves and whose bytes
  the policy digest covers;
- macmini's live profile ID `maestro`, which instance names and durable rows carry;
- the runner label `macos-maestro` and scale-set names such as `trf-sudoku-maestro`,
  which are live GitHub objects.

## Decision

1. The profile is `compact`, beside `builder`. The Go field is `MacOS.Compact`.
2. **On disk, a release reads both `compact` and `maestro` and writes `maestro`.** A
   file naming both fails closed. `scale-sets provision --write` re-encodes a live
   file, and a rollback target would refuse `compact`, so writes keep the old key until
   no release in rollback reach refuses the new one. A later change then flips the
   writer and drops the old key.
3. **The `fleet.v1` policy key stays `maestro`.** The contract outranks the rename, and
   a changed key would move every node's policy digest.
4. Consumers route on `trf-macos-arm64-4x7`, the canonical label of ADR 0032. No new
   alias is introduced. `macos-maestro` stays an alias until no consumer uses it.
5. New images carry no Maestro, and the `maestro-cli` capability leaves the
   documentation and example configuration.

## What this does not do

No live state changes. Node files, scale-set labels and names, and macmini's profile ID
are operational steps with their own plan, rollback and approval. Adding a label to a
live set may need `fleet scale-sets recreate` (issue #135), which loses the jobs assigned
to that set. No image is built or promoted. Authority limits are unchanged.

## Consequences

Until those operational steps run, `maestro` survives in node files, the fleet.v1 key,
macmini's profile ID, scale-set names and simulation fixtures. In those fixtures it is
an opaque test ID; earlier ADRs keep it as history.

## Amendment 2026-12-20: writes use `compact`

Decision 2's condition now holds on every running node. The dual read shipped in
v0.1.855. Read-only inspection on 2026-12-20 found that macmini keeps releases
1007, 1016 and 1025, and that macbook, ubuntu-vitalii and omarchy keep 1016, 1023
and 1025. Each of those releases reads `compact`. So `Encode` writes
`macosBurst.compact` and omits `maestro`. A file still on `maestro` moves to the new
key on its first guarded write (`scale-sets provision --write`,
`scale-sets recreate`) and reads back as the same profile. Before this, such a write
silently reverted an operator's hand rename to the old key. The repository's example
files spell `compact` too.

One installation does not meet the condition. macstudio's daemon has been stopped
since 2026-11-03 on v0.1.838, and it keeps only 823, 836 and 838, all of which refuse
`compact`. Nothing writes its file while it is stopped. If it returns, it updates
before any guarded write. A rollback to 838 after such a write fails closed at
decode. It does not misroute work.

The `maestro` read stays until no node file carries the old key and no release
in any node's rollback reach still writes it (migration step 7.1). The fleet.v1 key
does not change. The ordered live-state plan, with a rollback for each step, is
[`COMPACT_PROFILE_MIGRATION.md`](../COMPACT_PROFILE_MIGRATION.md). It changes no live
state by itself. Authority limits are unchanged.

## Amendment 2026-12-20b: macstudio leaves the fleet

The owner decided that macstudio is no longer a fleet node. It now serves the
simlock simulator farm. Its node file `config/nodes/mac-studio.json` is removed.
A read-only `fleet scale-sets audit` from macmini on 2026-12-20 lists every set
registered at the seven scopes the two Macs shared. None of them is a
`trf-*-maestro-studio` set, so nothing remains on GitHub to retire. Its stopped
v0.1.838 install is left untouched and never restarted. It therefore no longer
weakens the writer flip above: no node that runs keeps a release that refuses
`compact`.

The owner also decided:

- **Profile ID and scale-set names stay.** Steps 5 and 6 of the migration plan
  are dropped. Consumers route on labels, and each step carried a job-loss or
  durable-state risk for a cosmetic gain.
- **`trf-fleet-maestro` and `trf-hotel-maestro` are retired.** Neither repository
  has a workflow that asks for a macOS label (checked 2026-12-20), and both sets
  read zero assigned jobs and zero runners. They leave macmini's file in the same
  idle window as step 1. hotel-repo carries no other set on macmini, so the scope
  goes too. Deleting the GitHub objects is out of reach: `scale-sets retire`
  reaches only a scope's former configUrl (ADR 0090), and these sets sit at a URL
  sibling nodes still serve. The unbound sets stay registered and attract nothing,
  because nothing asks for their labels.
