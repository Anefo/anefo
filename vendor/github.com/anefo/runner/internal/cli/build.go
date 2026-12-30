package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/anefo/runner/internal/build"
	"github.com/anefo/runner/internal/menu"
	"github.com/anefo/runner/internal/plan"
	"github.com/anefo/runner/internal/request"
)

func usage(program Program) string {
	return strings.NewReplacer("MENU", program.Menu, "BUILD", program.Build).Replace(`Builds a React Native app.

  MENU        choose from a menu, in the app folder
  MENU init   create anefo.json for the app
  BUILD --project . --environment staging --platforms android,ios
  BUILD < request.json

With --full, everything is built again, also when only JavaScript has changed.

`)
}

const (
	// keepAppsVariable is not part of the request or of anefo.json, because it is about
	// the disk of this machine.
	keepAppsVariable = "ANEFO_KEEP_APPS"
	keepAppsDefault  = 5
)

var errKeepApps = errors.New(keepAppsVariable + " must be a number, 1 or more")

func keepApps() (int, error) {
	text := os.Getenv(keepAppsVariable)
	if text == "" {
		return keepAppsDefault, nil
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 {
		return 0, fmt.Errorf("%w, not %q", errKeepApps, text)
	}
	return number, nil
}

func runBuild(ctx context.Context, program Program, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(program.Build, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_ = printf(stderr, "%s", usage(program)) // nothing to do when the help cannot be shown
		flags.PrintDefaults()
	}
	app := flags.String("project", "", "Path to your React Native app folder")
	environment := flags.String("environment", "", "Name of an environment in anefo.json, like staging")
	platforms := flags.String("platforms", "", "What to build for: android, ios or both as android,ios")
	full := flags.Bool("full", false, "Build everything again, also when only JavaScript has changed")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errBadFlags, err)
	}

	if flags.NArg() > 0 {
		return fmt.Errorf("%w: %q", errUnknownArgument, flags.Arg(0))
	}

	// This comes before the questions, so nobody answers them in vain.
	keep, err := keepApps()
	if err != nil {
		return err
	}
	wanted := request.Build{Project: *app, Environment: *environment, Platforms: splitList(*platforms)}
	isAsked, logoRows, hasRequest := false, 0, false
	flags.Visit(func(given *flag.Flag) { hasRequest = hasRequest || given.Name != "full" })
	switch {
	case hasRequest:
		err = wanted.Check()
	case menu.CanAsk(stdin, stderr):
		isAsked = true
		wanted, logoRows, err = askBuild(stdin, stderr)
	case menu.IsTerminal(stdin): // waiting for JSON from a keyboard would look like a hang
		err = errNoRequest
	default:
		wanted, err = request.Read(stdin)
	}
	if err != nil {
		return err
	}
	ready, err := plan.New(wanted, runtime.GOOS)
	if err != nil {
		return err
	}

	// The install and Gradle have to stop when we do. Until here, Go's default is right.
	ctx, stop := untilStopped(ctx)
	defer stop()
	run := func(report build.Reporter) (build.Result, error) {
		return build.Run(ctx, ready, build.Options{KeepApps: keep, Full: *full}, report)
	}
	var result build.Result
	if isAsked {
		result, err = buildForPerson(ctx, wanted, logoRows, menu.IsTerminal(stdout), stdin, stderr, run)
	} else {
		result, err = run(build.Text(func(message string) error { return printf(stderr, "%s\n", message) }))
	}
	if len(result.Builds) == 0 || isAsked && menu.IsTerminal(stdout) {
		return err
	}
	return errors.Join(err, writeResult(stdout, result))
}

// writeResult is for programs. They get it for a failed build too, because it says where
// the log is.
func writeResult(stdout io.Writer, result build.Result) error {
	text, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("write the result: %w", err)
	}
	return printf(stdout, "%s\n", text)
}

func splitList(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}
