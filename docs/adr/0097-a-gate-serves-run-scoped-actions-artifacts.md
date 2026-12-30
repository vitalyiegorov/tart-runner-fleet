# ADR 0097: One gate owns the fleet's run-scoped Actions artifacts

## Status

Accepted for issue #509, with council corrections tracked by PR #510.
Implementation is default off; deployment and promotion are separate tasks.
Amends ADR 0078 decision 2 and ADR 0034's no-cross-node-artifact-path rule.


## Context

GitHub's accrued artifact GB-hours can block every CreateArtifact. The E2E
Build -> seven test lanes handoff needs storage independent of that quota.
Falcondev v9.8.0 (the pinned image), latest release v10.0.0 and researched
upstream HEAD implement cache, not artifact storage. GitHub places sibling
jobs across sites; local scheduling does not provide run affinity.

## Decision

### One owner; forwarding has no artifact state

The gate on **ubuntu-vitalii, site B**, owns the only artifact database.
Omarchy forwards every artifact RPC and blob PUT/GET to that owner. Mini and
MacBook Linux Tart guests already reaching Omarchy follow that route too.
There are no site/node artifact stores, peer lookups, owner discovery, ID
merging, replication, fallback fetches or scheduler changes. Site A's roughly
2 MB/s uplink is an accepted transfer cost, not a reason to choose storage.
This single-owner data path is the narrow exception to ADR 0034. Cache and
npm retain their existing placement and authorization rules.

Serve the five JSON ArtifactService Twirp RPCs and Azure block PUT/block-list
commit/signed ZIP GET protocol in the existing Go gate. Do not replace the
cache backend or add a general Azure API. Use the existing SQLite dependency:
metadata and bounded blob blocks live in one private database, separate from
fleet.db, so finalize is one FULL-synchronous publication transaction without
a filesystem/index split. Stable AUTOINCREMENT IDs are never reused; reject
IDs outside JavaScript's exact integer range. A name is unique per repo/run;
overwrite goes through delete. Retried same-job create, block PUT, block-list
commit and finalize are idempotent; repeated delete returns not-found.

### Authentication and scope

Only the owner verifies runtime JWTs. Forwarders pass bytes/Authorization
without decoding claims or applying cache's PR-write filter. The owner pins
RS256 and issuer https://token.actions.githubusercontent.com and gets keys
from that issuer's fixed /.well-known/jwks endpoint. It requires exp, validates
nbf, bounds key fetching/cache lifetime and unknown-kid retries, refuses
redirects, and ignores JWT-selected jku/x5u network locations. Key-unavailable
or store-unavailable is an error, never an empty list or GitHub fallback.

Use signed repository_id plus exactly one well-formed
Actions.Results:<backend-run>:<backend-job> grant. These are opaque backend
IDs, not numeric GITHUB_RUN_ID. Allow only configured numeric repository IDs.
No new audience requirement is invented: like the pinned cache verifier,
signature/issuer and the service-specific signed scope establish authority;
a generic workflow OIDC token without Actions.Results cannot authorize.
No live token inspection is required. Writes are isolated by their signed
backend run identity; reads also cover earlier attempts of the same GitHub run
(see the 2026-11-15 same-run reads amendment).

Create/finalize must match the caller's run and job. List authenticates the
consumer job. Sign/delete accept the stored producer job within that same
signed repo/run, because sibling jobs download one another's outputs. Names,
body IDs and database IDs never override that namespace. **PR jobs can write
and read their own run**, with no other-run/default-branch read permission.
This deliberately differs from cache: PR cache writes remain refused.

Blob URLs are transferable capabilities (15 minutes for reads, six hours for
uploads so a 20 GiB site-A transfer can finish), limited by artifact expiry,
object ID and read/write operation. A process-local domain-separated HMAC key
stays in memory; restarting invalidates outstanding URLs, and clients obtain
new URLs by repeating create/list/sign. No runtime JWT, URL signature or
runner credential is persisted or logged. An ID's immutable repo/run binding
prevents capability reuse across namespaces; possessing a read URL remains
possession of a credential, as with Azure SAS. Finalize checks ZIP size/hash.

### Retention and the shared write guard

Honor client expires_at (the SDK translates retention-days); cap at 72 hours
from create, default 72 hours when omitted/0. Reads never extend retention.
Expire abandoned staging after one hour without block activity. A minute
sweep and write-time cleanup reclaim expired records. At a default 20 GiB
logical cap, evict finalized objects by LRU, stable ID breaking ties. Include
staged/unreferenced blocks. Active downloads lease their records; eviction
skips them and delete retries rather than breaking the stream. No full ZIP
is buffered in memory; blocks are at most 16 MiB.

SQLite's hard page ceiling includes 1% proportional slack plus 8 MiB metadata
headroom above the logical cap, so overflow pages do not prematurely exhaust
a large store. SQLITE_FULL evicts one eligible LRU object and retries the
block insertion exactly once; other I/O failures remain explicit. Reject a
block larger than the entire cap before any eviction. Allocated free pages
are reused rather than continually vacuumed. Artifact writes reserve a fixed
three-block peak plus 1 MiB metadata, independent of database file size.
Deletion and pruning are not gated by that write reserve: reclamation must
remain possible at low space. Byte cap and physical reserve are distinct.

One synchronized budget per gate observes fresh filesystem available bytes
and the 5% free-inode floor, then accounts for concurrent artifact, signed
cache-upload/commit and npm writes. Unknown space refuses writes. Cache PUTs
stream unchanged using Content-Length-based reservations; unknown-length
bodies have a fixed 128 MiB bound/reservation. This preserves the client's
128 MiB single-shot uploads. The progress deadline covers the streaming
request and releases reservations on a stall. Only block-list commit and
finalize reserve the additional cache copy peak, which must be explicitly
configured to the sidecar's cache size cap (there is no 60 GiB default).
Npm reserves per streamed chunk through publication. Cache sidecars remain
loopback-only. write-budget-path must name the actual common filesystem;
owner/npm paths are checked for the same device. Operator proof that the
sidecar volume is on it remains required.

The default reserve is 60 GiB, at least the node's configured minFreeDiskGb.
ADR 0006's guest virtual capacity floor is unchanged. Admission alone does
not protect running writers. Guarded writes cannot spend their shared reserve;
unrelated host writers can still race filesystem observations, so this is
not a filesystem-wide hard quota. Low-space reads remain available. SQLite
may still refuse a deletion if the filesystem cannot create its journal;
never manufacture success or mutate fleet VM state to reclaim artifact space.

### Transport and guest origins

Existing fleet access is SSH through cloudflared; repository docs explicitly
keep cache payloads off cloudflared. There is no existing documented artifact
transport. The smallest addition is an operator-managed **SSH local forward**
from Omarchy loopback to Ubuntu's artifact-only loopback listener, over that authenticated,
encrypted SSH connection, with known-host verification, ExitOnForwardFailure
and server-alive limits. This is an artifact-only exception to the admin/health
transport restriction, not permission to tunnel npm or Actions cache data.

Forward mode therefore accepts only an explicit HTTP literal-loopback endpoint
with a port, intended for that local forward; no public plaintext upstream.
The owner exposes an additional `--artifacts-listen` loopback listener
(default 127.0.0.1:3021) serving only ArtifactService and signed artifact blob
paths. Every cache, npm, identity, health and other path there returns 404.
The SSH forward must land on this listener, never the whole :3017 gate; local
processes on the forwarding host therefore gain no cross-site cache path.
The gate does not create tunnels or manage SSH credentials. It returns an
explicit unavailable error if the forward is down, refuses redirects, and
never falls back to GitHub. Deployment must provision and verify this tunnel;
no host, unit or credentials have been touched by implementation work.

Signed blob origins must resolve to each guest's gate, not the Ubuntu owner's
private tunnel endpoint. The existing common origin
http://host.containers.internal:3017 works for Podman and the documented Tart
hosts mapping: each gate forwards the same blob namespace. No untrusted Host
or X-Forwarded-* field selects an origin or target. ACTIONS_RESULTS_URL stays
at the gate origin; its path is discarded by artifact v2.

### Clients, failure reports and rollback

Clients unable to reach a gate (unconfigured macOS Tart, roaming MacBook via
#446) keep GitHub unchanged. Explicit github-token downloads also bypass the
gate through REST. A producer on one storage system cannot supply a consumer
on the other; operators must verify handoff reachability before rollout.
There is no automatic bridge or fallback between those storage systems.

**Failure reports stay local too. No GitHub exception and no viewer.** Local
artifacts do not appear in GitHub UI, REST or gh run download. The action's
hardcoded artifact-url output is unusable for these IDs. This accepted limit
includes Playwright reports. Ordinary gate-reaching v4 workflow steps need no
change; GitHub REST tooling is not transparently compatible.

Default off preserves artifact passthrough. Removing owner/forward mode makes
leftover artifact-related flags inert with a warning, allowing rollback
without removing every associated option. Rollback: complete/drain affected
runs before disabling forwarding/owner or restoring prior executor.image /
Tart baseVm and gate config. Preserve owner storage and the serving routes
until existing consumers finish; changing routing mid-run loses access.
New direct uploads may encounter GitHub's original quota. No automatic
cutover, authority enablement, service installation or fleet.db migration.
Loopback metrics separate artifact transfer bytes from cache/results/npm;
operator capacity/eviction/write-refusal metrics document storage pressure.
No repo/run/job/name/signature metric labels.

## Amendment: release publication stays in the verified CI run

The former `main-release.yml` used a `workflow_run` event and an explicit
`github-token` download of `ci-release-<sha>`. Once CI uploads to the gate,
that REST consumer cannot see its candidate. GitHub artifact quota is already
exhausted, so moving the producer to a GitHub-hosted runner does not solve it.

Move the existing publish job into `ci.yml`, after `Required CI` succeeds.
It runs only on this repository's main pushes, with a job-scoped contents
write token, no checkout or rebuild, and the same production release
serialization group. Its tokenless download uses the runtime API in the same
run as the producer. Both jobs remain on fleet Linux runners; their artifact
routes must reach the same owner. This preserves the exact double-built CI
bytes, version identity, complete archive checks, checksums, and immutable
release publication. Other CI jobs retain read-only contents permission.
`Required CI` keeps its name and verifies the existing four blocking jobs;
publish failure makes the workflow fail without changing that branch gate.

Alternatives rejected: rebuilding from the same SHA alone does not attest
byte equality with CI, and adding an independently stored digest introduces
a second handoff. A draft release or OCI candidate adds credentials, cleanup
and durable storage before CI has finished. Same-run consumption removes the
cross-run mechanism and needs neither new storage nor paid runner minutes.

Audit: `release.yml` build/publish and `cache-rollout-canary.yml` seed/restore
already download within one run without a REST token. Coverage is upload-only.
There are no other workflow/script REST artifact listings, cleanup consumers,
or `gh run download` calls in this repository. Local evidence remains absent
from GitHub UI/REST as documented above.

Rollout: let existing main CI and Main Release runs finish before merging
this amendment, so removing the cross-run workflow does not strand an old
candidate. Merge before enabling artifact routing. Drain all candidate
producers and consumers before switching artifact routes in either direction;
do not rerun an old
cross-run workflow after cutover. After routing both handoff legs to the gate,
verify a new main CI run publishes both node archives before declaring rollout
complete. Until then, default-off uploads still face the existing GitHub quota.
Gate expiry/LRU can still evict a candidate:
fail closed and rerun the complete CI workflow to regenerate it, rather than
rebuilding only the publish job or mixing storage routes. A failed-jobs-only
re-run of publish reads attempt 1's candidate through the same-run reads
amendment; an artifact uploaded before that amendment still needs a complete CI
re-run. Every `linux-go-4x8` provider, and since #644 every `linux-go-2x4` provider, must
reach the same owner (the roaming MacBook, #446, must leave that label or reach
Omarchy) before routing is enabled. Enablement, rollback
proof and live release evidence remain separate operational tasks.

Owner's three questions: remove overengineering by deleting a workflow and
its REST handoff; reduce complexity by using the existing job dependency and
same-run artifact protocol; test the workflow contract in
`TestSuccessfulMainCIBuildPublishesItsVerifiedArtifact` and actionlint. This
changes workflow wiring, not a fleet policy or simulation state, so the fleet
simulation remains unchanged. No fleet.v1/API or database migration; no change
to observe/shadow or VM mutation authority.

## Deployment evidence still required

Provision the SSH local forward and verify its identity, routing, throughput
and failure behavior; agree byte budgets against real sidecar volumes/node
floors; prove guest-resolvable origins and the PR build -> seven lanes
handoff with byte identity and zero upstream artifact uploads. Verify rerun
behavior with pinned client versions. Test actual rollback. These are isolated
operational evidence tasks, not missing owner discovery or a new auth design.

## Consequences and owner's three questions

Remove overengineering: one store, existing process and SQLite dependency;
no discovery, peer fetch, viewer or new scheduler. Reduce complexity: one
verified repo/run predicate and one shared budget. Testability: deterministic
signed-token, protocol, persistence, expiry/LRU, forwarding and disk-pressure
tests exercise the new boundary; runtime/fleet safety policy is unchanged.
Observe/shadow and VM mutation authority limits remain intact.

## Council constraints and consequences

Network request bodies and RPC response writes never hold the SQLite mutex.
Capabilities are checked before bounded body reads, with no disk reservation
while waiting for the network, then object state/expiry is rechecked under
the mutex before persistence. Finalize hashes immutable committed blocks
outside the mutex under a lease; a finalized replay compares stored size/hash
without streaming. Slow transfers do not serialize unrelated run operations.

A non-blocking, store-wide 16-slot semaphore bounds buffered upload bodies
across both owner listeners: at most 256 MiB of block payload (16 MiB per
slot, excluding allocator and SQLite overhead). Block-list reads share the
same conservative slot weight. Acquire before reading/allocating a body and
hold through persistence, including time queued for the store mutex. Full
capacity returns 503 without reading or waiting, allowing SDK retry. Busy
HTTP/1 connections are closed so net/http does not drain an unread trickling
body before flushing the rejection. Failed
reads, rejected state/budget checks and successful writes all release their
slot. This memory bound is independent of the disk write reserve; a valid
write capability cannot admit unbounded trickling PUT buffers.
A separate store-wide 16-slot semaphore bounds downloads across both owner
listeners. GETs wait for a slot with request-context cancellation rather than
returning a busy 503, since download clients may not retry it. Admission is
before any block load or eviction lease; waiting holds neither a block buffer
nor the store mutex. Object state and capability expiry are rechecked after
admission. Completion, streaming errors, lookup failures and panics release
the owned slot. A cancelled waiter never releases another request's slot.
Network writes remain outside the store mutex. This caps active GET block
payload at 256 MiB, independent of upload buffers and SQLite/allocator overhead.

Storage gauges are refreshed at startup and on the existing minute prune
tick, not by full-table aggregates on each HTTP request.

There is deliberately **no per-run eviction quota**. Global LRU can evict an
active run's finalized artifact under cap pressure once no transfer lease
protects it. Size the owner cap for concurrent runs; own-run authorization
does not promise retention against eviction by other runs. No scheduler or
new run state is introduced to mask that tradeoff.

JWKS keeps a 30-second refresh limit with one immediate bonus refresh when
an unseen kid appears after keys were loaded. The bonus is bounded per
refresh window, not per arbitrary attacker-supplied kid. Existing verified
keys keep their original expiry on a failed refresh.

## Evidence and validation

Pinned cache image: v9.8.0, source `c866ae42315af2cb5e165a23a414228fd2fc035f`;
its [catch-all](https://github.com/falcondev-oss/github-actions-cache-server/blob/c866ae42315af2cb5e165a23a414228fd2fc035f/routes/%5B...path%5D.ts)
forwards artifacts. Latest researched v10.0.0
[`c829dd6f58b28b785e090dd938ec1e4ee7c477a2`](https://github.com/falcondev-oss/github-actions-cache-server/blob/c829dd6f58b28b785e090dd938ec1e4ee7c477a2/proto/cache.proto)
also implements only CacheService.

The v4 upload action snapshot
[`ea165f8d65b6e75b540449e92b4886f43607fa02`](https://github.com/actions/upload-artifact/blob/ea165f8d65b6e75b540449e92b4886f43607fa02/dist/upload/index.js#L3515-L3580)
locks artifact v2.3.2: JSON Twirp at ACTIONS_RESULTS_URL's origin with the
runtime bearer token, CreateArtifact -> Azure block PUT/XML block-list ->
FinalizeArtifact. Download snapshot
[`d3f86a106a0bac45b974a628896c90dbdf5c8093`](https://github.com/actions/download-artifact/blob/d3f86a106a0bac45b974a628896c90dbdf5c8093/dist/index.js#L2299-L2340)
lists with consumer IDs, signs with producer IDs and fetches ZIP bytes.
Explicit github-token inputs choose REST and bypass the gate. A real v2.3.2
SDK offline upload/list/download/digest/delete probe passed during initial
implementation; it introduced no repository npm dependency.

`internal/cachegate/artifact_council_test.go` records deterministic regressions
for #510's council findings, including stalls, large cache PUTs, page pressure,
reclamation, rollback, gauges and the artifact-only listener. Existing security,
SQLite fault, restart and split-site seven-lane replay tests remain in place.
No fleet.v1 or fleet.db migration and no observe/shadow authority promotion.

## Client protocol compatibility (issue #514)

CreateArtifact accepts protocol version 4 and version 7 ZIP uploads. Version 7
must send `"mime_type": "application/zip"`: the generated Twirp client uses
proto field names and serializes google.protobuf.StringValue as a JSON string.
Missing or other MIME types receive an explicit invalid_argument/400 because
raw non-ZIP uploads cannot use the existing ZIP download path. Unknown JSON
fields remain ignored. Storage, signed URLs, finalization and downloads are
identical for both versions; no database or fleet.v1 migration is needed.

Pin repository uploads to upload-artifact v6.0.0 (`b7c566a7`, protocol 4) so
this fix can pass CI before the gate is deployed. Keep download-artifact
v8.0.1 (`3e5f45b2`): it lists/signs the same artifacts and extracts the ZIP
response. The newer upload releases v7.0.0 (`bbbca2dd`), `043fb46d` and
`cf430e03` send protocol 7.

Owner's three questions: remove overengineering by sharing the existing store
and transfer path; reduce complexity with one version/MIME check and no new
state or configuration; test the incident through deterministic signed-token
HTTP replay, v4 retry identity and sibling download. This is a fleet defect at
the artifact protocol boundary, outside scheduler simulation state; existing
artifact fixtures generate the triggering state. Observe/shadow and mutation
authority limits remain intact. Deployment remains a separate operation.

## Amendment 2026-11-15 — shared pools and bounded block reads (#513, #511)

Storage admission compares filesystem identity, not file device ID:
btrfs subvolumes share capacity despite distinct devices and, on current Linux,
distinct `statfs` IDs. A shared device still proves one pool; otherwise only two
btrfs paths with the same read-only `BTRFS_IOC_FS_INFO` UUID do. `statfs` IDs are
never compared, because FUSE mounts all report zero. Unknown observations
and distinct pools remain refused. No new degraded-startup state is introduced;
allowing unrelated writers after budget setup fails would need a separate
admission rule and remains out of scope.

A bounded artifact block or block-list read gets an absolute 5-minute deadline,
sized for 16 concurrent 8 MiB toolkit blocks on a slow forwarding link. It stays
set while net/http drains an unread body after an early rejection.
Its progress wrapper cannot extend that deadline on trickling bytes. The existing
per-block download write deadline already bounds slow readers; cache/npm streams
keep progress deadlines. No server-wide transfer timeout or new option is needed.
The download-artifact digest bootstrap for #514 is retired after v0.1.918;
publishing again uses the action's default mismatch error.

## Amendment 2026-11-15 — reads cover every attempt of one GitHub run (rnw-community/mobile-ci#369)

GitHub issues a new backend run for every attempt, so "Re-run failed jobs"
could not download what an earlier attempt's job uploaded (budgie run
43712499361 attempt 4 missed attempt 3's finalized app). GitHub's own service
and Gitea's v4 implementation serve earlier attempts to a re-run.

The runtime token carries a signed `run_id` claim. A fleet probe on 2026-11-15
read only claim names and comparisons, never values. It showed that `run_id`
equals `GITHUB_RUN_ID` on attempts 1 and 2, while the `Actions.Results` run
segment changes. The owner verifies that claim as a canonical decimal string
within JavaScript's exact integer range and stores it with each artifact at
create.

- **Reads.** List returns the caller's backend run plus finalized artifacts of
  the same repository whose stored GitHub run equals the caller's, by ascending
  ID, so the toolkit's newest-by-ID choice picks the latest attempt.
- **Signing.** Sign may name another backend run only for such an artifact.
  Every other cross-run sign is refused with 403, whether or not the artifact
  exists.
- **Writes.** Create, finalize and block writes stay bound to the caller's own
  backend run and job. Delete stays bound to the caller's own backend run; as
  before, any job of that attempt may delete its sibling jobs' artifacts.
- **Missing claim.** A token without a valid `run_id`, and rows stored before
  this amendment (an empty GitHub run), keep attempt-only scope.
- **Migration.** It is in place: a defaulted `ghrun` column plus an index on
  `(repo, ghrun)`.

The read widening is narrower than GitHub's own rule, under which any job with
`actions: read` can download any run's artifacts.


## Amendment 2026-11-23 — a roaming Tart node forwards through its own gate (#446)

Knee-doctor job 137580595802 hit GitHub's artifact quota on the MacBook's
`trf-linux-4x8-b72723b2c49059cb`. The MacBook was off the home LAN, so the
2026-11-04 amendment to ADR 0078 moved the guest to GitHub, which this ADR had
accepted ("roaming MacBook via #446 keeps GitHub"). That left a producer on the
other storage system than its consumers, the split this ADR's rollout warns
against, and the GitHub quota it exists to avoid.

Decision: a Tart node may configure `cacheGate.roamingUrl`, the address at which
its guests reach the node's own forwarding gate, on port 3017, the port of the
owner's signed `--artifacts-origin`. When the LAN gate fails its proof, the
launch checks from inside the guest that its default route goes via that
address and that an unsigned blob read there gets the owner's 403 across the SSH
forward, then moves the image's `host.containers.internal` line to its address,
and only then points the results URL there. Anything short of that keeps the
GitHub fallback unchanged. A proven LAN gate returns a guest an earlier attempt
moved, or stops its runner.

pf, not the gate, sets the network boundary. The gate listens on `0.0.0.0`
because `bridge100` exists only while a VM runs, and it makes no authorization
decision for artifacts. A pf anchor that passes TCP 3017 only on `bridge100`
from `192.168.64.0/24` (and on loopback) is a required step before `roamingUrl`
is set. The gate starts only from one root LaunchDaemon that loads the anchor,
enables pf and checks both on every start before it binds, so no boot ordering
is assumed. OPERATIONS gives the rules, their check and the order: the binary,
then the forward and the guarded gate, the guest and off-host checks, and only
then `roamingUrl`; `roamingUrl` is removed before a binary rollback. The
roaming gate is the existing forwarding mode over the existing SSH local forward
to the owner's artifact-only listener, so allowlist, auth, retention and the
no-GitHub-fallback rule are this ADR's, unchanged. Its cache upstream is GitHub's
results service, which roaming guests used already; the gate's cache proxy now
sends the upstream's Host, harmless to the loopback cache server, which signs
from its own base URL. A roaming pull request's cache save is now refused, as on
the LAN.

Rejected: withdrawing the node's Linux labels while roaming loses that capacity
and needs a scheduler input the simulation does not model; routing roaming
guests to Omarchy's full gate would carry cache over the tunnel, which ADR 0078
and this ADR forbid.

Owner's three questions: no new process kind, tunnel or store; one optional
field, the GitHub fallback script with two optional arguments, one restore
script and one proxy constructor shared by both upstreams.
Off by default, so a release changes nothing until an operator configures it.
Tested by real-shell guest scripts (routed, forward down, no artifact route,
unreachable, another host's address, refused sudo, no override, restored and
failed restore on a retried guest), the owner's and the dead forward's answers
to the probe, config validation, daemon wiring, the doctor reason and the Host
test. This is lifecycle and gate wiring, not scheduler state, so the simulation
is unchanged. No fleet.v1 or fleet.db change; observe/shadow and VM mutation
authority are unchanged.

## Amendment 2026-12-21 — a refused write says it was the floor (#559)

From 2026-12-16 12:00 to 2026-12-17 15:30 UTC every `upload-artifact` from fleet
guests failed with `(503) Service Unavailable: artifact service: Service
Unavailable`. The owner on ubuntu-vitalii had 59.9 GB free against its 64.4 GB
(60 GiB) `--write-min-free-bytes`, almost all of it taken by a local Turborepo
cache. The guard did what this ADR says. The answer looked like GitHub's, so a PR
sat blocked for hours.

Decision: a refused reservation carries its cause, and the 503 the toolkit retries
stays. The message is `artifact store: disk below write floor (59.9 GB free <
64.4 GB)`, `write would cross the disk's write floor (… free, … pending, … floor)`,
`disk below its 5% free-inode floor` or `free disk space unreadable`, in decimal
GB as `df -H` prints. It reaches the guest on artifact RPCs, artifact blocks and
signed cache writes alike, and forwarding gates relay it unchanged. A forwarding
gate whose forward refuses the connection answers `artifact store: owner
unreachable through this node's forward`; an owner down behind a live forward still
answers the generic 503, since a closed stream cannot be told from a departed guest. Other 503s (busy slots, the logical cap) are
unchanged.

The loopback metrics add `fleet_cache_gate_write_free_bytes` and
`fleet_cache_gate_write_floor_bytes`, so free space can be compared with the floor
before writes fail. Free is read at scrape time and is absent when the disk cannot
be read, never zero. The node's `fleet doctor` does not carry this: the daemon
learns about its gate only through the identity proof, and the owner's disk is a
different process's observation. A doctor row would need a new transport or knob.

Not decided here: sending artifact calls to GitHub while the owner refuses writes
(that splits a run across storage systems, which this ADR forbids), and bounding
host build caches on ubuntu-vitalii.

Owner's three questions: no new state, knob, process or protocol; one error type
on the existing budget and two gauges on the existing listener. Tested by a replay
of the incident's figures through the owner, a block, a forwarding gate and the
cache route, each refusal's message, and the metrics with a readable and an
unreadable disk. Gate code only, so the simulation is unchanged. No fleet.v1 or
fleet.db change; authority limits are unchanged.
