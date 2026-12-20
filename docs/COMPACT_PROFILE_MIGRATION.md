# Retiring the Maestro name from live state

[ADR 0091](adr/0091-the-macos-4x7-profile-is-compact.md) renamed the macOS
4 vCPU / 7 GiB profile `compact` in code. This is the operational plan for the
live state the code change did not touch: node files, scale-set labels and names,
and macmini's profile ID. **Every step needs the owner's approval. None has been
executed.** Each step leaves the fleet routing, so the plan can stop after any of
them.

## State on 2026-12-20 (read-only inspection)

| Node | Daemon | Releases on disk | `macosBurst` key | 4x7 profile ID | 4x7 scale sets |
| --- | --- | --- | --- | --- | --- |
| macmini | v0.1.1025, authority | 1007, 1016, 1025 | `maestro` | `maestro` | `trf-{fleet,knee,hotel,sudoku,budgie,rnw,pony}-maestro` |
| macstudio | **stopped since 2026-11-03** (no socket, no launchd job) | 823, 836, 838 | `maestro` | `macos-4x7` | `trf-*-maestro-studio` (7) |
| macbook | v0.1.1025, macOS disabled | 1016, 1023, 1025 | `maestro` | `maestro` (unused) | none |
| ubuntu-vitalii, omarchy | v0.1.1025, Linux only | 1016, 1023, 1025 | `maestro` (empty) | none | none |

Every 4x7 set on macmini configures the labels
`self-hosted, macOS, ARM64, macos-maestro`. Only `trf-pony-maestro` also
configures `trf-macos-arm64-4x7`. `scale-sets provision --reconcile-drift`, run
without `--apply`, plans `update` for the other six: their GitHub objects differ
from what the file derives. The likely difference, not yet confirmed, is that
GitHub lacks the canonical `trf-macos-arm64-4x7` (issue #135).

Consumers:

| Repository | Asks for | Where |
| --- | --- | --- |
| `vitalyiegorov/suuudokuuu` | `["self-hosted","macOS","ARM64","macos-maestro"]` | `mobile-e2e`, `native-dev-release`, `native-publish`, `seed-native-cache`, `store-media`, `store-screenshots` |
| `budgie-at/budgie` | same | `ios-e2e-ai-build`, `ios-native-cache`, `media-smoke`, `native-dev-build`, `native-publish`, `pr`, `store-screenshots` |
| `rnw-community/rnw-community` | same | `docs-media`, `ios-e2e`, `ios-native` (`runs-on`), `pr` |
| `vitalyiegorov/pony-labirinth` | `trf-macos-arm64-4x7`; the scene suite also names the set `trf-pony-maestro` | `ios`, `native-e2e`, `ts`, store workflows (leaving macOS VMs) |
| `rnw-community/mobile-ci` | `swift-ios` defaults to `["self-hosted","trf-macos-arm64-4x7"]` | callers override the rest |

## Rules for every step

- Capture `fleet status`, `fleet queues` and `fleet instances` (`--output json`)
  before and after, and copy `fleet.json` to `fleet.json.bak-compact-<UTC time>`.
- Run `fleet config validate --mode authority` on an edited file before restarting.
- A step that recreates or deletes a scale set loses the jobs assigned to it. Do
  it per set, only while `fleet queues` shows that set with nothing assigned or
  busy and `fleet instances` shows no instance for it.
- Never edit macstudio's file while it runs v0.1.838: that release refuses the
  `compact` key and no release it keeps reads it.

## Step 1: every macmini 4x7 set advertises `trf-macos-arm64-4x7`

Plan with `scale-sets provision --reconcile-drift` and confirm the only drift is
the canonical label. If the plan shows anything else, stop. Apply in place with
`--reconcile-drift --apply --write --confirm provision-scale-sets`. If GitHub keeps
the old labels and reports the write uncertain (#135), use `scale-sets recreate`
on one quiet set at a time and restart the daemon after each.

This is the first guarded write. On a release with ADR 0091's 2026-12-20 amendment,
it also moves the file to the `compact` key. Step 4 is then already done for macmini.

Done when the plan reports `reuse` for all seven sets.
**Rollback:** nothing routes differently, because `macos-maestro` is still
advertised. Restore the backup file if the write is wrong. A recreated set cannot be
un-recreated, but it keeps its name and holds a superset of its labels.

## Step 2: consumers ask for `["self-hosted","trf-macos-arm64-4x7"]`

Open one PR per repository, in this order: rnw-community, suuudokuuu, budgie. Each
PR replaces `["self-hosted","macOS","ARM64","macos-maestro"]`, and rnw-community's
`ios-native` `runs-on`. Merge a PR only once step 1 holds for that repository's
scope set. Otherwise the job matches no set and waits on GitHub. pony-labirinth
already uses the label. Its `trf-pony-maestro` name pin goes with its move off
macOS VMs.

Done when a macOS job from each repository runs on the scope's 4x7 set and
`fleet queues` shows no unmatched demand. **Rollback:** revert the PR. The old
alias still routes.

## Step 3: retire the `macos-maestro` alias

Wait until no job queued or run in the last 7 days across the seven scopes names
`macos-maestro`. Then remove it from `macosBurst.compact.aliases` and from every
4x7 set's `labels` in macmini's file, validate, and reconcile as in step 1,
recreating quiet sets where GitHub keeps the labels. A repository PR then removes
the alias from `config/nodes/*.json` and `config/fleet.example.json`, and from the
README and USAGE tables.

**Rollback:** put the alias back and reconcile again. A job that names the alias in
the meantime waits on GitHub. It is not lost.

## Step 4: every node file spells `compact`

On a node whose first guarded write has not already moved its file, rename
`macosBurst.maestro` to `macosBurst.compact` by hand. That means macbook,
ubuntu-vitalii and omarchy, plus macmini if step 1 did not write. Validate the
file. The policy digest does not move, because the fleet.v1 key stays `maestro`,
so a restart is needed only to load the file. Precondition: every release in that
node's `releases/` is v0.1.855 or later. macstudio does not meet it (see
[Open decisions](#open-decisions)).

**Rollback:** restore the backup. Any release from v0.1.855 on reads either key.

## Step 5 (optional): macmini's profile ID `maestro` becomes `macos-4x7`

The ID appears in instance names (`trf-maestro-<hash>`), in durable instance and
operation rows, in every 4x7 set's `profile`, and in the published policy. No test
today proves that a restart is safe with a renamed ID while rows still carry the old
one. Do not take this step until a repository PR adds that proof, in the
deterministic simulation where it can. Then take it only with the node drained of
4x7 instances. The ID is invisible to consumers, so skipping this step costs only
the name.

**Rollback:** restore the backup while the node is still drained.

## Step 6 (optional): scale-set names

GitHub scale-set names cannot be renamed. A new name is a new set beside the old
one, then a hand deletion of the old one: there is no `fleet scale-sets retire`.
Each deletion loses whatever is assigned to that set. The names are visible only to
a consumer that pins one, which today is only pony's `trf-pony-maestro`, and that
pin is going away. Skip this step unless the owner wants the names changed.

**Rollback:** keep the old set until the new one has served the scope. Once the old
set is deleted, the step is irreversible.

## Step 7: code follow-ups, each its own PR

1. Once no node file carries `macosBurst.maestro`, drop the `maestro` read. A file
   that still names it then fails closed at decode.
2. After step 3, remove `macos-maestro` from the repository's files and docs.
3. The fleet.v1 `policy.macosBurst.maestro` key stays until a `fleet.v2`.

## Open decisions

- **macstudio.** Its daemon has been stopped since 2026-11-03 on a release that
  refuses `compact`. If it returns to the fleet, it must update before any guarded
  write and before its file is renamed. If it has left the fleet, its seven
  `trf-*-maestro-studio` GitHub sets and its node file are inventory to retire.
- **Steps 5 and 6.** Both are cosmetic, and each carries a job-loss or durable-state
  risk that steps 1 to 4 do not.
