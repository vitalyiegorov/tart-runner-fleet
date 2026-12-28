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

# With no job configuration on standard input the helper checks the image's
# capabilities, then stops with status 1. Any other status means it could not run
# or the image does not carry what it declares.
echo "-- runner bootstrap helper"
status=0
/usr/local/libexec/tart-runner-fleet-bootstrap "$CAPABILITY_FLAG=$CAPABILITIES" </dev/null 2>/dev/null || status=$?
test "$status" = 1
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
