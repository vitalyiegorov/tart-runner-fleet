# ADR 0109: A command builds the macOS base

## Status

Accepted, 2026-12-28. Issue [#588](https://github.com/vitalyiegorov/tart-runner-fleet/issues/588).
Replaces the rule in `BASE_IMAGE.md` that the fleet never builds images, for macOS.
The daemon still never does.

## Context

A new operator had no macOS image and no way to make one except a 1,131-line record of
how ours were made by hand. Two of its steps fail without an error: a guest that did
not shut down is sealed half-written, and a script piped into `tart exec` does not run.

Tart 2.32.1 checks a downloaded layer's digest only when it resumes a download. Pulling
by digest therefore pins the manifest, not the disk. `tart rename` and `tart clone`
replace a VM that already has the new name, and nearly every Tart command deletes
unfinished downloads first.

## Decision

1. `fleet image build` makes the image. The operator runs it; the daemon has no path to
   it, and it reads and changes no fleet state.
2. Every input has a digest in the code. The command checks the image itself: the pinned
   digest covers the manifest, and the manifest lists the SHA-256 of the VM's
   configuration, its NVRAM and every part of the uncompressed disk. The runner may be
   replaced by a newer version, only together with its SHA-256.
3. The build has a Tart home of its own, `$TART_HOME/fleet-image-build`. Everything in it
   is the build's, so cleaning up needs no record of what belongs to whom, and nothing
   outside it is ever changed. A VM there whose name no build gives stops the build.
4. The image leaves that directory last, after a clone of it passed the check. A clone,
   because that is what a job runs in, and because the check then leaves no trace in the
   image. It leaves by one rename of its directory, which fails if the name is taken.
5. The guest must shut itself down. If it does not, the build fails.
6. The first source is Cirrus Labs' public image, because it works today. We
   redistribute nothing.

## Consequences

- The build depends on an image whose publisher may stop providing it. Building from
  Apple's restore image is #592.
- An operator who already pulled the same image downloads it again.
- The runner's pin ages. Someone has to raise it with each runner release (#593), or
  operators have to name the newer one.
- The command keeps the full Xcode and all of its simulators, about 80 GB. Making the
  image smaller is #331 and #355.

## Rejected

- A shell script beside the release: resuming, the clean-up of its own VMs only and the
  disk check need tests that a fake `tart` can break at every step.
- Resolving the newest runner during the build: the checksum would come from the same
  answer as the file, so it would pin nothing.
- Deleting the tvOS, watchOS and visionOS simulators, which would save about 35 GB. The
  deletion goes on in the background. In two of four runs with it, the iPhone simulator
  shut down right after its first boot, and deleted ones were back a minute later.
- Resuming in the middle of an installation: the download is what takes the time, and it
  is kept.
