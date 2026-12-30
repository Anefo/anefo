// Package project finds out how a React Native project is set up.
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/anefo/runner/internal/process"
)

// Errors returned by FindInstall, RunInstall and InstallLocked.
var (
	ErrNoPackageJSON   = errors.New("no package.json in the app folder")
	ErrNoLockfile      = errors.New("no lockfile found, create one with your package manager")
	ErrSeveralManagers = errors.New("lockfiles from several package managers, keep only one")
	ErrUnknownManager  = errors.New("unknown package manager")
)

// SeveralManagersError says which lockfiles were found, so a caller can ask which
// one is right. It matches ErrSeveralManagers.
type SeveralManagersError struct {
	Managers []string
	Folder   string
}

func (e *SeveralManagersError) Error() string {
	return fmt.Sprintf("%v: %s in %s", ErrSeveralManagers, strings.Join(e.Managers, ", "), e.Folder)
}

// Unwrap makes errors.Is(err, ErrSeveralManagers) true.
func (e *SeveralManagersError) Unwrap() error { return ErrSeveralManagers }

// Managers lists the supported package managers.
func Managers() []string { return []string{"npm", "yarn", "pnpm", "bun"} }

var managerForLockfile = map[string]string{
	"package-lock.json": "npm",
	"yarn.lock":         "yarn",
	"pnpm-lock.yaml":    "pnpm",
	"bun.lock":          "bun",
	"bun.lockb":         "bun",
}

// Install says how and where to install the packages of an app.
type Install struct {
	Manager string
	Folder  string
}

// FindInstall looks for a lockfile in the app folder and then in its parents,
// because in a monorepo the lockfile is usually at the top. It stops at the
// folder that holds .git, so it never uses a lockfile from outside the repo.
func FindInstall(app string) (Install, error) {
	folder, err := filepath.Abs(app)
	if err != nil {
		return Install{}, fmt.Errorf("find app folder: %w", err)
	}
	if found, err := exists(filepath.Join(folder, "package.json")); err != nil {
		return Install{}, err
	} else if !found {
		return Install{}, ErrNoPackageJSON
	}
	for {
		managers, err := managersIn(folder)
		if err != nil {
			return Install{}, err
		}
		switch len(managers) {
		case 0:
		case 1:
			return Install{Manager: managers[0], Folder: folder}, nil
		default:
			return Install{}, &SeveralManagersError{Managers: managers, Folder: folder}
		}

		isRepoTop, err := exists(filepath.Join(folder, ".git"))
		if err != nil {
			return Install{}, err
		}
		parent := filepath.Dir(folder)
		if isRepoTop || parent == folder {
			return Install{}, ErrNoLockfile
		}
		folder = parent
	}
}

// RunInstall runs the package manager in the app folder, as if the person had typed
// the command: it can ask for a password on input, and everything it prints goes to
// output. When ctx ends, everything the install started is stopped too.
func RunInstall(ctx context.Context, app, manager string, input io.Reader, output io.Writer) error {
	if !slices.Contains(Managers(), manager) {
		return fmt.Errorf("%w: %s", ErrUnknownManager, manager)
	}
	cmd := exec.Command(manager, "install") //nolint:gosec,noctx // one of Managers, and process.Run stops it
	cmd.Dir = app
	cmd.Stdin = input
	cmd.Stdout = output
	cmd.Stderr = output
	if err := process.Run(ctx, cmd); err != nil {
		return fmt.Errorf("run %s install: %w", manager, err)
	}
	return nil
}

// ErrOutdatedLockfile means that package.json asks for something the lockfile does not
// have. A build would then use versions that nobody has tested.
var ErrOutdatedLockfile = errors.New("the lockfile does not match package.json, run the install on your machine and commit the lockfile")

// InstallLocked installs exactly what the lockfile says, or fails. It never asks
// anything and never changes the lockfile. Everything it prints goes to output.
func InstallLocked(ctx context.Context, install Install, output io.Writer) error {
	switch install.Manager {
	case "npm":
		printed, err := runLocked(ctx, install, output, "ci")
		if missing := missingFromNpmLock(printed); err != nil && len(missing) > 0 {
			return fmt.Errorf("%w:\n%s", ErrOutdatedLockfile, strings.Join(missing, "\n"))
		}
		return err
	case "pnpm", "bun":
		_, err := runLocked(ctx, install, output, "install", "--frozen-lockfile")
		return err
	case "yarn":
		if _, err := runLocked(ctx, install, output, "install", "--frozen-lockfile"); err != nil {
			return err
		}
		return checkYarnLock(ctx, install, output)
	}
	return fmt.Errorf("%w: %s", ErrUnknownManager, install.Manager)
}

// runLocked also returns what the package manager printed.
func runLocked(ctx context.Context, install Install, output io.Writer, args ...string) (string, error) {
	var printed bytes.Buffer
	both := io.MultiWriter(output, &printed)
	cmd := exec.Command(install.Manager, args...) //nolint:gosec,noctx // one of Managers, and process.Run stops it
	cmd.Dir = install.Folder
	cmd.Env = installEnvironment()
	cmd.Stdout = both
	cmd.Stderr = both
	// A package can leave a program running that keeps our output open. Without this we
	// would wait for that program too. What it prints later is lost.
	cmd.WaitDelay = time.Second
	// A new session has no terminal. So a script that asks something gets an error, and
	// does not wait for an answer that never comes.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := process.Run(ctx, cmd); err != nil {
		return printed.String(), fmt.Errorf("run %s %s: %w", install.Manager, strings.Join(args, " "), err)
	}
	return printed.String(), nil
}

// missingFromNpmLock returns the lines that say what is wrong with the lockfile. npm
// prints a long help text after them, so the end of the log does not have them.
func missingFromNpmLock(printed string) []string {
	if !strings.Contains(printed, "code EUSAGE") {
		return nil
	}
	const most = 10
	var lines []string
	for line := range strings.Lines(printed) {
		for _, start := range []string{"Missing: ", "Invalid: "} {
			if at := strings.Index(line, start); at >= 0 && len(lines) < most {
				lines = append(lines, strings.TrimSpace(line[at:]))
			}
		}
	}
	return lines
}

// checkYarnLock is for Yarn 1. In a workspace its install ignores that the lockfile is
// outdated, and only its check command sees it. Newer versions fail by themselves, and
// do not have that command.
func checkYarnLock(ctx context.Context, install Install, output io.Writer) error {
	version, err := runLocked(ctx, install, io.Discard, "--version")
	if err != nil {
		return err
	}
	isYarn1 := slices.ContainsFunc(strings.Fields(version), func(word string) bool { return strings.HasPrefix(word, "1.") })
	if !isYarn1 {
		return nil
	}
	printed, err := runLocked(ctx, install, output, "check", "--integrity")
	if err != nil && strings.Contains(printed, "Flags don't match") {
		// The project's .yarnrc can turn scripts off for the install only.
		printed, err = runLocked(ctx, install, output, "check", "--integrity", "--ignore-scripts")
	}
	for _, reason := range []string{"Lock files don't match", "Top level patterns don't match"} {
		if err != nil && strings.Contains(printed, reason) {
			return ErrOutdatedLockfile
		}
	}
	return err
}

// installEnvironment is ours, with two changes. CI tells package managers that nobody
// can answer. With NODE_ENV they could leave out the tools that build the app.
func installEnvironment() []string {
	environment := slices.DeleteFunc(os.Environ(), func(variable string) bool { return strings.HasPrefix(variable, "NODE_ENV=") })
	return append(environment, "CI=true")
}

func managersIn(folder string) ([]string, error) {
	var managers []string
	for lockfile, manager := range managerForLockfile {
		found, err := exists(filepath.Join(folder, lockfile))
		if err != nil {
			return nil, err
		}
		if found && !slices.Contains(managers, manager) {
			managers = append(managers, manager)
		}
	}
	slices.Sort(managers)
	return managers, nil
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check file: %w", err)
	}
	return true, nil
}
