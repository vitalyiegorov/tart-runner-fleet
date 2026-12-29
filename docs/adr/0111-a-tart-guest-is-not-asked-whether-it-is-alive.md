# ADR 0111: A Tart guest is not asked whether it is alive

## Status

Accepted, 2026-12-28. Issue [#478](https://github.com/vitalyiegorov/tart-runner-fleet/issues/478),
whose crash is [#264](https://github.com/vitalyiegorov/tart-runner-fleet/issues/264). Ends the
per-tick probe of [ADR 0040](0040-a-guest-that-stopped-answering-is-not-running.md) on Tart nodes.
Container nodes keep it.

## Context

Every tick, the fleet ran `tart exec <vm> true` in each running guest. That command uses the guest's
vsock device. After a few hundred connections, Apple's Virtualization framework traps and the VM is
gone, with its job. Two identical loaded guests were compared on 2026-11-03: the one probed every
five seconds died after 23 minutes, the other was alive when it was stopped at 45. The Mac mini and
the MacBook have run with `guestLivenessRefusals: -1` since. A new installation did not.

The probe could not do its own work on Tart either. ADR 0042 measured that a dead guest inside a
running VM classifies `unknown`, exactly like a saturated one. What the probe did report was the VM
crash it had caused, and the power reading finds that without it.

Issue #478 proposed to connect to the guest's SSH port instead. That was measured on a scratch guest
on the Mac mini (macOS 26.5, tart 2.32.1, kernel 7.0) whose kernel was panicked through
`/proc/sysrq-trigger` with `kernel.panic=0`:

| Question | Healthy, two busy loops | Panicked kernel |
|---|---|---|
| `tart exec <vm> true` | under 1 s | no answer |
| `ping` | answers | **answers** |
| TCP connect to port 22 | 30 ms | **30 ms** |
| SSH banner after the connect | 40 ms | none in 8 s |

A panicked Linux kernel goes on serving interrupts, so it answers pings and completes TCP
handshakes. The proposed probe would have called this guest alive. Only the missing banner tells the
two apart, and a guest too busy to answer in time has no banner either.

## Decision

**A Tart node wires no guest probe.** A node states once whether it may run commands in a guest that
has a job, and the probe, the traffic sample and the refusal log all follow it. Nothing the fleet runs
on a tick talks to a running Tart guest. What it reads there comes from the host: `tart list`, the
VM's configuration, and the interface counters of
[ADR 0080](0080-a-guest-reports-the-bytes-its-job-moved.md). The `tart exec` calls that remain happen
only while a guest is made: waiting for its boot, checking its cache route, starting its runner.

A Tart node updated by hand can still hold a reclaim that the probe had started. The VM's power settles
it, as for every stopped VM: a VM that is off is removed, and one that runs goes back to its job.

`guestLivenessRefusals` and its two companions stay valid on every node, and have no effect on a Tart
node. A configuration that states `-1` there needs no change.

## Considered and not done

- **The TCP probe from the issue.** It answers "alive" for the only death this mechanism was built for.
- **Reading the SSH banner.** Silence is the same for a dead and for a saturated guest, which ADR 0040
  calls `unknown` for good reason. Telling them apart needs a new, much longer bound, for a gain of a
  few minutes over GitHub's own timer. From a LaunchAgent, macOS may also ask the person at the Mac for
  permission to reach the local network, and refuses the connection until they answer.
- **A slower `tart exec`.** The crash counts connections, so this moves it to longer jobs.
- **Removing the mechanism.** On a container node the same command has no vsock under it, and a stopped
  container refuses it at once.

## Consequences

A Linux guest on Tart lives as long as its job by default.

A dead guest that Tart still calls running is noticed as it was before: GitHub fails the job after
about sixteen minutes, and the profile's occupancy budget ends the hold if GitHub never does and the
budget is not turned off. A base image with
`kernel.panic = 10` ([Linux base image](../LINUX_BASE_IMAGE.md), section 4b) reboots instead of
hanging. A crash of the VM process is a power reading ([ADR 0042](0042-a-destructive-premise-must-be-corroborated.md))
and was never the probe's to find.

`fleet doctor` keeps its `guest liveness` line. On a Tart node it has nothing to report.

There is no schema, migration or API change.
