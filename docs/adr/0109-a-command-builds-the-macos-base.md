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
by digest therefore pins the manifest, not the disk.

## Decision

1. `fleet image build` makes the image. The operator runs it; the daemon has no path to
   it, and it reads and changes no fleet state.
2. Every input has a digest in the code. The command checks the disk itself: the pinned
   digest covers the manifest, and the manifest lists the SHA-256 of every part of the
   uncompressed disk. The runner may be replaced by a newer version, only together with
   its SHA-256.
3. The image gets its name last, after a clone of it passed the check. A clone, because
   that is what a job runs in, and because the check then leaves no trace in the image.
4. A record written before the first VM says that `<name>-building` and
   `<name>-checking` are this command's. With it, the next run deletes them. Without
   it, a VM with such a name is somebody else's, and the command stops.
5. The guest must shut itself down. If it does not, the build fails.
6. The first source is Cirrus Labs' public image, because it works today. We
   redistribute nothing.

## Consequences

- The build depends on an image whose publisher may stop providing it. Building from
  Apple's restore image is its own issue.
- The runner's pin ages. Someone has to raise it with each runner release, or operators
  have to name the newer one.
- The command keeps the full Xcode and the iOS runtime. Making the image smaller is
  #331 and #355.

## Rejected

- A shell script beside the release: resuming, the clean-up of its own VMs only and the
  disk check need tests that a fake `tart` can break at every step.
- Resolving the newest runner during the build: the checksum would come from the same
  answer as the file, so it would pin nothing.
- Resuming in the middle of an installation: the download is what takes the time, and it
  is kept.
