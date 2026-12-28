package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adminapi"
)

// runSetup installs this Mac as a node, or removes what that installed (ADR 0110).
// Neither takes a flag: the operator answers at the terminal.
func runSetup(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "usage: fleet %s\n", args[0])
		return exitUsage
	}
	node, err := deps.setup(stdout, deps.command, deps.buildVersion())
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return exitFailure
	}
	code := exitSuccess
	node.WriteConfig = deps.writeConfig
	node.Doctor = setupDoctor(deps, stdout, stderr, &code)
	action := node.Run
	if args[0] == "uninstall" {
		action = node.Remove
	}
	if err := action(ctx); err != nil {
		fmt.Fprintf(stderr, "\n%v\n", err)
		return exitFailure
	}
	return code
}

// setupDoctor ends a setup with the daemon's own verdict, which decides the exit code.
func setupDoctor(deps dependencies, stdout, stderr io.Writer, code *int) func(context.Context) {
	return func(ctx context.Context) {
		client, err := deps.newClient(adminapi.DefaultEndpoint(), 30*time.Second)
		if err != nil {
			*code = remoteError(stderr, err)
			return
		}
		*code = runDoctor(ctx, client, "table", stdout, stderr)
	}
}
