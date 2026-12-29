# ADR 0104: Linux container guests rank below processes at oom_score_adj 0 for the host OOM killer

## Status

Accepted, 2026-12-01. Issue [#548](https://github.com/vitalyiegorov/tart-runner-fleet/issues/548),
follow-up to [#546](https://github.com/vitalyiegorov/tart-runner-fleet/issues/546).
Extends [ADR 0103](0103-admission-keeps-a-swap-reserve.md) decision 4: job steps
still run at the daemon's own `oom_score_adj`, and this ADR lowers that value
with root-level setup the owner applies by hand on each Linux node. The fleet
stays rootless (ADR 0034).
Decision 7 and the root step do not apply to a node whose configuration says `executor.yieldMemory`
([ADR 0114](0114-setup-makes-one-linux-machine-a-node.md)).

## Context

ADR 0103 gave job steps the daemon's `oom_score_adj`, 200 for a systemd user
unit. That is parity, not protection. On a global OOM the kernel kills the
process with the highest score, not the largest one: its pages (resident,
swapped and page tables) plus `oom_score_adj × (totalpages / 1000)`, where
totalpages is RAM plus swap in pages and the division is an integer one. On
ubuntu-vitalii (69058 MiB of both) +200 adds about 13.5 GB, so a 230 MB step
at 200 dies before a 7.8 GB `mysqld` at 0. A rootless process cannot go lower:
the kernel refuses an unprivileged write below the floor a privileged process
last set (`oom_score_adj_min`), and that floor is 100, from
`OOMScoreAdjust=100` in `user@.service`.

Evidence, read-only, 2026-12-01:

| | omarchy | ubuntu-vitalii |
| --- | --- | --- |
| systemd | 261 | 259 |
| RAM + swap | 27688 + 55375 MiB | 60866 + 8191 MiB |
| largest Linux profile | `linux-4x8`, 8192 MiB | `linux-4x16`, 16384 MiB |
| memory controller delegated | root, `user.slice`, `user-1000.slice`, `user@1000.service` | same |
| `memory.low` / `memory.min` | 0 at every level | 0 at every level |
| cgroup2 mount | `memory_recursiveprot` | `memory_recursiveprot` |
| fleet unit | `app.slice/tart-runner-fleet-authority.service`, `oom_score_adj` 200 | same |
| container cgroups | `user@1000.service/user.slice/libpod-<id>.scope` | same |
| `user@1000.service` | `OOMScoreAdjust=100`, manager in `init.scope` | same |
| `systemd-oomd` | active, `ManagedOOMMemoryPressure=auto` on `user@` | inactive |

The containers do not live under the fleet's unit: podman asks the user
manager for a scope in its own `user.slice`. Their processes still inherit the
daemon's `oom_score_adj` through podman and conmon, which is the value ADR 0103
reads. On ubuntu-vitalii the competing load is root's: both `mysqld` run in
`system.slice/docker-<id>.scope` at 0.

## Decision

1. **Lower the user manager's floor, and the fleet unit to it.** A root-owned
   drop-in sets `OOMScoreAdjust=` on `user@<uid>.service` and on the fleet's
   user unit to the same negative value. The unit is
   `tart-runner-fleet-<mode>.service` for shadow, canary and authority, and
   `tart-runner-fleet.service` in observe mode; the script refuses a unit the
   user's manager has not loaded. The fleet's processes, its containers and,
   through `PIPELINE_JOB_OOMSCOREADJ`, every job step then run at the value.
   No fleet code changes how it launches anything.
2. **The value is sized from the largest Linux profile:**
   `-(ceil(limit pages / (totalpages / 1000)) + 1)`, in integer pages as the
   kernel computes it. A guest process's charged memory is capped by its
   container's `--memory`/`--memory-swap`, which is its profile's memory, so
   at that value a process of that size scores below zero; the extra unit
   (about 0.1% of RAM plus swap) is the margin for page tables and rounding. That is -239 on ubuntu-vitalii
   (16384 MiB) and -100 on omarchy (8192 MiB). It is not sized from the
   published `envelope`, which is the free capacity of one tick and shrinks as
   the node fills. The script refuses a size that would need -1000.
3. **A strong preference, not a guarantee.** In a global OOM a guest process
   up to its container's limit ranks below every process at `oom_score_adj` 0
   or above. The container limit does not strictly bound the score: the
   kernel counts a process's whole resident set, including file pages it maps
   that another cgroup was charged for, so a guest mapping a large shared file
   can score above its limit. The value does not rank guests below processes
   that run lower either; journald, for example, runs at -250.
4. **Every other user service stays at 200.** systemd starts an unprivileged
   manager's services at the manager's value plus 100, so lowering the manager
   alone would lower all of them. A machine-wide drop-in in
   `/etc/systemd/user.conf.d/` pins `DefaultOOMScoreAdjust=200`, the value
   every stock user manager already gives its services. The script asks the
   running user manager for the `DefaultOOMScoreAdjust` it actually runs with
   (`systemctl --user --machine <user>@ show`), which is systemd's own answer
   after every `user.conf` location, mask and per-user file, and refuses
   anything but 200, so it never overrides someone else's setting. Apply
   already requires a running manager, so there is no file-scan fallback.
5. **No restart.** The script reloads systemd and writes the value into the
   running user manager's `/proc/<pid>/oom_score_adj`. It opens that file
   first and only then checks that the PID is still the `systemd` in
   `user@<uid>.service/init.scope`, and reads the score it records through the
   same descriptor, so a reused PID neither supplies the recorded score nor
   receives a value. A root write
   also moves the kernel's floor for that process and everything it starts
   afterwards, so the drop-in on `user@` only matters at the next boot. The
   fleet daemon takes the new value at its next restart, which is the next
   release update; the owner does not restart it by hand. If the floor were
   not lowered, systemd ignores the refused write and the unit runs at the
   value it inherits from the manager (100 on a stock `user@`), so a partial
   setup never stops the daemon.
6. **Undo restores what was there.** The first apply records the manager's
   live value and the unit in `/var/lib/unyoke-oom-protection/user-<uid>.state`.
   Undo with no record changes nothing. Otherwise it removes the drop-ins,
   writes the recorded value back and deletes the record. Processes the
   manager started while the setup was in place, the daemon among them, keep
   the lower floor until they restart. Apply and undo run every check first
   (the PID lookup, the manager's identity, a valid score, the unit's
   `LoadState` from a lookup that succeeded) and change files only after all
   of them pass. The pin and the unit drop-in are shared by every user, so
   one host-wide lock (`/run/lock/unyoke-oom-protection.lock`, held for the
   whole run, failing fast when taken) serialises runs, and while one uid's
   record exists the script refuses to set up another uid and refuses to undo
   for a uid whose files another still records.
7. **`fleet doctor` reports it.** A Linux node with a podman backend publishes
   the `oom_score_adj` its daemon runs at and the value its largest profile
   needs, computed the same way from its configuration and the
   `/proc/meminfo` read each time status is published (`oomProtection` in
   `fleet.v1`). The `oom protection` row fails while the value is weaker than
   the target or is -1000, naming the exact command to run, and fails when
   either is unknown. On macOS, and on a Linux node with no backend,
   the row passes as not applicable.

## What happens to the owner's own services

- Under a global OOM the kernel now strongly prefers the non-fleet process
  with the highest score over a guest. That is not always the largest: a
  1 GiB user service at 200 scores above a 7.8 GiB root service at 0 on
  ubuntu-vitalii. Usually it is a `mysqld` container, a dev server or a T3
  agent rather than a CI step, though a guest whose resident set exceeds its
  container's limit (decision 3) can still rank first. That is the trade
  issue #548 asked for. The guests'
  total is capped by the envelope, and admission (ADR 0103's swap reserve)
  keeps new guests off a host that has no cushion, so the fleet cannot be the
  load that leaves the owner nothing.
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
  with the highest score from its pages and `oom_score_adj` alone; cgroup
  memory protection only steers reclaim. Guests protected from reclaim are
  still the first victims while they rank first.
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

- Each Linux node, unless it says `executor.yieldMemory`, needs a one-time root step:
  `deploy/oom-protection/oom-protection.sh --unit <unit> <uid> <largest profile MiB>`.
  `fleet doctor` prints it with the node's own values, `--dry-run` shows the
  change, and `--undo` removes it.
- The target moves with the host. A change that makes it less negative needs
  no action: added swap takes ubuntu-vitalii from -239 to -214, and guests
  already at -239 still pass. A change that needs a more negative value (a
  larger profile, or less RAM or swap) fails the doctor row until the script
  is rerun with the new size **and** the daemon restarts at the next release
  update; until then the daemon keeps its old value. The status ETag covers
  the target, so a conditional poll never answers 304 over a moved one.
- Issue #548 closes when, one week after the setup is applied,
  `journalctl -k | grep oom-kill: | grep /container` on ubuntu-vitalii shows no
  CI container kills.

## Rollback

Run `oom-protection.sh --unit <unit> --undo <uid>` as root. The user manager
returns to its recorded value at once, and the daemon returns to 200 at its
next restart (the next release update). Doctor's `oom protection` row then
fails again, which is the honest state.
