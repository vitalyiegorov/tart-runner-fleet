# Build the macOS image your runners start from

(On a Linux node the same command makes the runner container image:
[`INSTALL-linux.md`](../INSTALL-linux.md#one-command).)

Every macOS job runs in a fresh clone of one image on the Mac. One command builds it:

```sh
"$RELEASE_DIR/fleet" image build
```

`RELEASE_DIR` is the release you unpacked in step 2 of [`INSTALL.md`](../INSTALL.md).
Once the fleet runs, the same command is at
`"$HOME/Library/Application Support/tart-runner-fleet/current/fleet"`.

It needs:

- an Apple silicon Mac on macOS 15 or 26;
- [Tart](https://tart.run) 2.32.1 or later;
- 130 GB of free disk space. The finished image takes about 80 GB; the rest is given back.

The command checks these first and lists everything that is missing. Most of its time
goes into one 65 GB download.

On a Mac that already runs jobs, build while no macOS jobs are running or waiting. The
command does not check this. Apple allows two macOS VMs at a time: the build fails if
two jobs are running, and a second job's VM fails to start while the build's VM runs. The fleet
also starts no new jobs while free space is below the node's `minFreeDiskGb`.

When it is done it prints three lines for the `macosBurst` section of the node's
configuration: the image's name, its runner version and its capabilities.

## What it does

1. Downloads the Actions runner and checks its SHA-256.
2. Downloads macOS 15 with Xcode 26.4.1 by digest, then checks every byte of it
   against that digest. Tart does not check it.
3. Installs the runner and the fleet's helper into a VM, puts Node on the runner's
   `PATH` and registers Java with macOS. Removes the Android SDK, and turns off updates,
   indexing and sleep. Boots the simulator once, so that jobs do not wait for its first
   launch.
4. Shuts the VM down and checks a clone of it with the `PATH` a job gets: the runner
   starts, Xcode compiles, a simulator boots, and Node, Java and CocoaPods run.
5. Moves the VM to your other VMs under its final name, and deletes the download.

All of this happens in `~/.tart/fleet-image-build` (`$TART_HOME/fleet-image-build` if
you set `TART_HOME`), apart from your own VMs and images. `tart list` does not show it.

## Where the software comes from

We publish no macOS or Xcode image. Your Mac downloads each part from its publisher:

| Part | Source |
| --- | --- |
| macOS 15 and Xcode 26.4.1 | Cirrus Labs, `ghcr.io/cirruslabs/macos-sequoia-xcode`, tag 26.4.1 |
| Actions runner | GitHub, `actions/runner` releases |
| Runner helper | the fleet release you installed |

Apple's licences for macOS and Xcode apply to you as the operator of the Mac.

## When it stops early

Run the same command again. An unfinished build never has the final name, and the next
run deletes what it left behind. The 65 GB download is kept until a build succeeds. If
the download itself was interrupted, it may have to start again.

The full output is in `build.log` in the `fleet-image-build` directory.

To give up instead, make sure that nothing of a build still runs, then delete the
`fleet-image-build` directory. This must print nothing:

```sh
pgrep -fl "fleet image build|tart pull|tart .*(building|checking)-"
```

A `tart pull` of yours for something else may show up too. If a VM is left without its
build, stop it with
`TART_HOME="${TART_HOME:-$HOME/.tart}/fleet-image-build" tart stop <its name from that output>`.

Delete the directory also if space is short after a fleet update. The new release may
need another image, and the old download only takes room.

The command never changes or deletes a VM outside that directory. If the name is taken,
it stops and says so.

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

Put the three printed lines into the configuration and check it with
`fleet config validate <file>`. It refuses an image that lacks something a scale set
requires. This one has no Android SDK, so a node whose macOS jobs need
`android-build-sdk` cannot use it. Refresh the runner in a clone of that node's present
image instead. Install the runner payload as in
[step 3 of the hand-made recipe](BASE_IMAGE_HISTORY.md#3-provision),
[stop the guest](BASE_IMAGE_HISTORY.md#then-stop-the-guest), and change only
`baseVm` and `baseImageRunnerVersion`. The image's capabilities stay as they are.

Then restart the daemon, and delete the old image once jobs pass on the new one.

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
