# Runs once in the build guest, as admin, in a login shell. Every file it installs
# comes from the read-only share, where the host has already checked its SHA-256.
set -euo pipefail
inputs="/Volumes/My Shared Files/inputs"

echo "-- waiting for the shared inputs"
for _ in $(seq 60); do [ -r "$inputs/$HELPER_FILE" ] && break; sleep 1; done
test -r "$inputs/$HELPER_FILE"

echo "-- finishing the Xcode install"
sudo xcode-select -s "$XCODE_APP/Contents/Developer"
sudo xcodebuild -runFirstLaunch

echo "-- removing the tvOS, watchOS and visionOS simulators and the Android SDK"
xcrun simctl runtime list -j | python3 -c '
import json, sys
for identifier, runtime in json.load(sys.stdin).items():
    if ".iOS-" not in runtime["runtimeIdentifier"]:
        print(identifier)' | while read -r runtime; do
  xcrun simctl runtime delete "$runtime"
done
rm -rf "$HOME/android-sdk"

echo "-- installing the Actions runner"
rm -rf "$HOME/actions-runner"
mkdir "$HOME/actions-runner"
tar -xzf "$inputs/$RUNNER_FILE" -C "$HOME/actions-runner"

echo "-- installing the runner bootstrap helper"
sudo install -d -m 0755 -o root -g wheel /usr/local/libexec
sudo install -m 0755 -o root -g wheel "$inputs/$HELPER_FILE" /usr/local/libexec/tart-runner-fleet-bootstrap

echo "-- installing ccache and putting Node on the runner's PATH"
unpacked=$(mktemp -d)
tar -xzf "$inputs/$CCACHE_FILE" -C "$unpacked" --strip-components=1
sudo install -m 0755 -o root -g wheel "$unpacked/ccache" /usr/local/bin/ccache
rm -rf "$unpacked"
node_bin="$(brew --prefix node@24)/bin"
for tool in node npm npx; do sudo ln -sfn "$node_bin/$tool" "/usr/local/bin/$tool"; done

# These only save time in a job, so a guest that refuses one is still a good image.
echo "-- turning off updates, indexing and sleep"
sudo mdutil -a -i off || true
sudo pmset -a sleep 0 disksleep 0 displaysleep 0 || true
for setting in AutomaticCheckEnabled AutomaticDownload AutomaticallyInstallMacOSUpdates; do
  sudo defaults write /Library/Preferences/com.apple.SoftwareUpdate "$setting" -bool false
done

# The first boot of a simulator indexes and migrates for minutes. Paying for it
# here is what makes the first boot in a job quick.
echo "-- booting $SIMULATOR once so jobs do not wait for its first launch"
xcrun simctl shutdown all
xcrun simctl bootstatus "$SIMULATOR" -b
sleep "$SETTLE_SECONDS"
xcrun simctl shutdown "$SIMULATOR"

echo "-- writing the image's own account of what it carries"
sudo install -d -m 0755 -o root -g wheel "$(dirname "$MANIFEST_PATH")"
printf '%s\n' "$MANIFEST" | sudo tee "$MANIFEST_PATH" >/dev/null
sudo chmod 0644 "$MANIFEST_PATH"
