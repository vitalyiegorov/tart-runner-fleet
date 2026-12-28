# Runs in a fresh clone of the finished image, with the PATH a job gets. The image
# receives its final name only if every line here succeeds.
set -euo pipefail

echo "-- runner"
version=$("$HOME/actions-runner/bin/Runner.Listener" --version)
echo "actions/runner $version"
test "$version" = "$RUNNER_VERSION"
test -x "$HOME/actions-runner/run.sh"
test ! -e "$HOME/actions-runner/.runner"
test ! -e "$HOME/actions-runner/.credentials"
"$HOME/actions-runner/externals/node24/bin/node" --version

# The helper refuses a capability the image does not declare with a status of its own,
# which proves that it got as far as comparing them. With the real list it goes on to
# the job configuration, finds none on standard input, and stops with status 1.
echo "-- runner bootstrap helper"
helper_status() {
  status=0
  /usr/local/libexec/tart-runner-fleet-bootstrap "$CAPABILITY_FLAG=$1" </dev/null 2>/dev/null || status=$?
  echo "$status"
}
test "$(helper_status not-in-this-image)" = "$CAPABILITY_MISSING"
test "$(helper_status "$CAPABILITIES")" = 1
echo "accepts $CAPABILITIES"

echo "-- Node, Java, CocoaPods, ccache"
node --version
npm --version
java -version 2>&1
pod --version
ccache --version | head -1

echo "-- Xcode"
xcodebuild -version
xcrun swift -e 'import Metal; precondition(MTLCreateSystemDefaultDevice() != nil); print("Swift compiles and the guest has a GPU")'

echo "-- simulator"
xcrun simctl boot "$SIMULATOR"
xcrun simctl bootstatus "$SIMULATOR" -b
xcrun simctl list devices booted
xcrun simctl shutdown "$SIMULATOR"
