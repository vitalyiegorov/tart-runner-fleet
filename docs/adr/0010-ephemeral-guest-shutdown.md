# ADR 0010: Power off a guest when its ephemeral runner exits

## Status

Accepted

## Context

GitHub removes an ephemeral runner after one job. A delayed or missing broker
completion event can therefore leave a healthy Tart guest running after its
runner listener has exited. The runner no longer appears in GitHub, but the VM
continues to reserve CPU, memory, a profile slot, and host-mode exclusivity.
Controller-side ownership recovery cannot safely infer that a running guest is
idle and must not delete it merely to recover capacity.

## Decision

The secret-safe guest bootstrap helper starts `run.sh` beneath a fixed detached
supervisor. When the runner exits, the supervisor requests a non-interactive
guest shutdown with `/usr/bin/sudo -n /sbin/shutdown -h now`. Runner, shell,
sudo, and shutdown paths are validated executable paths; dynamic values remain
positional arguments, and the JIT configuration remains environment-only.

The VM power transition is the authoritative lifecycle signal. Existing fresh
Tart inventory, exact GitHub runner absence, durable drain, deregistration, and
owned deletion then converge through the controller's retry-safe cleanup state
machine. Active runners are never interrupted, and unknown or still-running
guests remain fail-closed.

Every immutable Linux and macOS base must install the bootstrap binary from the
same verified fleet release as the controller. A controller update alone does
not mutate immutable bases; base rollout is an explicit idle-fleet operation
with the previous base retained for rollback.

## Consequences

Lost completion messages no longer create invisible capacity leaks. Cleanup
remains ownership-safe and event-driven instead of relying on destructive host
scavenging or time-based guesses. Base-image release parity becomes a required
upgrade invariant and is observable during operational audits.

## Amendment 2026-08-25: a guest with no power switch is told so (issue #273)

The mechanism above — `systemd-run --scope`, then `sudo -n /sbin/shutdown -h
now` — describes a virtual machine, and until node B every guest was one. A
rootless Podman container is not: it has no init system to place the runner
under and no machine to power off. Both halves of the mechanism fail there, and
the first fails in the worst available way. `/usr/bin/systemd-run` and
`/sbin/shutdown` are present in the geekom runner image because `playwright
install-deps` pulls the systemd package, so the launcher's existence probes pass
and `systemd-run --scope` then exits with *"System has not been booted with
systemd as init system (PID 1)"*. The supervisor never writes its readiness
marker, and the operator reads a bootstrap-stage failure that names nothing.
Removing systemd from the image inverts the failure instead of repairing it: the
probes then fail and the launcher refuses to start at all.

**The guest is told what it is; it does not guess.** `internal/daemon` is the one
package that knows which backend it wired (ADR 0034), so it is the only place
that can answer, and it answers on the argument vector it already assembles:
`podman exec -i <name> /usr/local/libexec/tart-runner-fleet-bootstrap
--container`. A guest invoked without the flag is a virtual machine, and every
sentence of the record above applies to it unchanged — which is what keeps this
amendment a no-op for node A and for every image built before it. Inferring the
answer inside the guest, from PID 1 or from the binaries on disk, was rejected
for the reason the incident demonstrates: what a guest can observe about itself
is what its image happened to install, and that is not the same question.

**In a container, the runner's exit is the whole of the teardown.** The
supervisor becomes the runner rather than outliving it to press a switch that
does not exist, and no `sudo` or `shutdown` path is required, probed, or read.
What this record asks of a VM's power transition — that an exited ephemeral
listener stop holding capacity — the container path takes from the daemon: the
same durable drain, deregistration, and owned deletion stop and remove the
container. The invariant is unchanged; only the actor that carries it out is.
The one-shot rule is likewise untouched: a container is created and never
adopted (ADR 0034, amendment 2026-08-04), so no guest of either kind serves a
second job.

**Evidence.** `internal/guestbootstrap` proves both shapes on every commit: a
container guest starts with no wrapper and no poweroff tools present, and the
same launcher still refuses a VM guest that is missing either. The end of the
chain — the real helper starting a real runner inside a real rootless container
— is `TestPodmanBootstrapsARunnerInAContainerWithNoInitSystem` in
`tests/integration`, opt-in behind `scripts/podman-smoke.sh` because CI has no
container runtime. That test is the gap this incident exposed: the smoke suite
passed on the container node and the first real job still failed, because
nothing in it had ever launched a runner.

## Amendment 2026-12-30: a container gets one runner configuration (issue #617)

A container stays up after its runner exits, so the one-shot rule needs a check there. The
controller can stop between handing a guest its configuration and writing that down. If the
runner finishes a job before the controller is back, the retried provision found a ready
guest, registered a second runner and started it in there. GitHub can't tell a used guest from
an unused one: it answers the removal of a runner that is gone like that of an idle one.

**The fleet's own row decides.** The runner ID is stored before the guest gets its
configuration (ADR 0115). A retry that finds one in a container, and gets that runner removed,
drains the container and lets its job have a new one. The one exception is a guest that refused
its capability check: it did so before it read the configuration, so its ID is cleared and it is
used again. Virtual machines are used again as before, because they power off with their runner.

**The drain** is the one for a stalled provision (ADR 0067), and it asks GitHub again before it
stops anything. With a runner ID only that answer counts: the fleet's record may still name a
job whose completion was lost, and would hold the container for hours.

**The price** is a new container after each bootstrap that failed or got no answer in time.
A container starts in seconds, and its job waited for a new registration before too. Each one
counts as a guest that ended without a job, so from the third on the job is held as in ADR 0094.
That bounds the loop when a bootstrap always fails, and `fleet doctor` shows it. For a guest that
helps another node, the pause between helps does that (ADR 0115).

**Rejected:** asking the guest for the log that GitHub's runner writes for each job. The job
runs as the same user and can delete it, and the fleet trusts no answer from a used guest.
