package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

const imageUsage = "usage: fleet image build [--name NAME] [--runner-version X.Y.Z --runner-sha256 SHA256]"

// runImage builds a macOS base image (ADR 0109). It reads no fleet state and asks
// the daemon nothing: it makes VMs under names the fleet does not own.
func runImage(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) == 0 || args[0] != "build" {
		fmt.Fprintln(stderr, imageUsage)
		return exitUsage
	}
	flags := flag.NewFlagSet("fleet image build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("name", "macos-runner-base", "name of the finished image")
	version := flags.String("runner-version", imagebuild.DefaultRunnerVersion, "actions/runner release to install")
	sum := flags.String("runner-sha256", imagebuild.DefaultRunnerSHA256, "SHA-256 of that release's osx-arm64 archive")
	if err := flags.Parse(args[1:]); err != nil {
		return exitUsage
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if flags.NArg() != 0 || given["runner-version"] != given["runner-sha256"] {
		fmt.Fprintln(stderr, imageUsage)
		return exitUsage
	}
	request := imagebuild.Request{Name: *name, RunnerVersion: *version, RunnerSHA256: *sum}
	if err := deps.buildImage(ctx, request, stdout); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		if errors.Is(err, imagebuild.ErrInvalid) {
			return exitUsage
		}
		return exitFailure
	}
	fmt.Fprintf(stdout, `
Name it in the node's configuration, under macosBurst:
  "baseVm": %q,
  "baseImageRunnerVersion": %q,
  "baseImageCapabilities": ["%s"]
`, *name, *version, strings.Join(imagebuild.Capabilities, `", "`))
	return exitSuccess
}

// buildImage is the production wiring of the build.
func buildImage(ctx context.Context, request imagebuild.Request, out io.Writer) error {
	builder, err := imagebuild.ForThisHost(filepath.Join(hostpaths.Default().Root, "image-build"), out)
	if err != nil {
		return err
	}
	return builder.Build(ctx, request)
}
