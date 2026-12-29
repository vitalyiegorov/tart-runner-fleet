# ADR 0114: Setup makes one Linux machine a node

## Status

Accepted, 2026-12-29. Issue [#611](https://github.com/vitalyiegorov/tart-runner-fleet/issues/611).
Extends [ADR 0110](0110-setup-makes-one-mac-a-node.md) and
[ADR 0109](0109-a-command-builds-the-macos-base.md) to the Linux node of
[ADR 0034](0034-a-node-serves-the-scale-sets-it-owns.md).

## Context

A Mac became a node with one command. A Linux machine still took the seven sections of
`INSTALL-linux.md`, a hand-written configuration, and a runner image that only the owner could
pull. No step of the Mac's setup is about macOS except the machine itself: how big it is, what
runs a job, what starts the service, and how the image is made.

## Decision

**One setup, two platforms.** `install.sh`, `fleet setup` and `fleet uninstall` are the same
commands with the same questions, record and invariants. What differs is one value, `platform`, and
the functions that look at the host. ADR 0110 applies to both; this record holds only what Linux adds.

**`fleet image build` makes the image the node uses.** The release carries the recipe: Ubuntu 24.04
by digest, the tools of `runner-tools.txt`, GitHub's runner by checksum, and the release's own guest
helper. The build runs the runner once and names nothing if a step fails. Publishing an image would
be smaller for the customer to wait for, but it is a second release artifact with its own
credentials, and a `linux/amd64` build takes about three minutes on the machine that needs it.
Ubuntu's packages are the current ones, not pinned, because an image without security updates is
worse than one that differs by a week.

**The configuration is computed from the machine.** The system keeps an eighth of the cores and
memory, at least one core and 2 GB. The rest runs as many jobs as fit, in two shapes: `linux-4x8`
and `linux-2x4`. A machine that cannot run the larger one does not offer its label, because a job
would wait for it forever. The labels do not depend on the hardware otherwise. A configuration
accepts 16 Linux jobs at once, so that is the limit on a larger machine.

**The service is a systemd user unit, and `SystemdHost` installs it.** `Install` and `Remove` join
the release transaction in `internal/autoupdate`, where the Mac's already are: the units come from
the release's own renderer, adoption requires the exact healthy generation, and removal proves that
a unit has stopped before it deletes the file.

**Setup says what the machine lacks, with the command that fixes it, and runs none as root.** It
checks for x86-64, systemd, lingering, and a rootless Podman that can limit CPU and memory. The
service's own `PATH` decides whether Podman is found.

**Its jobs yield memory to everything else.** ADR 0104 ranks jobs above the owner's other programs
when the whole machine runs out of memory. That takes root and drop-ins for the whole machine, and it
was asked for on nodes that also run large databases. The containers' memory limits together leave
the system its share, so on a machine that only runs jobs the question does not come up, and on
somebody's workstation ending the job first is right. Setup therefore writes `executor.yieldMemory`,
and `fleet doctor` asks nothing. The key is new; a node without it is judged as before.

**A machine without a screen.** The page that creates the App listens on loopback. When the
operator came over ssh, setup prints the tunnel that brings it to their browser.

### Invariant

1. Those of ADR 0110 hold on both platforms. The steps have one implementation, so its failures are
   tested once, and the whole life of an installation on each platform.
2. The configuration, service and image of a Mac are what they were before this change.
3. Setup never asks for root and never runs a command as root.

## Considered and not done

- **Docker.** It needs a root-equivalent group, which ADR 0034 refuses for third-party code.
- **Service containers and Docker builds inside a job.** The containers are unprivileged and have no
  Docker socket. A job that needs `services:` must run elsewhere.
- **KVM and the Android emulator, and arm64.** Both need another image. The hand-written
  configuration still has `kvmProfiles`.
- **Upgrading the runner in place.** GitHub refuses a runner some time after a newer release, so the
  image must be rebuilt, as on a Mac. `INSTALL-linux.md` says how.

## Consequences

A person with a clean Ubuntu machine types one command, one name and one word. An existing Linux
node is unaffected: without a record, setup and uninstall change nothing on it. There is no schema,
migration or API change.
