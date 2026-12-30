// Package cli turns command line arguments into calls to the other packages.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"

	"github.com/anefo/runner/internal/config"
	"github.com/anefo/runner/internal/menu"
	"github.com/anefo/runner/internal/plan"
	"github.com/anefo/runner/internal/project"
	"github.com/anefo/runner/internal/request"
)

// Exit codes that other tools can rely on.
const (
	exitOK      = 0
	exitFailed  = 1
	exitInvalid = 2 // the request was wrong, so nothing started
)

var (
	// errBadFlags marks errors that the flag package has already printed.
	errBadFlags        = errors.New("bad flags")
	errUnknownArgument = errors.New("unknown argument")
)

// Program says how a person starts us, for the help.
type Program struct {
	Menu  string // such as "runner", or "anefo" when we are a part of that
	Build string // with flags or JSON, such as "anefo build"
}

// Run executes one command and returns the exit code for the process.
func Run(ctx context.Context, program Program, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := run(ctx, program, args, stdin, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.Is(err, errBadFlags):
		return exitInvalid
	}

	_, _ = fmt.Fprintln(stderr, "error:", err)
	if errors.Is(err, request.ErrInvalid) || errors.Is(err, plan.ErrRejected) || errors.Is(err, errUnknownArgument) || errors.Is(err, errKeepApps) || errors.Is(err, errNoRequest) {
		return exitInvalid
	}
	return exitFailed
}

func run(ctx context.Context, program Program, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "init" {
		return runInit(ctx, program, args[1:], stdin, stdout, stderr)
	}
	return runBuild(ctx, program, args, stdin, stdout, stderr)
}

// untilStopped returns a context that ends when someone asks us to stop.
func untilStopped(ctx context.Context) (stoppable context.Context, stop context.CancelFunc) {
	return signal.NotifyContext(ctx, menu.StopSignals()...)
}

// errConfigExists keeps the config that is there, because people can edit it by hand.
var errConfigExists = errors.New(config.FileName + " already exists, delete it to create a new one")

const (
	keepConfig    = "No, keep it"
	replaceConfig = "Yes, replace it"
)

// runInit writes anefo.json. All it shows goes to stderr, next to its questions.
func runInit(ctx context.Context, program Program, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(program.Menu+" init", flag.ContinueOnError)
	flags.SetOutput(stderr)
	yes := flags.Bool("yes", false, "Save without asking whether the result is correct")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errBadFlags, err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%w: %q", errUnknownArgument, flags.Arg(0))
	}

	// init starts other programs, the install and Gradle, and they have to stop
	// when we do. Everywhere else Go's default is right: the program exits at once.
	ctx, stop := untilStopped(ctx)
	defer stop()
	if _, err := menu.PrintLogo(stdin, stderr); err != nil {
		return err
	}
	choose := func(question string, options []string) (string, error) {
		return menu.Choose(stdin, stderr, question, options)
	}
	// In a wrong folder, stop before the install can change anything.
	if _, _, err := project.Platforms("."); err != nil {
		return err
	}
	keep, err := keepOldConfig(choose)
	if err != nil {
		return err
	}
	if keep {
		return printf(stdout, "Kept %s, nothing changed\n", config.FileName)
	}
	install, err := findInstall(ctx, choose, stdin, stderr)
	if err != nil {
		return err
	}
	if err := printf(stderr, "Reading the project. Gradle can take a few minutes the first time\n"); err != nil {
		return err
	}
	parts, err := project.FindParts(ctx, ".")
	if err != nil {
		return err
	}
	if err := printf(stderr, "package manager: %s\ninstall folder: %s\n", install.Manager, install.Folder); err != nil {
		return err
	}
	environments, err := chooseEnvironments(choose, stderr, parts, *yes)
	if err != nil {
		return err
	}
	if err := config.Save(".", newConfig(install.Manager, environments)); err != nil {
		return err
	}
	return printf(stdout, "Saved %s\n", config.FileName)
}

// keepOldConfig asks before the slow part, so nobody waits for Gradle in vain.
func keepOldConfig(choose chooseFunc) (bool, error) {
	found, err := config.Exists(".")
	if err != nil || !found {
		return false, err
	}
	answer, err := choose(config.FileName+" already exists. Replace it?", []string{keepConfig, replaceConfig})
	if errors.Is(err, menu.ErrNotTerminal) {
		return false, errConfigExists
	}
	return answer != replaceConfig, err
}

// errLockfileNeeded stops init, because the package manager decides where a
// workspace is installed. Until the lockfile exists, the folder is only a guess.
var errLockfileNeeded = errors.New("a lockfile is needed")

const (
	runInstallNow   = "Yes, run it now"
	runInstallLater = "No, I will run it myself"
)

// chooseFunc asks the person to pick one of the options.
type chooseFunc func(question string, options []string) (string, error)

// findInstall asks the person only when the project does not make it clear. When
// nobody can answer, like in CI, it returns the error that made it want to ask.
func findInstall(ctx context.Context, choose chooseFunc, stdin io.Reader, stderr io.Writer) (project.Install, error) {
	install, unclear := project.FindInstall(".")
	var several *project.SeveralManagersError
	switch {
	case errors.As(unclear, &several):
		manager, err := choose("Found several lockfiles. Which package manager is right?", several.Managers)
		if errors.Is(err, menu.ErrNotTerminal) {
			return project.Install{}, unclear
		}
		if err != nil {
			return project.Install{}, err
		}
		return project.Install{Manager: manager, Folder: several.Folder},
			printf(stderr, "Builds need one lockfile. Keep the one for %s and delete the others.\n", manager)

	case errors.Is(unclear, project.ErrNoLockfile):
		manager, err := choose("No lockfile found. Which package manager do you use?", project.Managers())
		if errors.Is(err, menu.ErrNotTerminal) {
			return project.Install{}, unclear
		}
		if err != nil {
			return project.Install{}, err
		}
		return createLockfile(ctx, choose, stdin, stderr, manager)
	}
	return install, unclear
}

// createLockfile runs the install only after the person agrees, because it
// downloads packages, runs their scripts and changes the project.
func createLockfile(ctx context.Context, choose chooseFunc, stdin io.Reader, stderr io.Writer, manager string) (project.Install, error) {
	command := manager + " install"
	// No comes first, so pressing Enter twice by accident installs nothing.
	answer, err := choose(fmt.Sprintf("Run '%s' now to create the lockfile?", command), []string{runInstallLater, runInstallNow})
	if err != nil {
		return project.Install{}, err
	}
	if answer != runInstallNow {
		return project.Install{}, fmt.Errorf("%w, create it with '%s' and run init again", errLockfileNeeded, command)
	}
	restore := menu.KeepSettings(stdin)
	err = project.RunInstall(ctx, ".", manager, stdin, stderr)
	if err := errors.Join(err, restore()); err != nil {
		return project.Install{}, err
	}
	install, err := project.FindInstall(".")
	if errors.Is(err, project.ErrNoLockfile) {
		return project.Install{}, fmt.Errorf("%w, but '%s' did not create one, check its settings", errLockfileNeeded, command)
	}
	return install, err
}

func printf(w io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}
