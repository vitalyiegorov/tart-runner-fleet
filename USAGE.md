# Operate the fleet

Use the `fleet` binary from the installed immutable generation. Humans and
agents should not scrape `launchctl`, open SQLite, or infer an empty queue from
an unavailable daemon when the versioned API can answer the question.

```sh
ROOT="$HOME/Library/Application Support/tart-runner-fleet"
FLEET="$ROOT/current/fleet"
ENDPOINT="unix://$ROOT/state/fleetd.sock"
```

`current` is an atomically replaced convenience link to the committed immutable
generation. Launchd continues to execute the exact versioned release path. The
link is therefore safe for interactive and agent use without weakening
rollback or executable identity. Confirm it against
`state/installed-generation.json` when auditing an update.

## Daily cockpit

```sh
"$FLEET" status --endpoint "$ENDPOINT"
"$FLEET" status --endpoint "$ENDPOINT" --require-ready --output json
"$FLEET" queues --endpoint "$ENDPOINT" --output json
"$FLEET" instances --endpoint "$ENDPOINT" --output json
"$FLEET" operations --endpoint "$ENDPOINT" --output json
"$FLEET" observations --endpoint "$ENDPOINT" --output json
"$FLEET" doctor --endpoint "$ENDPOINT" --output json
```

Exit `4` means unavailable. Exit `5` means coherent but degraded. Neither means
zero demand and neither authorizes cleanup.

`queues` reports two views. The per-profile rows are the aggregate across every
scope bound to that profile; the per-scope rows attribute the same demand to the
scope and scale set that own it:

```
PROFILE  JOBS  OLDEST
builder  5     10m

SCOPE        PROFILE  SCALE SET  JOBS  OLDEST
budgie-org   builder  1          4     10h
sudoku-repo  builder  1          1     30s
```

Ask the second table first during an incident. A host serving several scopes can
report a healthy-looking `builder 5` while one scope contributes four jobs that
have never been served -- the aggregate cannot distinguish an idle scope from a
busy one sharing its profile. `--output json` returns `{profiles, scopes}` when a
breakdown is present and the bare profile array when it is not, so older
consumers keep parsing.

A fleet that declares priority tiers gets a third table naming the tier each
scope's waiting demand landed in, and the same breakdown appears as an additive
`tiers` array on every scope row of `--output json`:

```
SCOPE          PROFILE  TIER     JOBS  OLDEST
vitalyiegorov  builder  release  2     1h5m
budgie-at      builder  default  3     1h21m
```

`default` is the tier every unmatched demand lands in. The section and the JSON
key are absent when no tier is declared, so a fleet with no policy renders and
publishes exactly what it always did. See
[ADR 0037](docs/adr/0037-a-declared-tier-orders-a-band-escalation-bounds-it.md)
for what a tier does and does not change about admission.

## Operational objective

Operate for maximum **useful** utilization: the highest sustainable completion
throughput within the configured CPU, memory, slot, repository, profile, disk,
and host-pressure limits. A high VM count is not success if capacity is
overcommitted, one repository monopolizes the host, or old large work starves.
Conversely, an idle resource vector while compatible work is queued is a
scheduling defect worth investigating.

For young work, dominant resource share is the generic completion-cost proxy,
so smaller vectors are considered before larger vectors and exact packing
maximizes the admitted job count. Aging eventually overrides that optimization
with global FIFO. This deliberately improves throughput without turning a
continuous stream of small jobs into starvation for a builder or other large
job.

## Resource model

A runner label states the shape it delivers — `trf-<os>-<arch>-<cpu>x<ramGiB>`,
derived from the profile's configured vector so it cannot drift from the VM you
get ([ADR 0032](docs/adr/0032-resource-explicit-runner-labels.md)). The example
configuration exposes this variant matrix:

| Canonical label | vCPU | Memory | Maximum concurrency | Alias |
| --- | ---: | ---: | ---: | --- |
| `trf-linux-arm64-1x2` | 1 | 2 GiB | constrained by the 8-vCPU/16-GiB Linux envelope | `linux-small` |
| `trf-linux-arm64-2x4` | 2 | 4 GiB | constrained by the 8-vCPU/16-GiB Linux envelope | `linux-medium` |
| `trf-linux-arm64-2x8` | 2 | 8 GiB | constrained by the 8-vCPU/16-GiB Linux envelope | — |
| `trf-linux-arm64-4x8` | 4 | 8 GiB | constrained by the 8-vCPU/16-GiB Linux envelope | `linux-large` |
| `trf-linux-arm64-6x12` | 6 | 12 GiB | constrained by the 8-vCPU/16-GiB Linux envelope | `linux-xl` |
| `trf-linux-arm64-8x16` | 8 | 16 GiB | 1 — it is the whole Linux envelope | — |
| `trf-macos-arm64-6x12` | 6 | 12 GiB | 1 | `macos-builder` |
| `trf-macos-arm64-4x7` | 4 | 7 GiB | 2 | `macos-maestro` (retiring, ADR 0091) |

The 4 vCPU macOS profile is `macosBurst.compact` in the file. A file last written by
a release before [ADR 0091](docs/adr/0091-the-macos-4x7-profile-is-compact.md)'s
2026-12-20 amendment spells it `maestro`.
Either spelling is read, a file naming both is refused, and every write uses
`compact`. The live rename of labels and scale sets follows
[`COMPACT_PROFILE_MIGRATION.md`](docs/COMPACT_PROFILE_MIGRATION.md).

Aliases are the retired role and tier names. They resolve to the same profile
and are advertised on the same scale set, so a workflow that still asks for
`linux-large` keeps routing while it migrates to `trf-linux-arm64-4x8`.

`guestArch` is the `arch` component of every label this node derives: the
architecture of the guests it actually boots. Omit it for `arm64`, which is what
an Apple-silicon node running Tart boots and what the matrix above shows. An
x86_64 node declares `"guestArch": "amd64"` at the top level and derives
`trf-linux-amd64-2x4` for the same 2×4 vector. The vocabulary is exactly `arm64`
and `amd64` — one spelling per architecture, because a workflow asks for a
canonical label by name — and a node that declares `amd64` may not enable
`macosBurst`, since a macOS guest is Apple silicon by construction. See
[`ADR 0032`](docs/adr/0032-resource-explicit-runner-labels.md) and
[`ADR 0034`](docs/adr/0034-a-node-serves-the-scale-sets-it-owns.md) §4.

Linux and macOS share one CPU, memory, slot, repository, and host-pressure
envelope. A 4×7 macOS VM may therefore run beside Linux jobs when their combined
resource vectors fit, and two of them may run together. Values come from
`fleet.json`, so treat the table as the example contract rather than a hidden
default; a profile whose label disagreed with its vector would fail validation.

Each GitHub scope exposes only the variants its `scaleSets` list names, so a
wide matrix costs one scale set per variant *per scope that wants it* rather
than one in every scope.

### A node declares the execution technology it has

A node may boot Linux guests, macOS guests, or both, and it says which in its
own file. Declaring Linux execution means declaring `linuxProfiles`: a profile
is the only thing a Linux job can be placed on, so a node with none can never
boot a Linux guest whatever else its file says.

A Mac that has finished ADR 0055's migration therefore omits `linuxProfiles`
and `baseVm` entirely and keeps `macosBurst` enabled. A node that declares
neither Linux profiles nor `macosBurst` is refused — *"a node must have at
least one execution technology"* — because a node that can boot nothing can
never serve a job and looks exactly like a healthy idle one.

Two consequences are worth knowing before editing a file:

- **The admission envelope is not a Linux setting.** `maxLinuxCpu`,
  `maxLinuxMemoryMb`, and `maxLinuxWhenMacosIdle` are named for Linux but, by
  default, are the node's **shared** cross-platform envelope and slot count; a
  macOS guest is charged against all three. Keep them when you retire Linux.
  `fleet config validate` refuses a zero envelope, because a node with one
  admits nothing at all while reporting healthy. (`vmPrefix` stays required on
  every node too.)
- **A slot count above four must be one the envelope can fill.**
  `maxLinuxWhenMacosIdle` may be up to 16, but above 4 it may not exceed the
  number of guests of the node's smallest Linux profile that fit
  `maxLinuxCpu`/`maxLinuxMemoryMb` narrowed by `hostBudget`. A node with 20 CPU /
  44 GiB and a 2x4 profile may declare ten. One tick still admits at most four
  Linux guests, so a wide node fills over a few ticks. Raising the slots alone
  does not widen one scope: under `canonicalJobInventory` each scale set
  declares `min(profile capacity, the scope's targets' maxActive)`, so raise the
  repositories' `maxActive` too and set each `maxCapacity` to what
  `fleet config validate` names. See
  [`ADR 0077`](docs/adr/0077-a-slot-count-is-backed-by-the-envelope.md).
- **Retire the scale sets before the profiles.** On a node with no Linux
  execution, a scale set whose profile the node does not declare fails
  validation, naming the set, its scope, and its profile. Without that check a
  daemon would long-poll a set it can never place a job from, and GitHub would
  go on assigning work to it forever.

`fleet doctor` on such a node reports `guest console: no Linux guests booted on
this node` and a `runner version` row naming the macOS image alone. Neither is
an unavailable observation — both absences are proved from the configuration,
not unread from a host — and `fleet instances` and `fleet queues` simply carry
no `linux-*` row.

The step-by-step retirement is the amendment in
[`ADR 0055`](docs/adr/0055-linux-work-runs-on-the-linux-node.md); the rule is
[`ADR 0058`](docs/adr/0058-a-node-declares-the-execution-technology-it-has.md).

### Second-pilot mode

By default the envelope above is a static configured vector, which suits a
dedicated CI host. On a Mac that also serves an interactive tenant it cannot
adapt: host CPU load never narrows it, and an idle machine offers no more than a
busy one.

Set `"elasticHostEnvelope": true` in `fleet.json` to size the fleet against the
machine it observes instead. Admission then takes the minimum of three bounds:

- `maxLinuxCpu` / `maxLinuxMemoryMb` as a **Linux-only** cap. In this mode a
  macOS VM no longer spends the Linux budget, so re-derive both values from the
  physical machine rather than reusing a number hand-tuned as a shared total.
- the **observed physical host** (`hw.ncpu`, `hw.memsize` less
  `minAvailableMemoryMb`), charged for every live VM on either platform, so
  aggregate reservations never exceed the real machine.
- the **measured residual**: available CPU is `floor(cores x idle%)` and memory
  is the pressure-derived figure. A saturated host advertises no free cores, so
  the fleet waits for its share instead of competing for it.

Physical facts the probe cannot read are reported as unobserved and impose no
bound, falling back to the configured envelope rather than closing admission.

The idle-derived CPU residual throttles **young** work only. A demand past
`linuxReservationAgeSeconds` escapes that advisory clamp and is bounded by the
hard constraints alone -- physical cores net of live reservations, the memory
residual, and every cap -- so a large job cannot starve waiting for a quiet
moment the host's own tenant never provides. All
pressure guardrails, exact vectors, slot ceilings, repository caps, profile
`maxActive`, and aging guarantees apply unchanged; the flag only changes how wide
the envelope is. It ships off, and enabling it on a host is an operational action
with the usual observe-then-promote evidence. See
[`ADR 0018`](docs/adr/0018-second-pilot-elastic-host-envelope.md).

### Capping a node below its hardware: `hostBudget`

Second-pilot mode makes the fleet *polite*: it yields as the host's own tenant
gets busy. It does not make the fleet *bounded*, because a tenant that is quiet
right now is not a tenant that has gone away, and on a quiet machine the fleet
expands to the whole of it.

`hostBudget` is the missing static ceiling. It caps this node's **total**
admission envelope — every platform charged against it together — below physical
capacity:

```json
"hostBudget": { "cpu": 4, "memoryMb": 10240 }
```

Omit it and nothing changes: the envelope is the physical machine, exactly as
before. Removing the setting is the whole rollback.

[`config/fleet.example.json`](config/fleet.example.json) ships
`"hostBudget": { "cpu": 10, "memoryMb": 23552 }` — the production Mac mini's own
envelope, being its 10 cores and 24576 MiB less the 1024 MiB `minAvailableMemoryMb`
reserve. Stated explicitly like that the budget binds at exactly the physical
bound and changes nothing, which is what makes it the right first value on any
node: it documents the share, and lowering the number later is a one-line change
whose effect is bounded and obvious. Derive it from *your* machine — a budget
above the host is refused at the probe, by design.

- It **composes** with everything else by minimum and can only ever narrow an
  envelope. A budget larger than the machine is a no-op, not a widening.
- It is a **hard** bound, not an advisory throttle. Work past
  `linuxReservationAgeSeconds` escapes the CPU-idle clamp above; it does not
  escape the budget.
- Every **live VM of either platform** is charged against it, so a macOS builder
  and a Linux runner cannot each spend the full budget.
- The **pressure guardrails still apply unchanged**. They read whole-host disk,
  memory, swap, load, and idle and keep failing closed — that is the dynamic
  protection for a co-tenant. `hostBudget` is the ceiling that holds at idle, and
  admission sees the minimum of the two.

Two configuration rules follow, and both are checked rather than documented:

- **A profile this node exposes must be able to fit the budget.** A job routed to
  a shape the node can never admit does not queue politely; it queues forever.
  `fleet config validate` rejects it. A profile that is configured but named by
  no `scaleSets` entry is not exposed, receives no jobs, and is not checked —
  which is how a budgeted node keeps the mandatory `macosBurst.builder` in its
  file while serving `compact` alone.
- **A budget must fit the machine.** `fleet config validate` does not probe host
  CPU or memory, so this one is checked at the host probe: a budget above
  the physical cores, or above physical memory less `minAvailableMemoryMb`,
  reports the host observation unavailable with a reason naming both figures.
  `fleet status`, `fleet doctor`, and `fleet observations` all show it. A
  physical dimension the probe cannot read imposes no bound.

Scale-set capacity is bounded by the budget too, so a node advertises the number
of slots it can actually serve rather than the number its `maxActive` allows.

### Recreating a stranded scale set

Drift repair is for an object that no longer matches configuration. A different
fault needs the opposite action: a set this node serves that GitHub reports as
holding work — `assigned>0 busy>0 registered=0` — while nothing is delivered,
no instance exists for it, and the reading outlives `timeouts.boot`. GitHub's
counters for the object are stale, no update clears them, and only a NEW id
starts receiving work again (issue #336,
[`ADR 0056`](docs/adr/0056-a-stranded-bound-scale-set-is-recreated.md)).

The node detects it: `fleet doctor` fails its `ingest delivery` row naming the
set, `fleet status -o json` carries it in `strandedScaleSets`, and
`fleet scale-sets audit` exits 5. The remedy is guarded:

```sh
"$FLEET" scale-sets recreate trf-budgie-linux-amd64-4x8 --config fleet.json   --confirm recreate-scale-set --reason "stranded bound set, #336"
```

It deletes the set, provisions a replacement with the same name and labels, and
writes the new id into `fleet.json`. Restart the daemon afterwards; the command
deliberately does not. Jobs already assigned to the deleted set are lost and
must be re-run, so never point this at a set the audit calls *parked* — that one
may be a sibling's (`ADR 0054`).

### Repairing a drifted scale set

`scale-sets provision` creates what is missing and reuses what already matches.
A scale set whose GitHub object has diverged from `fleet.json` -- labels, runner
group, or runner setting -- fails the plan closed with a conflict, because
silently rewriting a live routing object is not something a create-missing run
should do.

Add `--reconcile-drift` to make that divergence repairable. The plan then reports
`update` for the affected set, and applying repairs it **in place**, preserving
the scale-set id so jobs GitHub already routed to it are not orphaned. The write
is verified against desired state afterwards; an accepted-but-still-different
object is reported uncertain rather than provisioned. An exactly matching set is
never rewritten.

```sh
"$FLEET" scale-sets provision --config fleet.json --reconcile-drift
"$FLEET" scale-sets provision --config fleet.json --reconcile-drift   --apply --write --confirm provision-scale-sets --reason "repair drifted labels"
```

Plan first. `--reconcile-drift` is deliberately a separate flag rather than part
of the confirmation token: repairing an existing object is larger authority than
creating a missing one. See
[`ADR 0023`](docs/adr/0023-repairable-scale-set-drift.md).

Capacity is not a drift dimension: the Actions API models no capacity field on a
runner scale set, so a set matching on name, runner group, labels, and runner
setting is exact as far as reconciliation is concerned.

### Mixed macOS profile cohorts

By default the fleet runs one macOS profile cohort at a time: spawning a builder
drains idle `compact` guests first, and a busy one blocks the builder entirely. On a
build-and-test topology that serializes every build against every test wave.

Set `"mixedProfileCohorts": true` inside `macosBurst` to let macOS profiles
coexist whenever their exact vectors fit -- the same law ADR 0012 applied to
platforms. A 6-vCPU builder and a 4-vCPU `compact` guest share a 10-core machine instead
of taking turns. Every hard bound is unchanged: the physical total, profile
`maxActive`, repository caps, the elastic envelope, and drain safety (a busy
instance is never touched; the idle drain-and-switch fallback remains for
profiles that do not fit side by side). See
[`ADR 0024`](docs/adr/0024-mixed-macos-profile-cohorts.md).

### Bounding how long one instance may hold the host

Every profile carries `occupancyBudgetSeconds`: a wall-clock ceiling on how long
ONE instance of that profile may hold its resource vector. Omit it and the
platform default applies -- two hours on macOS, one hour on Linux, both sized
above the longest healthy run measured on this fleet and well inside GitHub's
six-hour job maximum. Set it to `0` to exempt a profile entirely; any other
value must be between 300 and 21600 seconds.

An instance past its ceiling is reclaimed through the ordinary graceful drain:
the ephemeral guest is asked to power down and its runner is deregistered, and
the job ends on GitHub as a lost-communication failure. Nothing is killed. Long
before that, `fleet status` shows the hold in an `OCCUPANCY` table, the daemon
warns at three quarters of the ceiling, and `fleet doctor` fails when an
over-budget instance holds a vector that queued work would fit. See
[`ADR 0036`](docs/adr/0036-an-instance-may-not-hold-its-vector-forever.md).

`baseImageRunnerVersion` declares which `actions/runner` release a base image
carries, once per image — top level for the Linux image, inside `macosBurst` for
the macOS one. `runnerVersionFloor` is what those declarations are judged
against; omit it for GitHub's registration minimum of 2.329.0, and raise it when
a new `actions/runner` release starts its 30-day clock. `fleet doctor` prints the
version each image carries on every run and fails the `runner version` check when
one is below the floor — or when an image declines to declare one at all, because
a guest here registers with `DisableUpdate` set and can never upgrade itself, so
an image nobody has vouched for is one nobody can vouch for. See
[`ADR 0041`](docs/adr/0041-a-base-image-declares-its-runner-version.md).

`fleet lost-jobs --since 336h` lists the jobs that GitHub gave up on because it
stopped hearing from their runner, why, and whether the fleet is to blame. See
[`ADR 0113`](docs/adr/0113-github-says-which-jobs-were-lost.md).

`fleet traffic --since 24h` reports how many bytes each repository's workflow
moved on each profile. A podman container's own interface counters are read
once, at the end of its job, through `exec`. A Tart VM is never asked: the daemon
reads the host's byte counters for the VM's virtual network interface every few
seconds while it runs (no `tart exec`, so no vsock traffic), and the last
reading stands for the job. Traffic after that last successful reading is
omitted: normally up to one interval, with no fixed bound while host reads fail
(`sampledAt` is the reading's time and shows its age). A guest that was sampled but could not be read, or
that the host never saw, is reported as unmeasured, never as zero. A guest that was
never sampled has no row at all: one whose drain reached only escalated stops,
one already reclaimed as unresponsive, or one that died first. See
[`ADR 0080`](docs/adr/0080-a-guest-reports-the-bytes-its-job-moved.md) and the
recipe in [`docs/AGENT_RUNBOOK.md`](docs/AGENT_RUNBOOK.md#analyze-ci-traffic).

`baseImageTools` (top level for Linux, inside `macosBurst` for macOS) declares
the exact tool versions an image carries, as `tool@version` (`node@22.22.2`,
`simslim@0.12.2`). A scale set's `requiresTools` declares the versions its
consumers pin. `fleet doctor` prints what each image carries. It degrades its
`image tools` row when a booted image lacks a pinned version, because every job
on that set then downloads the tool over the node's uplink. Matching is exact,
and an uncovered pin never refuses the file. See
[`ADR 0079`](docs/adr/0079-a-pinned-tool-the-image-lacks-is-a-red-flag.md).

`linuxSerialLogDirectory` writes each Linux guest's serial console to a file on
the host while it runs, which is the only artifact that survives a guest kernel
dying mid-job. `fleet doctor` fails its `guest console` check when a node boots
Linux guests with this unset — issues #236, #258, and #259 all ended without a
root cause because it was. Verify `tart run --help` advertises `--serial-path`
on the node first; see [`ADR 0046`](docs/adr/0046-a-guest-console-is-evidence-the-fleet-must-own.md)
and [`docs/LINUX_BASE_IMAGE.md`](docs/LINUX_BASE_IMAGE.md).

`macosBurst.admissionPolicy` controls cross-platform admission. Omit it or set
it to `"shared"` for the behavior above. Set it to `"macos-exclusive"` for an
experiment that must fill one macOS profile cohort without admitting new Linux
VMs. In exclusive mode, busy foreign instances are never interrupted: the
scheduler persists the handoff, drains only idle foreign instances, and makes
same-tick replacement spawns depend on those drains. An active macOS cohort
continues to block new Linux admission until its instances become idle.

## Membership (opt-in)

`"membership": "stationary"` or `"membership": "roaming"` in `fleet.json` turns
on the membership ladder
([ADR 0063](docs/adr/0063-an-absent-nodes-work-is-adopted-a-failing-node-excludes-itself.md)).
Omit it and the node behaves exactly as before. With it, a set the authority's
scale-set audit judges wedged goes through `healing` (its session recycled),
then `excluded` (its session released, so GitHub binds new jobs to a sibling),
then `probation`. Every bound is derived from
`github.parkedScaleSetAuditMinutes`. `roaming` is for a node that comes and
goes, such as a laptop, and climbs a shorter ladder. The key requires
`github.scopes` and a non-zero audit cadence, and takes effect only in
authority mode. `fleet status` and `fleet doctor` report it as `membership`;
see `docs/OPERATIONS.md`.

## The npm cache at the home site

Omarchy, the Mac mini and the MacBook can read public npm packages through the gate
([ADR 0093](docs/adr/0093-the-home-site-reads-npm-and-public-git-through-the-gate.md)),
which removes repeat downloads from the home uplink. It is off by default per node.
Ubuntu and the Mac Studio never use it, and the MacBook goes direct away from home.

A guest gets a `~/.npmrc` naming the cache only when that launch's gate proof succeeds.
A job needs no change.

| Client | Goes through the cache? |
| --- | --- |
| pnpm 11 and 12, with or without `--frozen-lockfile` | Yes. Integrity, `trustPolicy` and `minimumReleaseAge` still fail when they should, and the lockfile never names the gate |
| `npm ci` | Yes. npm rewrites the lockfile's `registry.npmjs.org` URLs on its own |
| `npm install` | Yes |
| `npx`, `npm exec`, `npm install --global` | Yes |
| Modern Yarn, Bun | No, they go direct. No setting is added for them |
| Corepack | Its own fetch of pnpm goes direct. pnpm 12's self-bootstrap then uses the cache |
| Yarn 1 | Not tested |

Versions tested and evidence are in the ADR.

**A job opts out** with a `registry=` line in the project's `.npmrc`, or with
`setup-node`'s `registry-url`, or by setting both variables below, because pnpm 11 and later
ignore `NPM_CONFIG_REGISTRY`:

```yaml
env:
  NPM_CONFIG_REGISTRY: https://registry.npmjs.org/
  pnpm_config_registry: https://registry.npmjs.org/
```

A job must opt out to:

- **publish**, or log in, which the cache refuses with a 403 if npm gets that far (without
  a token for the gate, it stops first at `ENEEDAUTH`);
- **run `npm audit` or `pnpm audit`**, which the cache refuses too, while `npm install`'s
  own audit step only loses its summary;
- **run `npm audit signatures`, `npm search`** or anything else that needs the registry
  itself, which answers 404;
- **commit a lockfile it generates**, because pnpm then records `registry.npmjs.org` `tarball:` lines;
- **read a version published in the last 10 minutes.**

**Private packages keep working.** Give a private scope its own
`@scope:registry=` and `//host/:_authToken=` lines, and neither its name nor its token
reaches the gate. A private package on npmjs itself with no scope line gets a 404 here:
give it `@scope:registry=https://registry.npmjs.org/`.

**A gate lost mid-job fails the install, and the job needs a rerun.** There is no
transparent fallback: the choice is made once, at launch. A rerun gets a fresh launch.

Turning it off is removing `npmRegistry` from the node's `cacheGate` and restarting its
daemon. Existing Actions-cache behaviour does not change. See
[The npm read-through cache](docs/OPERATIONS.md#the-npm-read-through-cache-adr-0093).

## Scheduling principles

1. Fresh observations are mandatory; unavailable data fails closed.
2. Aged work wins global FIFO and cannot starve.
3. Inside the aged band, among the demands of one profile -- the ones competing
   for the very same slot -- a GitHub scope that already holds instances on this
   node yields to a scope that holds none, and only then does age decide
   ([ADR 0057](docs/adr/0057-a-scope-that-holds-a-slot-yields-the-next-one.md)).
   The key is confined: it never compares two profiles, never moves a demand
   past one of the other platform, never moves a demand past an older demand of
   its own scope, and never outranks a declared tier. A node serving one scope
   is unaffected: one scope is one order, which is age.
4. Young control-plane work may receive one bounded priority quantum so the
   manager can build its successor.
5. Within each young scheduling lane, lower dominant-resource-share profiles
   are considered first and exact packing maximizes admitted job count.
6. A declared priority tier orders demand INSIDE each of those bands, never
   across them: an aged demand still precedes a fresh one of any tier, and a
   waiting demand climbs one tier per configured escalation threshold, so a tier
   costs everything below it at most rank x threshold of extra waiting
   (ADR 0037). A fleet that declares no tier is unaffected.
7. Compatible small Linux work may use one durable backfill budget while a
   macOS handoff is draining; it cannot postpone the handoff indefinitely.
   This bounded backfill applies only to the default shared policy; exclusive
   macOS cohorts do not admit Linux backfill.
8. A single deterministic state machine owns each instance from planned clone
   through registration, assignment, drain, deregistration, stop, and deletion.
9. External effects are durable, leased, idempotent, and retried with bounded
   backoff; restart resumes state instead of guessing from process presence.

## Automatic updates

Inspect the updater without changing authority:

```sh
launchctl print gui/"$(id -u)"/com.vitalyiegorov.tart-runner-fleet.updater
tail -n 100 "$ROOT/state/update.stdout.log"
tail -n 100 "$ROOT/state/update.stderr.log"
```

Run the same idempotent forward-only check on demand:

```sh
"$FLEET" update apply-latest \
  --repo owner/tart-runner-fleet \
  --mode authority \
  --endpoint "$ENDPOINT" \
  --confirm automatic-release-update
```

`production generation is current` is a successful no-op. A busy-fleet refusal
is also safe: the five-minute updater retries after the fleet becomes quiescent.
Never bypass readiness, checksum, version, or mode checks to force an update.

The updater LaunchAgent is a periodic one-shot process. Between invocations,
`launchctl` may report it as `not running`; that is healthy when its last exit
status is 0 and its loaded program path belongs to the committed generation.
Cross-check that path against both `state/installed-generation.json` and the
updater plist: an on-disk plist update does not prove launchd discarded a cached
older executable.

An already-loaded updater is replaced by a separate retrying
`updater-handoff` LaunchAgent after the generation commit becomes durable. The
updater never boots out itself. Treat a persistent handoff failure or any
manifest/plist/loaded-program mismatch as an update failure, even when the fleet
authority remains ready.

## Incident workflow

1. Capture `status`, `doctor`, bounded logs, runner/job state, and `tart list`.
2. Preserve ambiguous VMs and the SQLite WAL set; stop admission if ownership is
   uncertain.
3. Reproduce the defect with a red deterministic test.
4. Implement the fix in the same PR and require full coverage/race/quality/build
   CI before merge.
5. Verify trusted `main`, the normal production release and all release assets.
6. Let the updater install only while idle, then replay a representative real
   Linux and macOS load and audit complete cleanup.

See [`docs/OPERATIONS.md`](docs/OPERATIONS.md) for first promotion and rollback,
[`docs/CLI.md`](docs/CLI.md) for the complete command contract,
[`docs/AGENT_RUNBOOK.md`](docs/AGENT_RUNBOOK.md) for the agent cockpit, and
[`AGENTS.md`](AGENTS.md) for the coding-agent safety rules.

### Canonical inventory on a platform-specific node

A complete repository queue may include canonical jobs for a platform served only by a sibling node. Those explicitly foreign jobs do not belong to this node's inventory; unknown, contradictory, or missing local routes still fail closed. See [ADR 0059](docs/adr/0059-foreign-platform-jobs-do-not-poison-node-inventory.md). Shared-label configuration still requires canonical inventory and truthful capacities, and activation follows ADR 0015's observe/shadow/canary and rollback gates. Configuration validation alone does not prove job delivery.
