# Build the macOS image your runners start from

Every macOS job runs in a fresh clone of one image on the Mac. One command builds it:

```sh
"$HOME/Library/Application Support/tart-runner-fleet/current/fleet" image build
```

It needs a fleet release on the Mac ([`INSTALL.md`](../INSTALL.md)) and:

- an Apple silicon Mac on macOS 15 or 26;
- [Tart](https://tart.run) 2.32.1 or later;
- 130 GB of free disk space. The finished image needs less; the rest is given back.

The command checks these first and lists everything that is missing. Most of its time
goes into one 65 GB download.

When it is done it prints three lines for the `macosBurst` section of the node's
configuration: the image's name, its runner version and its capabilities.

## What it does

1. Downloads the Actions runner and ccache and checks their SHA-256.
2. Downloads macOS 15 with Xcode 26.4.1 by digest, then checks every byte of the disk
   against that digest. Tart does not check it.
3. Installs the runner, the fleet's helper, ccache and Node into a VM named
   `<name>-building`. Removes the tvOS, watchOS and visionOS simulators and the
   Android SDK, and turns off updates, indexing and sleep. Boots the simulator once,
   so that jobs do not wait for its first launch.
4. Shuts the VM down and checks a clone of it, `<name>-checking`, with the `PATH` a job
   gets: the runner starts, Xcode compiles, a simulator boots, and Node, Java,
   CocoaPods and ccache run.
5. Renames the VM to its final name, and deletes the download if this build made it.

## Where the software comes from

We publish no macOS or Xcode image. Your Mac downloads each part from its publisher:

| Part | Source |
| --- | --- |
| macOS 15 and Xcode 26.4.1 | Cirrus Labs, `ghcr.io/cirruslabs/macos-sequoia-xcode`, tag 26.4.1 |
| Actions runner | GitHub, `actions/runner` releases |
| ccache | `ccache/ccache` releases |
| Runner helper | the fleet release you installed |

Apple's licences for macOS and Xcode apply to you as the operator of the Mac.

## When it stops early

Run the same command again. An unfinished build never has the final name, and the next
run deletes what it left behind. The 65 GB image is kept until a build succeeds. If the
download itself was interrupted, Tart may have to start it again.

The full output is in `image-build/<name>.log`, in the fleet's directory.

The command never changes or deletes a VM it did not make. If the name is taken, it
stops and says so.

## Update the runner in the image

GitHub stops giving jobs to a runner 30 days after a newer release
([ADR 0041](adr/0041-a-base-image-declares-its-runner-version.md)). `fleet doctor`
reports this as `runner version`. Update the fleet, then build under a new name:

```sh
fleet image build --name macos-runner-base-2
```

If your fleet release does not carry the newer runner yet, name it and its checksum.
The checksum is on the runner's release page, under `osx-arm64`:

```sh
fleet image build --name macos-runner-base-2 \
  --runner-version X.Y.Z --runner-sha256 <64 hex digits>
```

Put the three printed lines into the configuration, restart the daemon, and delete the
old image once jobs pass on the new one.

## The macOS capability vocabulary

A capability is a lowercase identifier matching
`^[a-z0-9][a-z0-9-]*$` that does not end in a hyphen. It names something a base image provides that
neither the profile's resource vector nor the canonical label can state. The
vocabulary is not open: it is the result of an audit of the live fleet, and a
name that is not in this table — or in the Linux one in
[`LINUX_BASE_IMAGE.md`](LINUX_BASE_IMAGE.md) — is a name no image has been
audited for.

| macOS capability | What it means |
| --- | --- |
| `xcode` | Xcode installed, first-launch complete, and a GPU the guest can see |
| `ios-simulator-prewarmed` | the simulator runtimes of [step 4](BASE_IMAGE_HISTORY.md#4-prewarm-the-simulators) already booted once |
| `ios-simulator-templates` | the mobile-ci `mobile-ci-template-*` simulator devices of [step 4c](BASE_IMAGE_HISTORY.md#4c-bake-mobile-ci-simulator-templates) are shut down and present for `simulator-lease`'s `template-strategy: auto` to clone |
| `android-build-sdk` | an Android SDK and NDK a job can build an APK against |
| `jvm` | a JDK registered at `/Library/Java/JavaVirtualMachines` |
| `node-runtime` | `node` resolvable on the exact daemon runner PATH |
| `cocoapods` | a working `pod` for a workflow that installs pods in the job |

The two vocabularies are separate because a node's two base images answer
separate questions: `xcode` is a fact about the macOS image and says nothing
about the Linux one.

The identifiers must match the node's `macosBurst.baseImageCapabilities`
exactly. They are compared for string equality across two machines'
configuration files, so a spelling that differs is a capability that does not
exist. `fleet config validate` given more than one node's configuration compares
them; see [`CLI.md`](CLI.md) and
[`config/nodes/README.md`](../config/nodes/README.md).
