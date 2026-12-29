package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
)

const imageUsage = "usage: fleet image build [--name NAME] [--runner-version X.Y.Z --runner-sha256 SHA256]"

// imageKind is the image the runners of this machine start from.
type imageKind struct {
	// name is the default one, sum and archive the pinned runner's.
	name, sum, archive string
	build              func(context.Context, imagebuild.Request, io.Writer) error
	// configuration says how a node's configuration names the finished image.
	configuration func(imagebuild.Request) string
}

var macImage = imageKind{name: imagebuild.DefaultName, sum: imagebuild.DefaultRunnerSHA256, archive: "osx-arm64", build: buildImage,
	configuration: func(request imagebuild.Request) string {
		return fmt.Sprintf(`
Name it in the node's configuration, under macosBurst:
  "baseVm": %q,
  "baseImageRunnerVersion": %q,
  "baseImageCapabilities": ["%s"]
`, request.Name, request.RunnerVersion, strings.Join(imagebuild.Capabilities, `", "`))
	}}

var linuxImage = imageKind{name: imagebuild.DefaultLinuxName, sum: imagebuild.DefaultLinuxRunnerSHA256, archive: "linux-x64", build: buildLinuxImage,
	configuration: func(request imagebuild.Request) string {
		return fmt.Sprintf(`
Name it in the node's configuration:
  "baseImageRunnerVersion": %q,
and under executor:
  "image": %q
`, request.RunnerVersion, imagebuild.LinuxReference(request.Name))
	}}

func imageFor(system string) imageKind {
	if system == "linux" {
		return linuxImage
	}
	return macImage
}

// runImage builds a base image (ADR 0109, ADR 0114). It reads no fleet state and asks
// the daemon nothing.
func runImage(ctx context.Context, args []string, stdout, stderr io.Writer, deps dependencies) int {
	if len(args) == 0 || args[0] != "build" {
		fmt.Fprintln(stderr, imageUsage)
		return exitUsage
	}
	flags := flag.NewFlagSet("fleet image build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("name", deps.image.name, "name of the finished image")
	version := flags.String("runner-version", imagebuild.DefaultRunnerVersion, "actions/runner release to install")
	sum := flags.String("runner-sha256", deps.image.sum, "SHA-256 of that release's "+deps.image.archive+" archive")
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
	if err := deps.image.build(ctx, request, stdout); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		if errors.Is(err, imagebuild.ErrInvalid) {
			return exitUsage
		}
		return exitFailure
	}
	fmt.Fprint(stdout, deps.image.configuration(request))
	return exitSuccess
}

// buildImage is the production wiring of the macOS build.
func buildImage(ctx context.Context, request imagebuild.Request, out io.Writer) error {
	builder, err := imagebuild.ForThisHost(out)
	if err != nil {
		return err
	}
	return builder.Build(ctx, request)
}

// buildLinuxImage is the production wiring of the Linux build.
func buildLinuxImage(ctx context.Context, request imagebuild.Request, out io.Writer) error {
	builder, err := imagebuild.LinuxForThisHost(out)
	if err != nil {
		return err
	}
	return builder.Build(ctx, request)
}
