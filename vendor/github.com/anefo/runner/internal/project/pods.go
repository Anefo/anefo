package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/anefo/runner/internal/process"
)

// Errors returned by InstallPods.
var (
	ErrOutdatedPods     = errors.New("the file Podfile.lock does not match the project, run pod install on your machine and commit it")
	ErrCocoaPodsVersion = errors.New("the wrong CocoaPods version")
	ErrNoBundler        = errors.New("the project has a Gemfile with CocoaPods, but Bundler is not on this machine, install Ruby first")
	ErrNoCocoaPods      = errors.New("the program pod is not on this machine, install CocoaPods or add it to a Gemfile in the project")
)

var (
	lockedGem     = regexp.MustCompile(`(?m)^    cocoapods \(`)
	wantedGem     = regexp.MustCompile(`(?m)^\s*gem\s*\(?\s*['"]cocoapods['"]`)
	lockedVersion = regexp.MustCompile(`(?m)^COCOAPODS: (\S+)`)
	versionLine   = regexp.MustCompile(`(?m)^\d+\.\d+\S*$`)
)

// Pods says how to install the pods of an app.
type Pods struct {
	App     string
	EnvFile string // empty when the environment has none
	// GemFolder is where the gems go, unless the project's .bundle/config names a place.
	GemFolder string
}

// InstallPods installs exactly what Podfile.lock says, or fails. An app without a
// Podfile needs nothing. If the project has a Gemfile with CocoaPods, that decides which
// version runs, and not the machine. Everything the tools print goes to the log.
func InstallPods(ctx context.Context, pods Pods, log io.Writer) error {
	folder := filepath.Join(pods.App, "ios")
	if found, err := exists(filepath.Join(folder, "Podfile")); err != nil || !found {
		return err
	}
	// Which Gemfile to use is for us to find out, whatever this machine says.
	environment := slices.DeleteFunc(EnvironmentFor(pods.EnvFile), func(variable string) bool {
		return strings.HasPrefix(variable, "BUNDLE_GEMFILE=") || strings.HasPrefix(variable, "BUNDLE_LOCKFILE=")
	})
	if os.Getenv("LANG") == "" { // CocoaPods stops without it, and CI often has none
		environment = append(environment, "LANG=en_US.UTF-8")
	}
	run := func(folder string, command ...string) (string, error) {
		var printed bytes.Buffer
		err := process.RunAlone(ctx, process.Command{
			Name: command[0], Args: command[1:], Dir: folder, Env: environment,
			Output: io.MultiWriter(log, &printed), MayBeSilent: xcodeSilence,
		})
		if err != nil {
			return printed.String(), fmt.Errorf("run %s: %w", strings.Join(command, " "), err)
		}
		return printed.String(), nil
	}

	pod := []string{"pod"}
	gemfile, err := findGemfile(folder)
	if err != nil {
		return err
	}
	if gemfile != "" {
		lock := gemfile + ".lock"
		isLocked, err := exists(lock)
		if err != nil {
			return err
		}
		config, err := copyBundlerConfig(filepath.Dir(gemfile))
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(config) }()
		environment = append(environment, "BUNDLE_GEMFILE="+gemfile, "BUNDLE_PATH="+pods.GemFolder, "BUNDLE_APP_CONFIG="+config)
		if isLocked {
			environment = append(environment, "BUNDLE_FROZEN=true") // fail when it is outdated
		} else {
			// Bundler makes the file. It is not ours to add to the project.
			defer func() { _ = os.Remove(lock) }()
		}
		if _, err := run(filepath.Dir(gemfile), "bundle", "install"); errors.Is(err, exec.ErrNotFound) {
			return ErrNoBundler
		} else if err != nil {
			return err
		}
		pod = []string{"bundle", "exec", "pod"}
	}

	version, err := run(folder, append(slices.Clone(pod), "--version")...)
	if errors.Is(err, exec.ErrNotFound) {
		return ErrNoCocoaPods
	}
	if err != nil {
		return err
	}
	if err := checkPodVersion(folder, version, gemfile != ""); err != nil {
		return err
	}
	printed, err := run(folder, append(pod, "install", "--deployment")...)
	if err != nil && strings.Contains(printed, "deployment mode") {
		return fmt.Errorf("%w: %w", ErrOutdatedPods, err)
	}
	return err
}

// copyBundlerConfig returns a new folder with the Bundler settings of the project. Old
// versions of Bundler write there what they are told for one run, and that must not
// change the project. A relative path in it still starts at the Gemfile.
func copyBundlerConfig(root string) (folder string, err error) {
	source := os.Getenv("BUNDLE_APP_CONFIG") // set in the Ruby images of Docker
	if source == "" {
		source = ".bundle"
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(root, source)
	}
	content, err := os.ReadFile(filepath.Join(source, "config")) //nolint:gosec // of the project
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the settings of Bundler: %w", err)
	}
	folder, err = os.MkdirTemp("", "anefo-bundler-")
	if err != nil {
		return "", fmt.Errorf("copy the settings of Bundler: %w", err)
	}
	// It can have a password for a gem server, so only we may read it.
	if err := os.WriteFile(filepath.Join(folder, "config"), content, 0o600); err != nil { //nolint:gosec // in a folder that we made
		return "", errors.Join(fmt.Errorf("copy the settings of Bundler: %w", err), os.RemoveAll(folder))
	}
	return folder, nil
}

// findGemfile returns the Gemfile that Bundler would use in this folder, when it has
// CocoaPods in it. It looks in the folders above too, up to the top of the repo.
func findGemfile(folder string) (string, error) {
	for {
		path := filepath.Join(folder, "Gemfile")
		content, err := os.ReadFile(path) //nolint:gosec // in the project
		if err == nil {
			lock, err := os.ReadFile(path + ".lock") //nolint:gosec // in the project
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("read Gemfile.lock: %w", err)
			}
			if lockedGem.Match(lock) || wantedGem.Match(content) {
				return path, nil
			}
			// It is for other tools, such as fastlane. There can be another one above it.
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("read Gemfile: %w", err)
		}
		isRepoTop, err := exists(filepath.Join(folder, ".git"))
		if err != nil {
			return "", err
		}
		parent := filepath.Dir(folder)
		if isRepoTop || parent == folder {
			return "", nil
		}
		folder = parent
	}
}

// checkPodVersion compares the version that runs with the one in Podfile.lock. CocoaPods
// would refuse another version too, but only with a list of checksums.
func checkPodVersion(folder, printed string, isFromGemfile bool) error {
	content, err := os.ReadFile(filepath.Join(folder, "Podfile.lock")) //nolint:gosec // in the project
	if errors.Is(err, fs.ErrNotExist) {
		return nil // pod install says so itself
	}
	if err != nil {
		return fmt.Errorf("read Podfile.lock: %w", err)
	}
	wanted := lockedVersion.FindSubmatch(content)
	versions := versionLine.FindAllString(printed, -1) // Ruby can print warnings before it
	if wanted == nil || len(versions) == 0 {
		return nil
	}
	want, got := string(wanted[1]), versions[len(versions)-1]
	if got == want {
		return nil
	}
	if isFromGemfile {
		return fmt.Errorf("%w: Podfile.lock was made with %s, but the Gemfile of the project gives %s. "+
			"Run 'bundle exec pod install' on your machine, and commit Podfile.lock and Gemfile.lock", ErrCocoaPodsVersion, want, got)
	}
	return fmt.Errorf("%w: Podfile.lock was made with %s, but this machine has %s. "+
		"Add a Gemfile with CocoaPods to the project, so every machine uses the same version", ErrCocoaPodsVersion, want, got)
}
