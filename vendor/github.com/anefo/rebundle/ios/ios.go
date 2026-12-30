// Package ios puts new JavaScript into a finished iOS app, without a build in Xcode.
//
// It does not know how a project makes its JavaScript, and does not guess. It runs the same
// script that Xcode runs, with the same settings and in the same place. Prove shows for one
// project that the result is the same app as from Xcode, byte by byte.
package ios

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anefo/rebundle/internal/program"
)

// Reasons why an app needs a build in Xcode.
var (
	ErrNotSimulator = errors.New("only apps for the simulator can get new JavaScript, the others need a certificate")
	ErrNoJavaScript = errors.New("the app has no JavaScript in it, as in a debug build")
	ErrExpoUpdates  = errors.New("the app has a list of its JavaScript from expo-updates, and only a build makes a new one")
	ErrMoreInside   = errors.New("something inside of the app has its own JavaScript, such as an extension")
	ErrNotMade      = errors.New("the script of the project did not make the JavaScript")
	ErrNotTheSame   = errors.New("without a change in the project the app is not the same as from Xcode")
)

// ErrSamePlace means that a swap would delete the finished app, because it is where the new
// one goes. Keep a copy somewhere else first.
var ErrSamePlace = errors.New("the finished app has to be in another place than the new one")

// Build is what is known about the build that made the finished app.
type Build struct {
	// Settings of the target of the app, from xcodebuild -showBuildSettings -json with the
	// same options as the build.
	Settings map[string]string
	// Env is the environment that xcodebuild got.
	Env []string
	// Harmless has the names of scripts in the Xcode project that have nothing to do with
	// JavaScript. With any other script we do not know, so there is no swap.
	Harmless []string
	// Run starts a program and waits for it. When the context ends, it also has to stop what
	// the program started. Without Run we do that ourselves.
	Run func(cmd *exec.Cmd) error
}

// App returns the place where Xcode puts the app, and Swap too. It has to be the same,
// because Hermes writes the path of the JavaScript into the app.
func (b Build) App() string {
	return filepath.Join(b.Settings["TARGET_BUILD_DIR"], b.Settings["FULL_PRODUCT_NAME"])
}

// Swap makes the JavaScript of the project as it is now, and puts it into a copy of the
// finished app. The copy is at App, and the finished app stays as it is. All that the
// programs print goes to the log.
//
// It does not know what changed. Look first whether that is really only JavaScript.
func (b Build) Swap(ctx context.Context, finished string, log io.Writer) (err error) {
	if b.Settings["PLATFORM_NAME"] != "iphonesimulator" {
		return ErrNotSimulator
	}
	if err := b.complete(); err != nil {
		return err
	}
	made, err := b.findScript(ctx, log)
	if err != nil {
		return err
	}
	bundles, err := javaScript(finished)
	if err != nil {
		return err
	}

	app := b.App()
	if err := apart(finished, app); err != nil {
		return err
	}
	if err := os.RemoveAll(app); err != nil {
		return fmt.Errorf("remove the old app: %w", err)
	}
	defer func() { // half an app must not look like a finished one
		if err != nil {
			err = errors.Join(err, os.RemoveAll(app))
		}
	}()
	if err := os.CopyFS(app, os.DirFS(finished)); err != nil {
		return fmt.Errorf("copy the finished app: %w", err)
	}
	// Without the old JavaScript nobody can take it for the new one.
	for _, name := range bundles {
		if err := os.Remove(filepath.Join(app, name)); err != nil {
			return fmt.Errorf("remove the old JavaScript: %w", err)
		}
	}
	if err := b.runScript(ctx, made, log); err != nil {
		return err
	}
	now, err := javaScript(app)
	if errors.Is(err, ErrNoJavaScript) || err == nil && !slices.Equal(now, bundles) {
		return fmt.Errorf("%w: the app had %s, and now %s", ErrNotMade, strings.Join(bundles, ", "), strings.Join(now, ", "))
	}
	if err != nil {
		return err
	}
	return b.sign(ctx, app, log)
}

// Prove swaps the JavaScript right after a build in Xcode, when nothing has changed, and
// compares every file. If this works, the project can use Swap. If not, the error is
// ErrNotTheSame with the names of the files, and the project needs its full builds.
func (b Build) Prove(ctx context.Context, finished string, log io.Writer) error {
	if err := b.Swap(ctx, finished, log); err != nil {
		return err
	}
	names, err := differences(finished, b.App())
	if err != nil {
		return err
	}
	if len(names) > 0 {
		return fmt.Errorf("%w: %s", ErrNotTheSame, strings.Join(names, ", "))
	}
	return nil
}

// complete checks that the settings have all that we use.
func (b Build) complete() error {
	for _, name := range []string{"TARGET_BUILD_DIR", "FULL_PRODUCT_NAME", "TARGET_NAME", "PROJECT_FILE_PATH", "PROJECT_DIR"} {
		if b.Settings[name] == "" {
			return fmt.Errorf("the settings of Xcode have no %s", name) //nolint:err113 // a mistake of the caller
		}
	}
	if app := b.App(); !filepath.IsAbs(app) || filepath.Ext(app) != ".app" { // we delete it
		return fmt.Errorf("the settings of Xcode have no good place for the app: %q", app) //nolint:err113 // a mistake of the caller
	}
	return nil
}

// javaScript returns the names of the bundles in the app. Our script makes only those at
// the top, so with others the app would get only a part of the new JavaScript.
func javaScript(app string) ([]string, error) {
	var bundles []string
	err := fs.WalkDir(os.DirFS(app), ".", func(name string, _ fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case path.Ext(name) == ".jsbundle" && path.Dir(name) != ".":
			return fmt.Errorf("%w: %s", ErrMoreInside, name)
		case path.Ext(name) == ".jsbundle":
			bundles = append(bundles, name)
		case path.Base(name) == "app.manifest" && path.Base(path.Dir(name)) == "EXUpdates.bundle":
			return ErrExpoUpdates
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find the JavaScript: %w", err)
	}
	if len(bundles) == 0 {
		return nil, ErrNoJavaScript
	}
	return bundles, nil
}

// sign renews the signature, which has a hash of every file. An app for the simulator
// needs no certificate for that.
func (b Build) sign(ctx context.Context, app string, log io.Writer) error {
	if _, err := os.Stat(filepath.Join(app, "_CodeSignature")); errors.Is(err, fs.ErrNotExist) {
		return nil // the project does not sign for the simulator
	} else if err != nil {
		return fmt.Errorf("look for the signature: %w", err)
	}
	for _, args := range [][]string{
		{"--force", "--sign", "-", "--timestamp=none", "--preserve-metadata=identifier,entitlements,flags", app},
		{"--verify", "--deep", "--strict", app},
	} {
		if err := b.run(exec.CommandContext(ctx, "codesign", args...), log); err != nil { //nolint:gosec // our own options
			return fmt.Errorf("sign the app: %w", err)
		}
	}
	return nil
}

// environment is what a script gets from Xcode, where every setting is a variable.
func (b Build) environment() []string {
	environment := slices.Clone(b.Env)
	for _, name := range slices.Sorted(maps.Keys(b.Settings)) {
		environment = append(environment, name+"="+b.Settings[name])
	}
	return environment
}

func (b Build) run(cmd *exec.Cmd, log io.Writer) error {
	if cmd.Env == nil {
		cmd.Env = b.Env
	}
	return program.Run(cmd, b.Run, log) //nolint:wrapcheck // the callers say what they wanted
}
