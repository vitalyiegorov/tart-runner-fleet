# fleet operator contract

`fleet` is the bounded control-plane client for operators and agents. Status
commands use a private Unix socket owned by `fleet` and never read SQLite.
Mutations are limited to explicit, guarded scale-set provisioning,
production-generation adoption/update, and dead-letter discharge; arbitrary Tart,
GitHub, shell, and SQL passthroughs do not exist.

## Commands

| Command | Purpose |
| --- | --- |
| `status` | Complete controller, host pressure/admission, queue, instance, observation, and operation summary |
| `queues` | Jobs and oldest age by bounded profile, by scope, and by priority tier when one is declared |
| `instances` | VM count, vCPU, and memory by bounded profile |
| `operations` | Retrying and dead durable-operation counts, the bounded failure code and worst attempt count for anything not progressing, and the identity of each parked dead letter |
| `operations discharge` | Close one dead-lettered cleanup an operator has established can never complete; optionally retire the phantom instance row and its stopped VM |
| `observations` | Scheduler observation freshness and age |
| `health` | Liveness and readiness probes |
| `doctor` | Deterministic API, liveness, readiness, queue SLO, empty exits, image signals, occupancy, reservation, drain progress, guest liveness, runner version, image tools (ADR 0079), parked scale sets, session yield, membership (ADR 0063), policy declaration, and metrics checks |
| `metrics` | Raw Prometheus exposition |
| `traffic [--since 24h]` | Bytes each repository's workflow moved per profile, from each podman guest's own interface counters read at the end of its job, or, on Tart, from the host's counters for the guest's virtual NIC (unsampled guests have no row); per-job rows in `--output json` (ADR 0080) |
| `lost-jobs [--since 336h] [--config PATH]` | The jobs that GitHub gave up on because it stopped hearing from their runner, why, and whether the fleet is to blame. Reads the App key and asks GitHub about each failed job's run; needs `github.scopes` in the configuration (ADR 0113) |
| `config validate PATH...` | Decode and validate one configuration without starting the daemon; with more than one path, additionally check the cross-node rules |
| `config policy PATH...` | Print the load-bearing policy one node runs with; with more than one path, the keys on which they disagree |
| `image build` | Build the image that this machine's runners use, from pinned downloads: on a Mac the macOS base, checked in a clone; on Linux the runner container; an operator command that asks the daemon nothing ([`BASE_IMAGE.md`](BASE_IMAGE.md), ADR 0109, ADR 0114) |
| `scale-sets provision --config PATH` | Plan drift-free scoped runner scale sets; explicit guards are required to apply and persist IDs |
| `scale-sets audit --config PATH` | Read the scale sets GitHub holds for each configured scope and classify each as bound or parked; a parked set holding work is printed as evidence, and exits 5 only with `--strict` |
| `setup` | Make this Mac or Linux machine the one node of a GitHub organization or repository: App, configuration, image, runners and service. It asks at the terminal, continues after an interruption, and leaves an existing installation alone ([`INSTALL.md`](../INSTALL.md), [`INSTALL-linux.md`](../INSTALL-linux.md), ADR 0110, ADR 0114) |
| `uninstall` | Remove everything `setup` created. It refuses while one of its VMs or containers may be running a job |
| `update adopt` | Adopt one already-running exact generation and install its reboot-safe automatic updater |
| `update apply-latest` | Idempotently verify and apply the latest forward-only normal production release while idle |
| `cache-gate --listen ADDR --upstream URL` | Serve the write gate in front of a node's LAN Actions cache: pull-request saves are refused, cache calls go to the cache server and every other results call to GitHub (ADR 0078). `--identity-key PATH` proves the gate to a node that pinned its public key. `--metrics-listen 127.0.0.1:PORT` serves its byte counters on loopback (ADR 0080). `--npm-cache DIR` adds the read-only `/npm/` route, a read-through cache of `--npm-upstream` (npmjs by default) kept in that directory (ADR 0093). A long-running service, not an operator command |
| `version` | CLI build version |
| `api-version` | Machine API compatibility version |

The old `validate-config PATH` spelling remains a compatibility alias.

### Validating more than one node at once

A single path validates executable configuration for the local host. On macOS,
when macOS guests and `macosBurst.sharedDirectoryPath` are configured, the path
must exist and be a directory accessible to lookup by the validating user. Run
this command on the owning Mac as the daemon user. The daemon repeats this check
before opening state in every mode, including observe. The same check covers
`github.app.privateKeyFile`, which must be a file with mode `0600`, and `linuxSerialLogDirectory`,
which the daemon creates if it is absent. Lookup failures name the
field and path and exit `1`; the validator never creates or repairs directories.
With macOS guests enabled, the host's own macOS major must also be one this
fleet has validated to keep guest memory intact (below 27; [ADR
0072](adr/0072-macos-guests-run-only-on-validated-host-macos.md)). An unvalidated
or unreadable host version exits `1` and names `macosBurst.enabled`; the repair
is `"macosBurst": {"enabled": false}` on that node, which keeps its Linux guests.
Linux and disabled macOS configurations inspect neither share paths nor the host
version.

`config validate` accepts several paths for cross-node shape validation. Each is
decoded and checked without inspecting remote host paths, and then two
rules that are knowable only when every node is in hand are applied across the
set ([ADR 0034](adr/0034-a-node-serves-the-scale-sets-it-owns.md)):

- **Guest-capability parity.** For any label advertised by more than one node,
  every capability a scale set requires behind that label must be declared by
  every node that advertises it, on the base image for that label's platform. A
  node that advertises a label without carrying what someone else requires behind
  it is the 2026-08-04 incident: a job that fails deterministically on one node
  and passes deterministically on another, which presents as flakiness in a
  repository this fleet does not own.
- **One owner per scale set.** A `(scope, scale-set name)` pair may appear in
  exactly one node's configuration. GitHub enforces the same thing with a `409`,
  but only after two daemons have started evicting each other.

`self-hosted` is excluded from the parity rule: this codebase requires it of
every scale set, so it carries no routing information and comparing through it
would demand that every node in a deliberately heterogeneous fleet declare every
capability in it.

```sh
fleet config validate config/nodes/mac-mini.json config/nodes/geekom.json
fleet config validate --output json config/nodes/*.json
```

A single path prints `configuration is valid: PATH` and the JSON object
`{"valid": true, "path": "PATH"}`, exactly as before. Several paths print one
line per configuration plus a summary, and the JSON object carries `paths`
instead of `path`. Cross-node failures are written to stderr, one per line, and
exit `1`.

### Comparing what two nodes are configured with

`config policy` answers a different question from `config validate`: not "is this
file legal" but "what does this node actually decide with". It prints the
bounded, credential-free projection of the effective configuration that
[ADR 0053](adr/0053-a-node-declares-the-policy-it-runs-with.md) defines — the
same object a running daemon publishes as `data.policy` — with `policyDigest`
identifying the set.

Each path is **either** a node configuration **or** a `fleet status --output
json` document, recognised by the presence of `data.policy`. That is what makes
the comparison possible without SSH and without file access: copy each node's
status document out and diff them.

```sh
fleet config policy ./state/fleet.json
fleet config policy ./state/fleet.json /path/to/peer-fleet.json
fleet config policy ./node-a-status.json ./node-b-status.json
```

One path prints the policy as JSON and exits `0`. Two or more print one row per
disagreeing key — the key path, then one column per node — and exit `5`; nodes
that agree print `no policy drift across N nodes` and exit `0`. Anything that
cannot be read or parsed exits `2`, because a diff that could not read one side
has not established agreement.

```
KEY                                 ./state/fleet.json  /path/to/peer-fleet.json
macosBurst.mixedPlatformAdmission   true                false
1 policy key disagrees across 2 nodes
```

A key one node does not project at all reads as `absent`, never as `false`: a
missing key and a stated `false` being indistinguishable is the whole of issue
#304. Within one release they cannot differ — every projected key is always
published — so `absent` means the two nodes are running different releases.

Human `fleet status` prints `policy <digest-prefix>` and `fleet doctor` carries a
`policy` row with the same digest. The row is informational and never fails on
its own: a digest is an identity, not a judgement, and no single node can know
whether its own policy is the right one.

## Common flags

- `--endpoint unix:///absolute/path/fleetd.sock`: local admin endpoint. Connection
  flags may be placed before or after a remote command; the default uses the
  private platform configuration state directory.
- `--timeout 5s`: bounded request timeout; maximum 30 seconds.
- `--output table|json` or `-o`: human table or stable machine JSON.
- `--require-ready`: make `status` return exit 5 when readiness is false.
- `--require-healthy`: make `status` return exit 5 when the daemon is not
  healthy — ticking, store writable, observations fresh or stale only because
  this node withdrew its sessions (ADR 0052). A node under host pressure fails
  `--require-ready` and passes this; it is what the update transaction gates on.
  Against a daemon older than ADR 0052 it reads `ready`, which is stricter.

The HTTP compatibility endpoint is accepted only for literal loopback IPs.
HTTPS, DNS names, remote IPs, URL credentials, query strings, and fragments are
rejected.

## Output rules

- stdout contains requested data only; stderr contains diagnostics only.
- JSON timestamps are UTC RFC3339 and all list fields are arrays, never `null`.
- Human rows and JSON arrays are deterministically sorted by bounded profile or
  observation name.
- Human status shows free disk, reclaimable memory, swap with the page-out rate
  that qualifies it, CPU idle, load, and the latest admission decision; JSON and
  Prometheus expose the same units. Swap reads `13593 MiB (paging 0/s)` for
  a measured rate. A measured rate below `swapOutPagesPerSecond` leaves the
  swap guard open even if swap is above the ceiling. The CLI shows
  `(paging unmeasured)` when it cannot calculate a rate. With an unmeasured
  rate, swap over the ceiling blocks on its own only if the host reports no
  memory stall reading.
  Hosts with Linux PSI show the stall, as in
  `8191 MiB (paging 50/s, stall 0.54%)`. When the rate is unmeasured or in the
  band from `swapOutPagesPerSecond` up to (but below)
  `swapOutHardPagesPerSecond`, swap over the ceiling blocks on a host with a
  stall reading only when the stall reaches `memoryStallPercent` (ADR 0102).
- The JSON compatibility promise is identified by `apiVersion: fleet.v1`.
- Tables use compact ages for reading; automation must use numeric age fields.
- No token, private key, JIT configuration, operation payload, or unbounded
  backend error is part of the API.

### Auditing the scale sets GitHub holds

`scale-sets audit` is the read-only answer to a scale set that exists on GitHub
and that no daemon polls. GitHub routes a queued job to exactly one matching set,
marks it assigned, and then offers it to nobody else — so a parked set holding
work is work that will never run, and no signal a node publishes about the sets
it *serves* can see it ([ADR 0054](adr/0054-a-parked-scale-set-is-audited-not-trusted.md),
issue #164).

```sh
fleet scale-sets audit --config ./state/fleet.json
fleet scale-sets audit --config ./state/fleet.json --output json
fleet scale-sets audit --config ./state/fleet.json --strict
fleet scale-sets audit --config ./state/fleet.json --endpoint unix:///path/fleetd.sock
```

A **bound** set — one this node serves — is judged too, and it is a verdict
rather than evidence: GitHub reporting assigned jobs and busy runners with no
registered runner, while this node holds no instance for the set and the reading
has stood longer than `timeouts.boot`, exits **5** with or without `--strict`
and names `fleet scale-sets recreate` as the remedy (issue #336,
[ADR 0056](adr/0056-a-stranded-bound-scale-set-is-recreated.md)). The instance
count and the age of the reading come from the daemon on this node, which
`--endpoint` reaches; with no daemon to ask, the command reports those sets as
**unjudged** rather than guessing either way.

Each `--output json` row also carries the `labels` GitHub lists the set as
advertising. The daemon reads the same labels from its own audit to prove a
sibling-only alias (`linux-go-4x8` served only by the Macs) foreign under strict
routing (issue #410).

### Recreating a stranded scale set

`scale-sets recreate` is the guarded remedy for a bound set GitHub holds stale
counters for. It refuses a set the configuration carries no id for — there is no
object to replace — and it is resumable: a second run after an interrupted one
deletes nothing that GitHub no longer holds and adopts a replacement already
created under the same name. If the configuration cannot be written after the
replacement exists, the new id is still printed, because binding it by hand is
then the only way forward. It deletes the named set, provisions a replacement with the same
name, labels and runner group, and writes the new id into the configuration
atomically. It is refused without the exact token and a reason, refuses a name
the configuration does not carry (exit 3) or that more than one scope carries
(exit 6, until `--scope` names one), and refuses a replacement that came back
with the same id (exit 6 — the delete did not take).

```sh
fleet scale-sets recreate trf-budgie-linux-amd64-4x8 --config ./state/fleet.json \
  --confirm recreate-scale-set --reason "stranded bound set, #336"
```

```
budgie	linux-4x8	trf-budgie-linux-amd64-4x8	17 -> 19
restart the daemon so it binds scale set 19; this command does not restart it
```

It does not restart the daemon: binding the new id is a service action with its
own evidence. The jobs assigned to the deleted set are lost with it.

### Retiring a scale set left at a scope's former configUrl

When a scope's `configUrl` changes — typically a `repository` scope becoming an
`organization` scope — `scale-sets provision --apply --write` creates the new
sets at the new URL, but the old sets stay registered at the old URL with the
same labels and nothing listening. GitHub can assign jobs to them, and never
reassigns a job. `scale-sets retire` removes one such set (issue #475,
[ADR 0090](adr/0090-a-scope-kind-change-retires-its-old-scale-sets.md)):

```sh
fleet scale-sets retire trf-rnw-linux-amd64-2x4 --config ./state/fleet.json \
  --scope rnw-community --from https://github.com/rnw-community/rnw-community \
  --confirm retire-scale-set --reason "repo scope moved to org, #475"
```

```
rnw-community	trf-rnw-linux-amd64-2x4	https://github.com/rnw-community/rnw-community	23 retired
```

Every guard fails closed and nothing is deleted on a refusal:

- the exact token and a non-empty reason, otherwise exit 6;
- `--scope` and `--from` are required (exit 2), and `--from` must be an HTTPS
  GitHub configUrl naming one organization or one owner/repository (exit 2);
- `--from` must differ from every configured scope's current `configUrl`,
  however it is spelled (case, trailing slash, an explicit `:443`), so no set
  this node binds can ever be named (exit 6);
- the scope must exist (exit 3), must still carry `NAME` with an id, and its
  current `configUrl` must hold that exact id — the replacement is provisioned
  and written (exit 6);
- the set must exist at `--from`, otherwise exit 3. A repository `--from` has
  only the default runner group, so it is looked up there; an organization
  `--from` is looked up in the scope's `runnerGroup` (default when unset);
- its id must not be carried by any scope in this configuration (exit 6);
- GitHub's live counters for it must read zero assigned jobs, running jobs, busy
  runners and registered runners (exit 6); counters that cannot be read are
  uncertain, never zero (exit 6).

The configuration is never written and nothing is restarted. Run it from the
node that owned the old set, after that node has restarted onto the new scope.

```
suuudokuuu	1	trf-sudoku-builder	bound	assigned=0	busy=0	registered=0	idle=0
suuudokuuu	7	trf-sudoku-builder-studio	parked	assigned=2	busy=2	registered=0	idle=0
```

| Exit | Meaning |
| ---: | --- |
| 0 | The audit completed. Findings, if any, are printed on stderr as evidence |
| 4 | The audit was unavailable or could not produce a trustworthy result — GitHub unreachable, the App credential missing, or an answer too uncertain to classify. **Never read as a pass** |
| 5 | A **bound** set is stranded — GitHub holds work for it, no runner is registered, this node holds no instance and the reading outlived `timeouts.boot` (ADR 0056). With `--strict`, also: a parked set holds assigned jobs or busy runners with no registered runner |

**The PARKED half of this command produces evidence, not a verdict.** Under
[ADR 0034](adr/0034-a-node-serves-the-scale-sets-it-owns.md) a sibling node may
legitimately own the set, and this command cannot read a sibling's configuration,
a sibling's queue, or the freshness of GitHub's per-set counters. On 2026-09-21
three sets bound on the mac mini read `assigned>0 busy>0 registered=0` from the
Linux node while their jobs were simply queued behind the mini's own capacity,
and the Linux node's OWN bound set read `assigned=4 busy=4 registered=0` with an
empty local queue. A genuine stranding and an ordinary backlog are the same
reading from one chair, so the default exit is `0`: run the audit on EVERY node
and act only when the same set shows work from all of them. `--strict` exits `5`
on a finding, for an operator or script that has already done that and accepts
the false-positive risk.

The BOUND half is a verdict and exits `5` on its own (ADR 0056): a set this node
serves is one whose queue, instances and reading-age are all this node's own,
which is exactly what the parked case lacks. The instance count behind it is per scale
set, not per profile, because every node binds one profile to several sets.

The cost is bounded: one listing per scope, plus one read per set whose listing
carried no statistics. There is no polling loop. The authority daemon
runs the same audit every `github.parkedScaleSetAuditMinutes` (default 15, `0`
disables) and publishes it as the `parked scale sets` doctor row, the
`parkedScaleSets` status section and the `fleet_parked_scale_set_assigned_jobs`
and `fleet_parked_scale_set_busy_runners` metrics.

## Exit codes

| Code | Meaning |
| ---: | --- |
| 0 | Successful and, when required, healthy |
| 1 | Local operation/configuration failure |
| 2 | Invalid command or flags |
| 3 | Requested bounded resource not found (e.g. an unknown dead letter) |
| 4 | Daemon unavailable, timeout, canceled request, or invalid API response |
| 5 | Coherent degraded/not-ready state |
| 6 | Unsafe or failed precondition, including every guarded-mutation refusal |

## Agent examples

```sh
fleet status --output json
fleet status --require-ready --output json
fleet doctor --output json
```

Exit 4 and 5 are evidence, not permission to assume zero demand or delete VMs.

## Mutation boundary

`image build` creates one image and needs no confirmation, because it changes nothing
that exists: it stops if the name is taken, and it deletes only what is in its own directory,
`$TART_HOME/fleet-image-build` (on Linux, only the containers and the Ubuntu base of its own build).

`scale-sets provision` is plan-only unless `--apply --write`, an exact
confirmation phrase, and a non-empty reason are supplied. `update adopt` and
`update apply-latest` likewise require distinct exact confirmation phrases and
preserve controller mode, readiness, checksums, and rollback.

Every `update` subcommand takes `--root`, `--state-dir`, `--launch-agents-dir`,
`--config`, and `--endpoint`, and their defaults are this node's install layout:
`~/Library/Application Support/tart-runner-fleet` and `~/Library/LaunchAgents`
on macOS, `$XDG_DATA_HOME/tart-runner-fleet` and
`$XDG_CONFIG_HOME/systemd/user` elsewhere. `--domain` names the per-user service
manager, and the release transaction accepts only a launchd target
(`system`, `gui/<uid>`, `user/<uid>`, `pid/<pid>`): it swaps generations with
`launchctl` and lints with `plutil`, so on a node whose service manager is
`systemd --user` it refuses rather than half-applying a generation. That node
uses the manual bridge in [`OPERATIONS.md`](OPERATIONS.md).

`operations discharge` requires `--confirm discharge-dead-letter` and a non-empty
`--reason`, and is refused unless the daemon runs in authority mode. It reaches
exactly one durable row and, only with `--reap-instance`, exactly one owned VM
whose ownership and stopped power state are freshly re-observed. It never stops a
running guest and never removes a VM the controller does not own. It is the one
narrow exception to "no VM deletion", and it exists because a GitHub registration
that can never be released leaves no other permitted remedy — see
[`docs/OPERATIONS.md`](OPERATIONS.md). Generic `exec`, SQL, unqualified VM
deletion, and backend passthrough commands remain permanently out of scope.

```sh
fleet operations --output json | jq '.deadLetters'
fleet operations discharge --operation op-ID --instance trf-ID --reap-instance \
  --confirm discharge-dead-letter --reason "operator reason"
```
