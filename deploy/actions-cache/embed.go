// Package runnerimage is the recipe of the Linux runner image, which `fleet image build`
// carries in its own executable (ADR 0114).
package runnerimage

import "embed"

// Files is everything the build of Containerfile.base reads from this directory.
//
//go:embed Containerfile.base runner-tools.txt install-runner-tools.sh
var Files embed.FS
