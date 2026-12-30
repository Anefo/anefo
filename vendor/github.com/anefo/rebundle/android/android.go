// Package android puts new JavaScript into a finished APK, without a build in Gradle.
//
// It does not guess how a project makes its JavaScript. GradleScript asks the project's own
// Gradle task during a full build, and Swap runs the same programs with the same options.
// Prove shows for one project that the result is the same.
package android

import (
	"context"
	"crypto/sha256"
	_ "embed" // for the script
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/anefo/rebundle/internal/program"
)

// GradleScript is an init script. Run it with the full build:
//
//	gradlew --init-script <this> -Drebundle.variant=stagingRelease -Drebundle.output=<file>
//	  :app:assembleStagingRelease :app:rebundleRecord
//
// Then give the file to Read.
//
//go:embed record.init.gradle
var GradleScript []byte

// Reasons why an app needs a build in Gradle.
var (
	ErrNotKnown     = errors.New("could not find out how Gradle makes the JavaScript")
	ErrNoJavaScript = errors.New("the app has no JavaScript in it, as in a debug build")
	ErrMoreInside   = errors.New("the app has more than one bundle of JavaScript")
	ErrExpoUpdates  = errors.New("the app has a list of its JavaScript from expo-updates, and only a build makes a new one")
	ErrNewImage     = errors.New("the JavaScript uses an image that is new or has changed, and only a build puts it into an APK")
	ErrOtherKey     = errors.New("the app is not signed with a debug key")
	ErrNotMade      = errors.New("the bundler of the project did not make the JavaScript")
	ErrNotTheSame   = errors.New("without a change in the project the app is not the same as from Gradle")
)

// Build is how the project makes its JavaScript. It has no secrets and can be saved.
type Build struct {
	Root         string   `json:"root"`
	Node         []string `json:"node"`
	CLI          string   `json:"cli"`
	Command      string   `json:"command"`
	Entry        string   `json:"entry"`
	Config       string   `json:"config,omitempty"`
	Asset        string   `json:"asset"` // the name of the bundle, such as index.android.bundle
	Minify       bool     `json:"minify"`
	Dev          bool     `json:"dev"`
	ResetCache   bool     `json:"resetCache"`
	Extra        []string `json:"extra"`
	BundleFolder string   `json:"bundleFolder"`
	ImageFolder  string   `json:"imageFolder"`
	SourceMap    string   `json:"sourceMap"`
	Module       string   `json:"module"`           // the folder of the app in the Gradle project
	Project      string   `json:"project"`          // the folder of the Gradle project, mostly android
	Hermes       []string `json:"hermes,omitempty"` // empty when the app does not use it
	HermesFlags  []string `json:"hermesFlags,omitempty"`
	SDK          string   `json:"sdk"`
	BuildTools   string   `json:"buildTools"`
	Java         string   `json:"java"`
	// Images has a hash of each image that the JavaScript of the finished app uses.
	Images map[string]string `json:"images"`

	// Env is the environment that Gradle got.
	Env []string `json:"-"`
	// Run starts a program and waits for it. When the context ends, it also has to stop what
	// the program started. Without Run we do that ourselves.
	Run func(cmd *exec.Cmd) error `json:"-"`
}

// Read returns what GradleScript wrote. Call it right after the build, because it also looks
// at the images that the build has made.
func Read(file string) (Build, error) {
	content, err := os.ReadFile(file) //nolint:gosec // from the caller
	if err != nil {
		return Build{}, fmt.Errorf("read how Gradle makes the JavaScript: %w", err)
	}
	var build struct {
		Build
		Problem string `json:"problem"`
	}
	if err := json.Unmarshal(content, &build); err != nil {
		return Build{}, fmt.Errorf("read how Gradle makes the JavaScript: %w", err)
	}
	if build.Problem != "" {
		return Build{}, fmt.Errorf("%w: %s", ErrNotKnown, build.Problem)
	}
	if build.Root == "" {
		return Build{}, ErrNoJavaScript
	}
	build.Images, err = images(build.ImageFolder)
	return build.Build, err
}

// Swap makes the JavaScript of the project as it is now, and writes a copy of the finished
// APK with it. The finished one stays as it is. All that the programs print goes to the log.
//
// It does not know what changed. Look first whether that is really only JavaScript.
func (b Build) Swap(ctx context.Context, finished, app string, log io.Writer) (err error) {
	if err := check(finished, b.Asset); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(app), 0o750); err != nil {
		return fmt.Errorf("make the folder of the app: %w", err)
	}
	// We work next to the app and give it its name in the end. So half an app never looks like
	// a finished one, and it does not matter when both are the same file.
	work, err := os.MkdirTemp(filepath.Dir(app), ".rebundle-")
	if err != nil {
		return fmt.Errorf("make a folder for the app: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()

	javaScript, err := b.make(ctx, filepath.Join(work, "images"), log)
	if err != nil {
		return err
	}
	raw, aligned := filepath.Join(work, "raw.apk"), filepath.Join(work, "aligned.apk")
	if err := replace(finished, raw, "assets/"+b.Asset, javaScript); err != nil {
		return err
	}
	if err := b.align(ctx, raw, aligned, log); err != nil {
		return err
	}
	if err := b.sign(ctx, finished, aligned, log); err != nil {
		return err
	}
	if err := os.Rename(aligned, app); err != nil {
		return fmt.Errorf("save the app: %w", err)
	}
	return nil
}

// Prove swaps the JavaScript right after a build in Gradle, when nothing has changed, and
// compares every file in the APK. If this works, the project can use Swap. If not, the error
// is ErrNotTheSame with the names of the files, and the project needs its full builds.
func (b Build) Prove(ctx context.Context, finished, app string, log io.Writer) error {
	if err := b.Swap(ctx, finished, app, log); err != nil {
		return err
	}
	names, err := differences(finished, app)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		return fmt.Errorf("%w: %s", ErrNotTheSame, strings.Join(names, ", "))
	}
	return nil
}

// make does what the task createBundle<Variant>JsAndAssets does, at the same places, because
// their paths can be in the result. Only the images go to a folder of their own.
func (b Build) make(ctx context.Context, imageFolder string, log io.Writer) ([]byte, error) {
	bundle := filepath.Join(b.BundleFolder, b.Asset)
	compiled := bundle + ".hbc"
	for _, folder := range []string{b.BundleFolder, filepath.Dir(b.SourceMap), imageFolder} {
		if err := os.MkdirAll(folder, 0o750); err != nil {
			return nil, fmt.Errorf("make a folder for the JavaScript: %w", err)
		}
	}
	// Without the old JavaScript nobody can take it for the new one.
	for _, old := range []string{bundle, compiled, compiled + ".map"} {
		if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("remove the old JavaScript: %w", err)
		}
	}
	if err := b.run(ctx, log, slices.Concat(b.Node, b.bundlerOptions(bundle, imageFolder))...); err != nil {
		return nil, fmt.Errorf("run the bundler: %w", err)
	}
	if _, err := os.Stat(bundle); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotMade, err)
	}
	if len(b.Hermes) > 0 {
		options := slices.Concat([]string{"-w", "-emit-binary", "-max-diagnostic-width=80", "-out", compiled, bundle}, b.HermesFlags)
		if err := b.run(ctx, log, slices.Concat(b.Hermes, options)...); err != nil {
			return nil, fmt.Errorf("run the compiler of Hermes: %w", err)
		}
		if err := os.Rename(compiled, bundle); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotMade, err)
		}
		if err := os.Remove(compiled + ".map"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("remove the source map: %w", err)
		}
	}
	made, err := images(imageFolder)
	if err != nil {
		return nil, err
	}
	for name, hash := range made {
		// This one has the names of all the images, so it also changes when one is not used
		// anymore. A new image has a file of its own.
		if name != "raw/keep.xml" && b.Images[name] != hash {
			return nil, fmt.Errorf("%w: %s", ErrNewImage, name)
		}
	}
	content, err := os.ReadFile(bundle) //nolint:gosec // at the place that Gradle uses
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotMade, err)
	}
	return content, nil
}

func (b Build) bundlerOptions(bundle, imageFolder string) []string {
	options := []string{b.CLI, b.Command, "--platform", "android", "--dev", strconv.FormatBool(b.Dev)}
	if b.ResetCache {
		options = append(options, "--reset-cache")
	}
	options = append(options, "--entry-file", b.Entry, "--bundle-output", bundle, "--assets-dest", imageFolder, "--sourcemap-output", b.SourceMap)
	if b.Config != "" {
		options = append(options, "--config", b.Config)
	}
	options = append(options, "--minify", strconv.FormatBool(b.Minify))
	return append(append(options, b.Extra...), "--verbose")
}

// images returns a hash of each file in the folder.
func images(folder string) (map[string]string, error) {
	found := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path) //nolint:gosec // in the folder of the caller
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		name, err := filepath.Rel(folder, path)
		hash := sha256.Sum256(content)
		found[filepath.ToSlash(name)] = hex.EncodeToString(hash[:])
		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // an app can have no images
		return nil, fmt.Errorf("read the images: %w", err)
	}
	return found, nil
}

func (b Build) run(ctx context.Context, log io.Writer, command ...string) error {
	name, err := find(command[0], b.Env)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, name, command[1:]...) //nolint:gosec // as Gradle does it
	cmd.Dir, cmd.Env = b.Root, append(slices.Clone(b.Env), "JAVA_HOME="+b.Java)
	return program.Run(cmd, b.Run, log) //nolint:wrapcheck // the callers say what they wanted
}

// find looks for a program in the PATH of the caller's environment. Go would use our own, and
// that can have another version of Node.
func find(name string, environment []string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	for _, variable := range slices.Backward(environment) { // the last one counts
		folders, isPath := strings.CutPrefix(variable, "PATH=")
		if !isPath {
			continue
		}
		for _, folder := range filepath.SplitList(folders) {
			if found, err := exec.LookPath(filepath.Join(folder, name)); err == nil && filepath.IsAbs(found) {
				return found, nil
			}
		}
		break
	}
	return "", fmt.Errorf("%w: %s is not in the PATH", exec.ErrNotFound, name)
}
