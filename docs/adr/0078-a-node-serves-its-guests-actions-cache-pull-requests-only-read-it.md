# ADR 0078: A node serves its guests' Actions cache on the LAN; pull requests only read it

## Status

Accepted for the two podman nodes (omarchy, site A; ubuntu-vitalii, site B).
Issue #401, with the site diagnosis in #391; part of rnw-community/mobile-ci#273.
Tart guests (macOS and the arm64 Linux overflow) were out of scope here; see
"Not decided here". **Amended 2026-10-24 (issue #414):** the site-A arm64
Linux Tart guests (Mac mini, MacBook) read omarchy's cache through its gate;
see [Amendment 2026-10-24](#amendment-2026-10-24-site-a-arm64-tart-guests-share-omarchys-cache).
macOS guests remain out of scope. **Amended 2026-11-04 (issue #446):** a node
proves the gate is ours before each guest launch; see
[Amendment 2026-11-04](#amendment-2026-11-04-a-node-proves-the-gate-before-a-guest-trusts-it).
**Amended 2026-12-23 (issue #573):** the server
is v9.10.0; see
[Amendment 2026-12-23](#amendment-2026-12-23-the-server-fits-its-memory-limit-issue-573).
**Revisited 2026-11-05 (issue #489):** [ADR 0093](0093-the-home-site-reads-npm-and-public-git-through-the-gate.md)
adds a read-through npm cache behind this gate at the home site, on fresh measurements
of option (b)'s registry, and lets a podman node configure a gate for that alone.

## Context

Every ephemeral guest starts with no Gradle home, pnpm store or ccache
directory, so every job that wants one round-trips GitHub's Actions cache over
the WAN. Measured on 2026-10-22:

| | site A (omarchy, Mac mini, MacBook) | site B (ubuntu-vitalii, Mac Studio) |
| --- | --- | --- |
| ISP, public uplink | A1 Telekom, ~2.1 MB/s ceiling (1 and 4 streams alike) | T-Mobile AT, 12.3 MB/s |
| Upload to Cloudflare (neutral) | 1.8–2.1 MB/s (omarchy and Mac mini, both wired) | 12.3 MB/s |
| GitHub release-asset download | 6.3–9.0 MB/s | 96.7 MB/s |
| RTT to 1.1.1.1 (min/avg/max) | 16.8 / 34.7 / 325.6 ms | 5.2 / 11.0 / 22.2 ms |
| Path MTU to 1.1.1.1 | 1500 | 1500 |

The uplink is the bottleneck and it is shared: a 2.19 GB Gradle save takes
about 14.5 minutes at site A and about 3.7 minutes at site B, and mobile-ci#257
showed the slow guests in its benchmark were all on omarchy. Whatever a guest
saves at site A competes with every other upload the site makes.

## Options

**(a) A LAN Actions cache server.** `falcondev-oss/github-actions-cache-server`
implements GitHub's cache service (`actions/cache` v4+ and everything built on
it: `setup-node`, `setup-java`, `gradle/actions`, mobile-ci's own actions). The
runner must send cache calls there instead of to GitHub, which needs two
things: `ACTIONS_RESULTS_URL` in the runner's environment, and
`Runner.Worker.dll` patched so the job message's value does not overwrite it.
A patch only survives on a runner that never self-updates. This fleet already
guarantees that: every guest registers from a JIT configuration with
`DisableUpdate` set, and each base image declares the runner version it
carries (ADR 0041). The server verifies every runtime token's signature
against GitHub's JWKS and keeps GitHub's scoping, per repository and per ref.

**(b) Dedicated tool servers**: a Gradle HTTP build-cache node, ccache
`remote_storage`, a registry mirror. Each needs per-tool, per-consumer
workflow changes, and each needs a write credential handed to the jobs that
seed it. A same-repository pull request receives the repository's secrets, so
withholding that credential from pull requests needs a protected environment
in every consumer. It also does not remove the cost that was measured, which
is moving `actions/cache` tarballs: the registry is not the slow part of
`pnpm install`, and none of these replaces the Gradle home or Android SDK
caches mobile-ci saves today.

**(c) Read-only host mounts.** Gradle can read a dependency cache it does not
own (`GRADLE_RO_DEP_CACHE`), but pnpm's store and ccache's directory must be
writable, so they need an overlay per guest. Something outside the guests would
have to seed the host copy, and that is a build service of its own. It does not
reach Tart guests without a second mechanism.

(a) removes the measured cost for every consumer with no workflow change, and
it is the only option whose security model is GitHub's own. (b) remains a
possible complement for mobile-ci#269 (Gradle build cache and remote ccache);
it is not needed to fix #401.

## Decision

1. **One cache per node, colocated.** Each podman node runs the cache server
   as a rootless quadlet (`deploy/actions-cache/`), bound to loopback, with
   its data under `~/.local/share/tart-runner-fleet-actions-cache`. A site-A
   guest reading a site-B cache would cross site A's downlink and site B's
   uplink, through a Cloudflare tunnel. That is no faster than GitHub, so each
   site has its own cache. A node's cache shares fate with its runners: when
   the host is down, so are the guests that would read it.
2. **The guest reaches it through `fleet cache-gate`.** The gate listens on
   `:3017` because rootless podman's pasta network reaches the host as
   `host.containers.internal` through the host's own address, not loopback.
   It sends cache-service calls and the upload/download URLs the server signs
   to the server. It sends every other results-service call (artifacts, logs)
   straight to GitHub, so artifact uploads keep working while the cache server
   is down. It answers the server's management API, metrics and API docs with
   404, so those stay on loopback for the operator.
3. **Pull requests only read.** GitHub gives a pull-request job write access to
   its own `refs/pull/N/merge` scope, so behind the server alone a pull request
   could still store entries. The gate refuses `CreateCacheEntry` and
   `FinalizeCacheEntryUpload`, whatever the method, unless every write scope in
   the token's `ac` claim is a branch or a tag. A token it cannot read is
   refused. It reads claims without verifying them and uses them only to
   refuse. Anything it lets through is verified by the server exactly as if the
   gate were absent, so a forged token is refused here or rejected there.
   `pull_request_target` runs in the base branch's scope and can write, exactly
   as it can on GitHub's own cache; consumers must keep treating it as trusted
   code.
4. **The runner image is the node's existing image plus three things**
   (`deploy/actions-cache/Containerfile.runner`): `zstd`, the
   `ACTIONS_RESULTS_URL` → `ACTIONS_RESULTS_ORL` patch, and
   `ACTIONS_RESULTS_URL=http://host.containers.internal:3017/`. The build fails
   unless the stock name occurs and the patch removes every occurrence, so a
   runner release that moved the variable stops the build instead of shipping an
   image whose cache silently goes back to GitHub. The guest bootstrap keeps
   every image variable except `PATH`, `LANG`, `LC_ALL` and the JIT
   configuration, so the value reaches the runner and its steps.
5. **Bounded and restart-safe.** The server keeps its index in SQLite beside
   the payloads, so it survives restarts. It evicts least-recently-used entries
   past `CACHE_MAX_SIZE_BYTES` (per node, in docs/OPERATIONS.md) and deletes
   entries unused for seven days, as GitHub does. Scoping is per repository
   id; there is no per-repository quota, and only trusted refs write.

No scheduler, admission or daemon behaviour changes. Enabling the cache on a
node is a change to `executor.image` and two user units. Rolling back is the
reverse: restore the previous `executor.image` and restart the daemon. New
guests then use GitHub's cache again; running guests finish as they are.

## Consequences

- A node's first trusted run per key is cold, because the two sites do not
  share entries.
- A pull request no longer saves even to its own scope, so a re-run of the same
  pull request reads what the base branch seeded, not what its own first
  attempt built. mobile-ci already skips pull-request saves for exactly this
  reason.
- The runner patch must be re-checked on every runner bump. The Containerfile
  check makes that a build failure, not a silent fallback.
- The upload IDs the server signs are 10 random digits and the upload URL
  carries no token. A guest that guessed a trusted save's pending ID within
  that save's upload window could write parts into it. The search space is
  10^10 against windows of seconds, the guest is already running code its
  repository approved, and the entry stays scoped to that repository. This is
  recorded as residual risk and not mitigated.

## Not decided here

- **macOS Tart guests.** Patching the macOS base images is a base image
  rebuild (BASE_IMAGE.md) with its own validation on pony-labirinth and the
  iOS lanes. The arm64 Linux Tart guests were decided by the 2026-10-24
  amendment below.
- **Gradle build cache, remote ccache.** mobile-ci#269.

## Evidence

Unit: `internal/cachegate` pins the refusal table, fail-closed token parsing,
the operator-surface 404s, the cache/results split, and that a refused save
never reaches the server. Integration (omarchy, 2026-10-22, real server
v9.8.0 behind a dev gate, probed from a runner container on the pasta
network): a pull-request-scoped token got `403 permission_denied` from the
gate, a forged trusted token got `401` from the server's signature check, the
artifact service answered from GitHub, and `/metrics` got 404. The production
before/after measurement and the pull-request write test on the live fleet are
in #401.

## Amendment 2026-10-24: site-A arm64 Tart guests share omarchy's cache

Issue #414. The Mac mini and the MacBook run arm64 Linux Tart guests at site A,
on the same LAN as omarchy. Decision 1's one-cache-per-node rule exists because
a cache across sites crosses a residential uplink. A cache on the same LAN does
not, so these guests read **omarchy's** gate at `http://192.168.1.64:3017/`
instead of each Mac running its own server. Site A then has one warm cache, not
three cold ones.

What differs from a podman guest, and how the image provides it
(LINUX_BASE_IMAGE.md, "Tooling layers for the site-A Tart guests"):

1. **There is no image `ENV`.** A Tart guest is started through `tart exec`,
   and decision 4's "every image variable" does not exist for it. The base
   writes `ACTIONS_RESULTS_URL=http://192.168.1.64:3017/` to the runner's own
   `$HOME/actions-runner/.env`, which the runner loads into its environment at
   start. The `Runner.Worker.dll` patch is the Containerfile's, byte for byte,
   and has the same fail-unless-fully-replaced check. It was re-checked against
   runner 2.338.0: one stock occurrence, none after the patch.
2. **The server signs URLs for `host.containers.internal`.** That name only
   resolves on pasta. A Tart guest got
   `getaddrinfo ENOTFOUND host.containers.internal` on every save and restore
   while `ACTIONS_RESULTS_URL` itself answered `healthy` (canary run
   40108302496). The base therefore maps `host.containers.internal` to
   `192.168.1.64` in `/etc/hosts`. Cloud-init does not manage that file on this
   image, so the mapping survives a clone's boot.
3. **omarchy's firewall admits the LAN.** The operator opened `3017/tcp` to
   `192.168.1.0/24`. Only the gate listens there, and the server stays on
   loopback.

Consequences:

- **Shared fate with omarchy.** The gate also forwards artifact and other
  results calls (decision 2). When omarchy or its gate is down, a site-A Tart
  guest's cache calls *and artifact uploads* fail. Before this amendment, only
  omarchy's own containers had that dependency. Rollback is the same as for a
  podman node: point the node's `baseVm` back at the base that precedes the
  gate layer, and restart the daemon. The tool-cache-only base is kept for
  exactly that purpose.
- The pull-request write refusal, the token checks and the per-repository
  scoping are omarchy's, unchanged. No new write path exists.
- A runner bump means rebuilding this layer, as with the Containerfile.

## Amendment 2026-11-04: a node proves the gate before a guest trusts it

Issue #446. The site-A arm64 Tart guests carry
`ACTIONS_RESULTS_URL=http://192.168.1.64:3017/` in their image. The MacBook is a
laptop. Away from home, every cache and artifact call timed out and `main` CI
lost two attempts in a row. On a foreign `192.168.1.0/24` it is worse: bearer
runtime tokens go over plain HTTP to whoever holds that address, and poisoned
tarballs can come back. `/health` proves nothing, because anything can answer it.

Decision:

- **The gate signs a challenge.** `fleet cache-gate --identity-key PATH` keeps an
  ed25519 key it creates itself (mode 0600, never logged) and signs a fresh host
  nonce at `/.trf/gate-identity`, under a domain-separating prefix, because any
  guest can ask it to sign. The check bypasses proxies and refuses redirects.
- **A node pins the public key.** `cacheGate: {url, publicKey}` in its config.
- **Before each guest launch** the host asks, within 2 s. Only a valid signature
  leaves the guest alone. Anything else (a timeout, a wrong key, an old gate) is
  off-LAN, and the host rewrites the guest's `.env` over `tart exec` to
  `https://results-receiver.actions.githubusercontent.com/`. It rewrites rather
  than deletes: the patched `Runner.Worker.dll` ignores the job message's value,
  so a deleted override leaves the variable unset and breaks artifacts. If the
  rewrite fails, the runner does not start.
- **`fleet doctor` has a `cache gate` row.** It fails with `cache gate
  unreachable`, and no health or readiness check does, because a roaming node
  serving jobs is working as designed.

Why a signature and not an HMAC or a pinned gateway MAC. A MAC check is the
smallest, but it never speaks to the gate: a gate that is down still passes, and
a foreign network can present a copied MAC. An HMAC proves the gate, but every
node then holds a secret that can impersonate it, so a lost laptop means rotating
it everywhere, and the key needs a home and a delivery path on three hosts. A
signature costs the same code and verifies with a public value a node config can
hold in plain sight. Nothing is added to Infisical.

**Rollout order. It exists so that no step sends the home MacBook to the WAN:**

1. Release the binary. With no `cacheGate` in a node's config nothing changes:
   no probe, no rewrite. An older binary refuses a config that has the key, so
   the release comes first.
2. On omarchy, install the new gate unit and restart the gate only. Its first
   start creates the key and logs `identity public key`. Confirm the endpoint
   answers before going on, because a node pinned to a gate that cannot answer
   sends every guest to GitHub.
3. Add `cacheGate` to the Mac mini, which never roams, and restart its daemon.
   `fleet doctor` must read `verified` at once, since the daemon probes at start.
4. Only then do the same on the MacBook, while it is on the home network, and
   read the same row.

A failed row is never silent, and rollback is removing the key and restarting.

Consequences:

- Roaming saves use the WAN and count against GitHub's per-repository cache
  limit. budgie is at 9.97 GiB of 10, so a roaming save can evict other entries.
- The decision is made at launch. A job running when the network changes still
  fails, which is accepted.
- A verified gate is still spoken to over plain HTTP. The check says the node is
  on the LAN the gate is on; it does not encrypt that LAN.
- Rotating the key means repinning every node. Deleting it fails every check,
  which sends those guests to GitHub until they are repinned.
- `--metrics-listen 127.0.0.1:3019` now ships in the gate unit too (ADR 0080).


## Amendment: issue #509, artifact ownership

With artifact serving disabled, decision 2 is unchanged. When explicitly
configured under [ADR 0097](0097-a-gate-serves-run-scoped-actions-artifacts.md),
ArtifactService and its distinct signed blob namespace go to one Ubuntu owner,
served locally there and forwarded from other gates. Only that owner verifies
artifact runtime JWTs. PR cache saves remain refused; own-run PR artifact
uploads are allowed. All other results traffic still goes to GitHub.

## Amendment 2026-12-21: one lost probe does not move a guest (issue #538)

Macmini's daemon failed single identity probes while the gate answered SSH-run
`curl` in 3 ms, and each failure sent that launch's guest to GitHub's results
service. A workflow that mixed that guest with LAN guests lost its artifacts
(`Artifact not found for name: e2e-build`). The standing cause, macOS Local Network
privacy, was handled by proving a macOS node's gate through Apple's curl (#537);
the cause is logged since then too. What remained is that one slow or refused
probe still decided the launch.

Decision: a proof is up to three attempts, each under the existing 2 s timeout,
250 ms and 750 ms apart on the daemon's injected clock. Only the outcome is
published to the doctor row and decides the guest. Every failed attempt is logged
with the gate, the attempt number and the cause, which is the client's own error
(the dial error with the gate's address) and not the challenge URL. The launch's
deadline ends the retry early, and a retry is taken only if 20 s of that deadline
(`tartControlTimeoutSeconds`, 45 s by default) would remain for the fallback and the runner
bootstrap, checked before each wait and again after it in case the timer fired late,
so a short configured deadline keeps the single probe. A gate that is
really down costs a launch about 7 s, and a guest still goes to GitHub, or to the
roaming gate, exactly as before. The daemon's startup probe, which only seeds the
doctor row, stays a single attempt. The npm route's probe is not retried: its failure
costs a cold job, not a split artifact store.

The retry has a cost of the same kind on a roaming node off its LAN: each launch
spends up to about 7 s, not 2 s, and logs three warnings before its guest moves to
the roaming gate. That is accepted as the price of not splitting a run's artifacts
on the LAN, where the guests mix.

Rejected: a longer timeout, which delays every launch on a roaming node by the
same amount and does not help a refused connection; and caching the last verdict,
which would let a guest trust a gate that left the LAN since.

Owner's three questions: no new state, knob or protocol; one fixed schedule and
one loop in the daemon's existing probe. Tested by deterministic daemon tests (one
failure then proof, a gate that never answers, cancellation during the wait, a
short deadline that keeps one probe, a one-probe startup) and
a gate test that the logged cause omits the challenge. Lifecycle and wiring only,
so the simulation is unchanged. No fleet.v1 or fleet.db change; authority limits
are unchanged.

## Amendment 2026-12-23: the server fits its memory limit (issue #573)

On omarchy the kernel killed the v9.8.0 server at its 1536 MiB limit 447 times in 30
days, and eight times in 40 minutes on 2026-12-23. Cache calls in flight were cut off.

The same load was run against each version on omarchy under the shipped limits
(1536 MiB, 2 CPUs), with an empty data directory: ten parallel saves of 128 MiB in
32 MiB parts, then twenty restores with checked contents beside ten readers that stall.

| Version | Idle | Peak anonymous memory | Failed calls |
| --- | --- | --- | --- |
| v9.8.0 | 268 MiB | 1506 MiB | 0 |
| v9.10.0 | 235 MiB | 367 MiB | 0 |
| v10.1.0 | 2 MiB | 91 MiB | 0 |

v9.8.0's peak came during the saves and grew with the number of parts in flight, which
fits parts being held whole in memory. Each version was measured once, on a busy host.

Decision: pin v9.10.0 and keep the limits. A copy of omarchy's live cache went through
v9.10.0 and then v10.1.0: all 131 entries survived, and all 131 restored byte for byte
from v10.1.0. The migration is one-way for v9.8.0, so OPERATIONS.md backs the database
up first.

Rejected for now:

- **A higher memory limit.** It takes memory from guests and only moves the ceiling.
- **v10.1.0.** It uses the least memory, but its image has no shell and no `wget`, so it
  needs a new health probe, which is a new mechanism that v9.10.0 does not need. It is
  also only safe from a v9.10 database: from an older one it clears the storage. Behind
  the gate it refused forged tokens (401), and the gate's own refusals were unchanged,
  so the path stays open. v9.10.0 is the last v9 release, and the fix for corrupted
  BuildKit restores (upstream #315) is only in v10, so revisit this before a repository
  uses BuildKit's `type=gha` cache.

Owner's three questions: no new mechanism, state or knob; one digest changes. A test
pins the measured image beside the limits it was measured under. The simulation does
not model the cache server and is unchanged. No `fleet.v1` or `fleet.db` change;
authority limits are unchanged.
