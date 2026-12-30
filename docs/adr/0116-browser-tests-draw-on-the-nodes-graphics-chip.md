# ADR 0116: Browser tests draw on the node's graphics chip

## Status

Accepted, 2026-12-30, by the owner: both Linux nodes. Issue [#637](https://github.com/vitalyiegorov/tart-runner-fleet/issues/637).

## Context

pony-labirinth's web tests play a WebGPU game in Chromium. A runner container has no
graphics device, so Chromium draws every frame on the CPU (SwiftShader), at 2 to 4 frames
per second. The three jobs of one run take 34 to 48 minutes each and hold four CPUs each
(pony-labirinth#1642).

Both Linux nodes have a Radeon 890M that nothing uses. Measured on omarchy on 2026-12-30
with 19 of the game's tests: 568 s in CI, 295 s on the chip, and 161 s on the chip with two
browsers side by side on the same four CPUs. All passed. In a runner container with the device, two
browsers and the site build stay under 2.6 GiB of memory.

## Decision

**`executor.gpuProfiles` names the profiles whose containers get `--device
/dev/dri/renderD128`.** It is the rule of `kvmProfiles` (ADR 0034) for a second device: a list
the operator writes down, checked against the declared profiles, and read off the
`trf-<profile>-` instance name. There is no privileged container and no new field in the
executor port.

- **A profile of its own.** The operator gives the device to a profile that only the jobs that
  need it ask for, not to `4x8`. The render node cannot reach a screen, but it opens the
  kernel's graphics driver to whatever runs in the job. The profile's shape must differ from
  every other profile's, because the canonical label is derived from the shape (ADR 0032),
  and its `label` says what it is for: `trf-linux-amd64-gpu`. A label only routes: every workflow of a
  repository with this scale set can ask for it, so only that repository's scope has the set.
- **The scheduler learns nothing.** CPU and memory stay the only budget. Browsers on the chip
  still spend most of their time on the CPU. How many share the chip follows from the node's CPU
  and memory and the repository's `maxActive`; there is no separate cap.
- **The image carries the driver** (`mesa-vulkan-drivers`). Without the device it does nothing.
- **A grant is for exactly one profile.** Until now a grant matched the beginning of the instance
  name, so a grant to `linux-4x8` also reached a profile called `linux-4x8-web`. No node has
  such a pair. The whole profile name must match now, for both devices, and two profile IDs may not
  differ only in case, because instance names are lower case.

## Consequences

- A node whose render node is missing cannot create the container. It tries again until the device is back, as after
  every failed creation, and until then the runner keeps its slot. A check at the start of the node would stop
  the jobs of all profiles instead.
- **Every node that serves the label must have the grant.** Without it the profile is still valid, and
  its jobs, also those it takes over from another node (ADR 0115), find no chip. The same happens when the
  device exists but the container's user may not open it.
- Graphics buffers in system memory are not charged to the container's `--memory`, and the 2.6 GiB above may
  not include them. Only the kernel's `ttm` limit bounds them, by default half of the machine's memory
  (13.5 GiB on omarchy, 29.7 GiB on ubuntu-vitalii). So a leaking test can push the
  machine into swap, and a reset of the chip ends the drawing of every job on it and of the host's screen. The
  profile is for trusted repositories only.
- A node must let the container's user open the device. Arch Linux does by default. Ubuntu needs
  one udev rule (`docs/OPERATIONS.md`, "Browser tests on the graphics chip").
- An older release refuses the new key. Before rolling back past this change, remove the scale set, the
  profile and the grant together, and delete the set at GitHub once it holds no job (`docs/OPERATIONS.md`).
- The policy document gains `gpuProfiles`, so `fleet config policy` shows two nodes that differ in the grant.
  Every digest changes once with the release.

## Not built

- **A graphics budget in the scheduler.** The node's CPU runs out first, and one project uses the chip.
- **The device path as a setting.** Both nodes have one chip. A node with two needs it.
- **A health check for the device.** The rollout checks it once per node. Without the chip Chromium falls back to
  the CPU adapter by itself, and the game's tests, which then ask for the chip, failed at once when tried.
