# Retiring the Maestro name from live state

[ADR 0091](adr/0091-the-macos-4x7-profile-is-compact.md) renamed the macOS
4 vCPU / 7 GiB profile `compact` in code. This is the operational plan for the
live state the code change did not touch: node files, scale-set labels and names,
and macmini's profile ID. **Every step needs the owner's approval.** On 2026-12-20
the owner approved step 1, dropped steps 5 and 6, and retired macstudio and two
idle sets (see [Decisions](#decisions-2026-12-20)). No step had run when this was
written. Each step leaves the fleet routing, so the plan can stop after any of
them.

## State on 2026-12-20 (read-only inspection)

| Node | Daemon | Releases on disk | `macosBurst` key | 4x7 profile ID | 4x7 scale sets |
| --- | --- | --- | --- | --- | --- |
| macmini | v0.1.1025, authority | 1007, 1016, 1025 | `maestro` | `maestro` | `trf-{fleet,knee,hotel,sudoku,budgie,rnw,pony}-maestro` |
| macstudio | **left the fleet**; stopped since 2026-11-03 | 823, 836, 838 | `maestro` | `macos-4x7` | none on GitHub |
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
- A step that recreates a scale set or drops one from the file needs fresh
  evidence for that exact id, read with the file that still carries the set's
  scope: the audit opens only the scopes its file names, so a dropped scope's sets
  have no row at all. `fleet scale-sets audit --config PATH --output json` reads
  zero `assigned`, `running`, `busy` and `registered` for it. The `scopes` row
  of `fleet queues --output json` for that `scaleSetId` reads zero `jobs`.
  `fleet instances` reads no instance of the 4x7 profile at all, because instances
  are counted per profile, not per set. Missing, unavailable (exit 4) or degraded
  (exit 5) evidence stops the step. Act on one set at a time.
- The counters are a snapshot, and `scale-sets recreate` does not reread them
  before it deletes. A stopped listener does not stop GitHub either: it can
  still queue a job against the old set and count it as assigned with nobody
  acquiring it (ADR 0056), and deleting the set loses that job. So quiesce the
  work first, in a quiet period. With the daemon still running, use `gh
  workflow disable` on every workflow in the scope's repositories that has a
  job the set can take: one whose `runs-on` labels are all labels the set
  advertises, including labels that come from a matrix, an input or a reusable
  workflow's default (for example callers of `rnw-community/mobile-ci`'s
  `swift-ios`). Disable the caller: disabling a reusable workflow does not stop
  its callers. Events that arrive while a workflow is disabled are dropped, not
  queued, so keep the window short. Wait until the audit and the jobs API show
  the set drained. Only then, while the daemon is idle, take the `fleet queues`
  and `fleet instances` snapshot and stop every fleet process on macmini that
  is not in observe mode, because any other mode opens scale-set sessions. Stop
  it so it stays down: a plain stop that exits non-zero is relaunched by
  launchd, and the automatic updater restarts the daemon on an update. Boot out
  the updater (`com.vitalyiegorov.tart-runner-fleet.updater`, and
  `.updater-handoff` if it is loaded) first, then each non-observe daemon label
  (`.authority`, `.canary`, `.shadow`) with `launchctl bootout gui/"$(id
  -u)"/<label>`, as in OPERATIONS.md, and confirm that `fleet status --endpoint
  ...` exits 4. Use the set only if the audit on every other node reads it
  `parked` and that node's daemon has restarted since its file last named the
  set. Immediately before the command, read `fleet scale-sets audit --config
  PATH --output json` (the table omits `running`), which asks GitHub directly,
  for the same four counters at zero, and GitHub's jobs API for no queued or
  in-progress job, in any repository the scope targets, whose `labels` the set
  satisfies as the audit lists its `labels` now. With those workflows disabled and no listener, nothing can be
  assigned to the set from there. After the restart proves the replacement
  live, enable the workflows with `gh workflow enable` and re-trigger every
  push or pull request that arrived during the window (an empty commit, or `gh
  workflow run` for a dispatch workflow). An interrupted `recreate` is resumed
  by running it again with the same file: it adopts a replacement it already
  created, and creates one if the delete went through first. Once the delete
  went through, the audit has no row for the old id, so the zero-counter read
  cannot pass. Resume instead only when that JSON audit lists no set under the
  old id, any set it lists under that name with another id reads the same four
  counters at zero, every non-observe daemon and the updater are still booted
  out (`fleet status` exits 4), the workflows are still disabled, and the jobs
  API still shows no queued or in-progress job whose `labels` the set
  satisfies as the audit lists its `labels` now.
- A file edit takes effect only after an idle daemon restart. A `scopes` row in
  `fleet queues --output json` proves only that the set is configured: the row
  is written for a binding whose session open was deferred, for a daemon that
  started withdrawn, for a withdrawn binding, and for a session that broke after
  it opened. A binding is live only when its session has polled GitHub since the
  restart. Each binding publishes that as an observation named `github-<digits>`
  (in a scoped file the digits are a hash of scope and id, not the `scaleSetId`;
  `github-rest-*` is the REST inventory lane). After the restart, `fleet
  observations --output json` must list as many `github-<digits>` observations
  as there are `scopes` rows, every one with `freshness` `fresh`,
  `observedAt` after the restart and `ageSeconds` under 120 (the
  critical-observation TTL; an older `fresh` record means the session stopped
  polling), and `fleet status --output json` reads `ready.ok` true (which
  implies the TTL; the `ageSeconds` check makes the reason readable). A
  yielded or suspended binding reads `stale` (detail `session_yielded`), and a
  failed open or poll reads `unavailable`.
  Also, `fleet status --output json` reports `sessionYield` with `yielded` false
  and no `withdrawn` count, and `membership.state` is `serving` when
  `membership` is reported. Missing, unavailable or degraded evidence stops the
  step. `fleet scale-sets audit` only matches ids to the file.

## Step 1: every macmini 4x7 set advertises `trf-macos-arm64-4x7`

Install the release that carries ADR 0091's 2026-12-20 amendment on macmini first.
Then, in one idle window:

1. Remove `trf-fleet-maestro` from the fleet-repo scope, and remove the hotel-repo
   scope (its only set on macmini is `trf-hotel-maestro`) along with its
   `targets` entry if there is one. Both sets must pass the evidence rule above
   first, read with the unedited file. Then edit and validate.
2. Save `fleet scale-sets audit --config PATH --output json`. Its `labels` are
   what GitHub advertises per set today, and they are the rollback record. Plan
   with `fleet scale-sets provision --config PATH --reconcile-drift`. The plan
   names the action per set but not which dimension drifted. `--reconcile-drift`
   moves a set's labels, runner group and runner setting to what the file states,
   so first confirm with `diff` against the backup that step 1.1 is the only file
   change, and that every label GitHub lists for a set is one the file derives
   for it. Then the repair only adds labels, or sets `DisableUpdate` to true,
   because the provisioner also compares the runner setting and each label's
   type, and rewrites a label whose type is not `System`. Stop if a set lists a
   label the file does not derive, or if the plan shows `create` or anything for
   a set not in the file. A set in another runner group shows up as `create`.
3. Apply in place:
   `--reconcile-drift --apply --write --confirm provision-scale-sets --reason TEXT`.
   The write also moves the file to the `compact` key, which completes step 4 for
   macmini. If GitHub keeps the old labels and the write reports uncertain (#135),
   stop the daemon while it is idle, then run `scale-sets recreate` on one set at
   a time that passes the evidence rule, then start the daemon as in step 1.4.
4. Restart the daemon while it is idle, even if nothing was recreated, because it
   still listens on the two removed sets until then. If step 3 booted it out,
   bootstrap the plist the updater wrote, `launchctl bootstrap gui/"$(id -u)"
   ~/Library/LaunchAgents/com.vitalyiegorov.tart-runner-fleet.plist` (its label
   is `.authority`; the repo's `launchd/` templates are not it), then
   `com.vitalyiegorov.tart-runner-fleet.updater.plist` from the same directory.
   Do not bootstrap `.updater-handoff`: the updater loads it only during an update.

Done when the plan reports `reuse` for the five remaining sets and the audit
shows them bound, each one live after the restart (see the rules above). **Rollback:**
nothing routes differently, because the step only adds the canonical label and
`macos-maestro` is still advertised, so GitHub keeps no state worth reverting.
Before any recreation, restoring the backup undoes the step. After a recreation,
the backup holds an id GitHub has deleted: finish any interrupted `recreate`
first, copy each recreated set's new id into the restored file, validate, and
restart.

## Step 2: consumers ask for `["self-hosted","trf-macos-arm64-4x7"]`

Open one PR per repository, in this order: rnw-community, suuudokuuu, budgie. Each
PR replaces `["self-hosted","macOS","ARM64","macos-maestro"]`, and rnw-community's
`ios-native` `runs-on`. Merge a PR only once step 1 holds for that repository's
scope set. Otherwise the job matches no set and waits on GitHub. pony-labirinth
already uses the label. Its `trf-pony-maestro` name pin goes with its move off
macOS VMs.

Done when a macOS job from each repository runs on the scope's 4x7 set, and
GitHub's jobs API shows no queued job in that repository whose `labels` no set
advertises. `fleet queues` cannot show such a job: it counts only demand a
configured set receives. Merge a consumer PR only while the running daemon carries
a live binding for that scope's 4x7 set (see the rules above), so the label
GitHub matches has a listener. **Rollback:** revert the PR. The old
alias still routes.

## Step 3: retire the `macos-maestro` alias

Wait until no job queued or run in the last 7 days across the five scopes names
`macos-maestro`. Then, in macmini's file, replace `macos-maestro` with
`trf-macos-arm64-4x7` in every 4x7 set's `labels` (once, if a set already lists it)
and remove it from `macosBurst.compact.aliases`. A set must carry a label of its
profile, so dropping the alias without the replacement fails validation. Validate,
then reconcile and restart as in step 1, with one change to the label check of
step 1.2. This step removes a label, so the check is exact: `diff` against the
backup shows only the edits above, and for every set the only label GitHub lists
that the file no longer derives is `macos-maestro`. Stop on any other difference.
Check that `macosBurst.compact.label` is
the canonical label too, because a profile's primary label is advertised as well.
GitHub usually keeps a set's labels on an in-place update (#135), so expect the
`scale-sets recreate` path of step 1.3. Done when the plan reports `reuse` for every
4x7 set, the audit lists `trf-macos-arm64-4x7` and no `macos-maestro` for each,
and each binding is live after the restart. The repository follow-up is step 7.2.

Save the audit's `labels` first, as in step 1. **Rollback:** put the alias back and
reconcile again, then check that the audit lists it for every set. If GitHub kept a
set's labels (#135), recreate that set under the evidence rule. A job that names
the alias in the meantime waits on GitHub. It is not lost, and it does not block
the recreation: the old set lacks the alias, so GitHub cannot assign the job to
it, and the replacement takes it after the restart.

## Step 4: every node file spells `compact`

On a node whose first guarded write has not already moved its file, rename
`macosBurst.maestro` to `macosBurst.compact` by hand. That means macbook,
ubuntu-vitalii and omarchy, plus macmini if step 1 did not write. Validate the
file. The policy digest does not move, because the fleet.v1 key stays `maestro`,
so a restart is needed only to load the file. Precondition: every release in that
node's `releases/` is v0.1.855 or later.

**Rollback:** restore the backup. Any release from v0.1.855 on reads either key.

Steps 5 (rename macmini's profile ID `maestro`) and 6 (rename the scale sets)
were dropped by the owner on 2026-12-20. See [Decisions](#decisions-2026-12-20).

## Step 7: code follow-ups, each its own PR

1. Drop the `maestro` read only once no node file carries `macosBurst.maestro`
   and no release in any node's rollback reach still writes it. A release up to
   v0.1.1025 writes `maestro`, so a rollback and guarded write followed by a
   re-upgrade would otherwise leave a file the new release refuses. A file that
   still names it then fails closed at decode.
2. After step 3, remove `macos-maestro` from the repository's files and docs.
3. The fleet.v1 `policy.macosBurst.maestro` key stays until a `fleet.v2`.

## Decisions 2026-12-20

- **macstudio has left the fleet.** It now serves the simlock farm. A read-only
  `fleet scale-sets audit` from macmini lists no `trf-*-maestro-studio` set at any
  of the seven scopes, so GitHub holds nothing of it to retire. Its node file is
  removed from `config/nodes/`, and its stopped install stays as it is.
- **Steps 5 and 6 are dropped.** Both are cosmetic, and each carries a job-loss or
  durable-state risk that steps 1 to 4 do not. The profile ID appears in instance
  names and durable rows, and no test proves a restart safe across a rename.
  GitHub cannot rename a scale set, and `scale-sets retire` deletes only a set at
  a scope's former configUrl, so a renamed set would mean a hand deletion.
- **`trf-fleet-maestro` and `trf-hotel-maestro` are retired** from macmini's file
  in step 1's window. No workflow in either repository asks for a macOS label. The
  GitHub objects stay registered and unbound: no guarded command deletes a set at a
  URL that sibling nodes still serve ([ADR 0090](adr/0090-a-scope-kind-change-retires-its-old-scale-sets.md)
  reaches only a former configUrl), and nothing asks for their labels.
- **Step 1 is approved** for an idle window on macmini, after the release with the
  `compact` writer is installed there. Each of steps 2 to 4 still needs its own
  approval.
