# ADR 0104: Linux container guests rank below root-owned processes for the host OOM killer

## Status

Accepted, 2026-12-01. Issue [#548](https://github.com/vitalyiegorov/tart-runner-fleet/issues/548),
follow-up to [#546](https://github.com/vitalyiegorov/tart-runner-fleet/issues/546).
Extends [ADR 0103](0103-admission-keeps-a-swap-reserve.md) decision 4: job steps
still run at the daemon's own `oom_score_adj`, and this ADR lowers that value
with root-level setup the owner applies by hand on each Linux node. The fleet
stays rootless (ADR 0034).

## Context

ADR 0103 gave job steps the daemon's `oom_score_adj`, 200 for a systemd user
unit. That is parity, not protection. The kernel scores a process by its size
plus `oom_score_adj` thousandths of RAM plus swap, so on ubuntu-vitalii (69058
MiB of both) a guest at 200 carries about 13.5 GB of penalty and still dies
before a 7.8 GB `mysqld` at 0. A rootless process cannot go lower: the kernel
refuses an unprivileged write below the floor a privileged process last set
(`oom_score_adj_min`), and that floor is 100, from `OOMScoreAdjust=100` in
`user@.service`.

Evidence, read-only, 2026-12-01:

| | omarchy | ubuntu-vitalii |
| --- | --- | --- |
| systemd | 261 | 259 |
| RAM + swap | 27688 + 55375 MiB | 60866 + 8191 MiB |
| guest envelope (`envelope.memoryMiB`) | 16384 MiB | 28672 MiB |
| memory controller delegated | root, `user.slice`, `user-1000.slice`, `user@1000.service` | same |
| `memory.low` / `memory.min` | 0 at every level | 0 at every level |
| cgroup2 mount | `memory_recursiveprot` | `memory_recursiveprot` |
| fleet unit | `app.slice/tart-runner-fleet-authority.service`, `oom_score_adj` 200 | same |
| container cgroups | `user@1000.service/user.slice/libpod-<id>.scope` | same |
| `user@1000.service` | `OOMScoreAdjust=100` | same |
| `systemd-oomd` | active, `ManagedOOMMemoryPressure=auto` on `user@` | inactive |

The containers do not live under the fleet's unit: podman asks the user
manager for a scope in its own `user.slice`. Their processes still inherit the
daemon's `oom_score_adj` through podman and conmon, which is the value ADR 0103
reads. On ubuntu-vitalii the competing load is root's: both `mysqld` run in
`system.slice/docker-<id>.scope` at 0.

## Decision

1. **Lower the user manager's floor, and the fleet unit to it.** A root-owned
   drop-in sets `OOMScoreAdjust=` on `user@<uid>.service` and on the fleet's
   user unit (`tart-runner-fleet-authority.service`, in `/etc/systemd/user/`)
   to the same negative value. The fleet's processes, its containers and,
   through `PIPELINE_JOB_OOMSCOREADJ`, every job step then run at it. No fleet
   code changes how it launches anything.
2. **The value is sized from the guest envelope:**
   `-ceil(1000 × envelope / (MemTotal + SwapTotal))`. No guest process can
   exceed its container's `memory.max`, and no container exceeds the envelope,
   so a guest process scores at most 0 and below every process at 0 or above.
   That is -416 on ubuntu-vitalii and -198 on omarchy. The script refuses an
   envelope that would need -1000.
3. **Every other user service stays at 200.** systemd starts an unprivileged
   manager's services at the manager's value plus 100, so lowering the manager
   alone would lower all of them. A drop-in in `/etc/systemd/user.conf.d/` pins
   `DefaultOOMScoreAdjust=200`, the value they run at today.
4. **No restart.** The script reloads systemd and writes the value into the
   running user manager's `/proc/<pid>/oom_score_adj`. A root write also moves
   the kernel's floor for that process and everything it starts afterwards,
   so the drop-in on `user@` only matters at the next boot. The fleet daemon
   takes the new value at its next restart. If the floor is not lowered,
   systemd ignores the refused write ("assuming containerized execution") and
   the unit starts at 200, so a partial setup never stops the daemon.
5. **`fleet doctor` reports it.** A Linux node with a podman backend publishes
   the `oom_score_adj` its daemon runs at (`oomProtection` in `fleet.v1`), and
   the `oom protection` row fails while it is 0 or above, or unreadable. On
   macOS, and on a Linux node with no backend, the row passes as not
   applicable.

## What happens to the owner's own services

- Under a global OOM the kernel now kills the largest non-fleet process
  instead of a guest: a `mysqld` container, a dev server, a T3 agent. That is
  the trade issue #548 asked for. The guests' total is capped by the envelope
  and admission (ADR 0103's swap reserve) keeps new guests off a host that has
  no cushion, so the fleet cannot be the load that leaves the owner nothing.
- User services keep 200 and root services keep their own values, so their
  order among themselves does not change.
- Any process of the fleet user may now lower itself down to the new floor.
  On a single-owner host that is the owner's own choice.
- A container that hits its own limit is unaffected: every process in it has
  the same value, so the cgroup OOM still kills its largest one. -1000 would
  have made it kill nothing.
- `systemd-oomd` on omarchy does not watch `user@` (`ManagedOOMMemoryPressure=auto`)
  and ignores `oom_score_adj`. This ADR does not change it.

## Why not `memory.low` / `memory.min`

- **It does not choose the victim.** The global OOM killer picks the process
  with the highest score from size and `oom_score_adj` alone; cgroup memory
  protection only steers reclaim. Guests protected from reclaim are still the
  first victims while they rank first.
- It would reclaim harder from everything else, so a host like
  ubuntu-vitalii reaches OOM sooner.
- With `memory_recursiveprot` on both hosts, protection on `user-1000.slice`
  and `user@1000.service` flows to every user process unless each sibling is
  sized down, and the guests sit in `user@1000.service/user.slice` beside the
  user's other scopes, not under the fleet's unit. Keeping it to guests needs
  per-cgroup values the fleet would have to manage.

## Why not a root-managed slice

Rootless podman can only create cgroups inside the user's delegated
`user@<uid>.service`. Moving the guests into a root-managed slice means running
the fleet as a system service with `User=` and `Delegate=`, which changes how
every Linux node is installed and updated. A slice also has no
`OOMScoreAdjust=`; that is a property of the processes, so the lever would
still be the one chosen here.

## Consequences

- Each Linux node needs a one-time root step:
  `deploy/oom-protection/oom-protection.sh <uid> <envelope MiB>`, then a
  daemon restart. `--dry-run` shows the change and `--undo <uid>` removes it.
- If the envelope or the host's memory changes, rerun the script with the new
  envelope.
- Issue #548 closes when, one week after the setup is applied,
  `journalctl -k | grep oom-kill: | grep /container` on ubuntu-vitalii shows no
  CI container kills.

## Rollback

Run `oom-protection.sh --undo <uid>` as root, then restart the fleet daemon.
The user manager returns to the stock 100 at once and the daemon returns to
200 when it restarts. Doctor's `oom protection` row then fails again, which is
the honest state.
