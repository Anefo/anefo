package project

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/anefo/runner/internal/process"
)

// Errors returned by the functions that ask Xcode.
var (
	ErrUnknownConfiguration = errors.New("this iOS configuration does not exist")
	ErrNoXcodeProject       = errors.New("no Xcode project found in the ios folder")
	ErrSeveralWorkspaces    = errors.New("several Xcode workspaces found, only one is supported")
	ErrNoIOSApp             = errors.New("xcode built no app")
	ErrSeveralIOSApps       = errors.New("the iOS scheme builds several apps, only one is supported")
	ErrOtherEnvFile         = errors.New("the app got another env file")
)

// xcodeSilence is long, because one step can compile a lot without printing anything.
const xcodeSilence = 30 * time.Minute

// CheckIOSConfiguration asks Xcode whether the app has this configuration.
func CheckIOSConfiguration(ctx context.Context, app, configuration string) error {
	folder := filepath.Join(app, "ios")
	projects, err := fs.Glob(os.DirFS(folder), "*.xcodeproj")
	if err != nil {
		return fmt.Errorf("find the Xcode project: %w", err)
	}
	if len(projects) == 0 {
		return ErrNoXcodeProject
	}
	var all []string
	for _, name := range projects {
		var list struct {
			Project struct {
				Configurations []string `json:"configurations"`
			} `json:"project"`
		}
		if err := askXcode(ctx, folder, &list, "-list", "-json", "-project", name); err != nil {
			return err
		}
		all = append(all, list.Project.Configurations...)
	}
	if !slices.Contains(all, configuration) {
		return fmt.Errorf("%w: %q, the app has %s", ErrUnknownConfiguration, configuration, strings.Join(all, ", "))
	}
	return nil
}

// askXcode runs xcodebuild for an answer in JSON.
func askXcode(ctx context.Context, folder string, answer any, args ...string) error {
	var output, problems bytes.Buffer
	err := process.RunAlone(ctx, process.Command{
		Name: "xcodebuild", Args: args, Dir: folder, Output: &output, Errors: &problems, MayBeSilent: 10 * time.Minute,
	})
	if err != nil {
		return fmt.Errorf("ask Xcode: %w\n%s", err, bytes.TrimSpace(problems.Bytes()))
	}
	if err := json.Unmarshal(output.Bytes(), answer); err != nil {
		return fmt.Errorf("read the answer of Xcode: %w", err)
	}
	return nil
}

// IOSBuild says what Xcode has to build.
type IOSBuild struct {
	Scheme        string
	Configuration string
	EnvFile       string // empty when the environment has none
	// WorkFolder is for Xcode's own files, which take several GB. The app is in it too.
	WorkFolder string
}

// IOSApp is an app that Xcode builds.
type IOSApp struct {
	Path     string            // where Xcode puts it
	Settings map[string]string // of its target. They can have values of the env file
	Env      []string          // what Xcode got
	// Processor has the extra option that makes Xcode build only for this Mac, if any.
	Processor []string
}

// arguments returns what xcodebuild needs to know, and its environment.
func (build IOSBuild) arguments(folder string) (args, environment []string, err error) {
	container, err := xcodeContainer(folder)
	if err != nil {
		return nil, nil, err
	}
	args = slices.Concat(container, []string{
		"-scheme", build.Scheme,
		"-configuration", build.Configuration,
		"-destination", "generic/platform=iOS Simulator",
		"-derivedDataPath", build.WorkFolder,
		"COMPILER_INDEX_STORE_ENABLE=NO", // only the editor needs it
	})
	if build.EnvFile != "" {
		// As a build setting it reaches the scripts of all targets, and wins over the
		// ENVFILE that a Podfile may set for one of them.
		args = append(args, "ENVFILE="+build.EnvFile)
	}
	return args, append(EnvironmentFor(build.EnvFile),
		"RCT_NO_LAUNCH_PACKAGER=1", // a debug build would open a terminal window
		"NSUnbufferedIO=YES",       // print at once, so we see that it is alive
	), nil
}

// AskIOSApp returns what BuildIOS has returned for the same project, without a build. The
// target is from the settings of that time.
func AskIOSApp(ctx context.Context, app string, build IOSBuild, target string, processor []string) (IOSApp, error) {
	folder := filepath.Join(app, "ios")
	args, environment, err := build.arguments(folder)
	if err != nil {
		return IOSApp{}, err
	}
	targets, err := askTargets(ctx, folder, append(args, processor...))
	if err != nil {
		return IOSApp{}, err
	}
	for _, one := range targets {
		if one.isApp && one.settings["TARGET_NAME"] == target {
			return IOSApp{Path: one.path, Settings: one.settings, Env: environment, Processor: processor}, nil
		}
	}
	return IOSApp{}, ErrNoIOSApp
}

// BuildIOS builds the app for the iOS simulator. The app is a folder, and needs no
// certificate. All that Xcode prints goes to the log.
func BuildIOS(ctx context.Context, app string, build IOSBuild, log io.Writer) (IOSApp, error) {
	folder := filepath.Join(app, "ios")
	args, environment, err := build.arguments(folder)
	if err != nil {
		return IOSApp{}, err
	}
	targets, err := askTargets(ctx, folder, args)
	if err != nil {
		return IOSApp{}, err
	}
	architecture, err := macArchitecture(ctx)
	if err != nil {
		return IOSApp{}, err
	}
	processor := oneArchitecture(targets, architecture)
	args = append(args, processor...)
	err = process.RunAlone(ctx, process.Command{
		Name: "xcodebuild", Args: append(slices.Clone(args), "build"), Dir: folder, Env: environment, Output: log, MayBeSilent: xcodeSilence,
	})
	if err != nil {
		return IOSApp{}, fmt.Errorf("run xcodebuild: %w", err)
	}
	if err := checkEnvFileUsed(folder, build.EnvFile, sharedEnvFile); err != nil {
		return IOSApp{}, err
	}
	// We ask again, because a scheme can write a file with settings when its build starts,
	// and the name of the app can come from there.
	if targets, err = askTargets(ctx, folder, args); err != nil {
		return IOSApp{}, err
	}
	built, err := builtApp(targets)
	if err != nil {
		return IOSApp{}, err
	}
	return IOSApp{Path: built.path, Settings: built.settings, Env: environment, Processor: processor}, nil
}

// xcodeContainer returns the arguments that say what to open. CocoaPods makes a
// workspace, and a project without it can have only the project itself.
func xcodeContainer(folder string) ([]string, error) {
	for _, kind := range []struct{ option, pattern string }{{"-workspace", "*.xcworkspace"}, {"-project", "*.xcodeproj"}} {
		found, err := fs.Glob(os.DirFS(folder), kind.pattern)
		if err != nil {
			return nil, fmt.Errorf("find the Xcode project: %w", err)
		}
		if len(found) > 1 {
			return nil, fmt.Errorf("%w: %s", ErrSeveralWorkspaces, strings.Join(found, ", "))
		}
		if len(found) == 1 {
			return []string{kind.option, found[0]}, nil
		}
	}
	return nil, ErrNoXcodeProject
}

// target is one thing that a scheme builds, such as the app or an extension in it.
type target struct {
	path          string
	isApp         bool
	architectures []string // for which Xcode would build it
	settings      map[string]string
}

// askTargets asks Xcode what the scheme builds, and where it puts that.
func askTargets(ctx context.Context, folder string, args []string) ([]target, error) {
	var answer []struct {
		Settings map[string]string `json:"buildSettings"`
	}
	if err := askXcode(ctx, folder, &answer, append(slices.Clone(args), "-showBuildSettings", "-json")...); err != nil {
		return nil, err
	}
	var targets []target
	for _, one := range answer {
		excluded := strings.Fields(one.Settings["EXCLUDED_ARCHS"])
		targets = append(targets, target{
			path:  filepath.Join(one.Settings["TARGET_BUILD_DIR"], one.Settings["FULL_PRODUCT_NAME"]),
			isApp: one.Settings["PRODUCT_TYPE"] == "com.apple.product-type.application",
			architectures: slices.DeleteFunc(strings.Fields(one.Settings["ARCHS"]), func(name string) bool {
				return slices.Contains(excluded, name)
			}),
			settings: one.Settings,
		})
	}
	return targets, nil
}

// macArchitecture returns what the processor of this Mac is called. Go knows only for which
// one we were compiled, and Apple's processors also run programs for Intel's.
func macArchitecture(ctx context.Context) (string, error) {
	// With -i, a name that an Intel Mac does not know is no error.
	output, err := exec.CommandContext(ctx, "sysctl", "-in", "hw.optional.arm64").Output()
	if err != nil {
		return "", fmt.Errorf("ask for the processor: %w", err)
	}
	if strings.TrimSpace(string(output)) == "1" {
		return "arm64", nil
	}
	return "x86_64", nil
}

// oneArchitecture returns the build setting that makes Xcode compile only for the
// processor of this Mac, and so of its simulator. Otherwise it compiles everything
// twice, for Apple's processors and for Intel's. Some projects have a library that works
// with only one of them. They exclude the other one, and then the project decides.
func oneArchitecture(targets []target, name string) []string {
	if len(targets) == 0 {
		return nil
	}
	for _, one := range targets {
		if !slices.Contains(one.architectures, name) {
			return nil
		}
	}
	return []string{"ARCHS=" + name}
}

// builtApp returns the app that the build has made. Not every target of a scheme is built.
func builtApp(targets []target) (target, error) {
	var apps []target
	var names []string
	for _, one := range targets {
		if !one.isApp || slices.ContainsFunc(apps, func(app target) bool { return app.path == one.path }) {
			continue
		}
		if found, err := exists(one.path); err != nil {
			return target{}, err
		} else if found {
			apps = append(apps, one)
			names = append(names, filepath.Base(one.path))
		}
	}
	switch len(apps) {
	case 0:
		return target{}, ErrNoIOSApp
	case 1:
		return apps[0], nil
	}
	return target{}, fmt.Errorf("%w: %s", ErrSeveralIOSApps, strings.Join(names, ", "))
}

// sharedEnvFile is a file that react-native-config prefers over ENVFILE. All projects
// on a machine share it, so it can still say what another project wanted.
const sharedEnvFile = "/tmp/envfile"

// checkEnvFileUsed runs after the build, because a scheme can write the shared file when
// its build starts. That is a common way to choose the env file in Xcode.
func checkEnvFileUsed(folder, envFile, shared string) error {
	pods, err := os.ReadFile(filepath.Join(folder, "Podfile.lock")) //nolint:gosec // in the app folder
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read Podfile.lock: %w", err)
	}
	if !bytes.Contains(pods, []byte("react-native-config")) {
		return nil
	}
	used, err := os.ReadFile(shared) //nolint:gosec // it has only the name of an env file
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", shared, err)
	}
	wanted := cmp.Or(envFile, ".env") // what react-native-config takes without a name
	if name := strings.TrimSpace(string(used)); name != wanted {
		return fmt.Errorf("%w: %s says %q, and react-native-config uses that instead of %s. Delete the file, or the step that writes it",
			ErrOtherEnvFile, shared, name, wanted)
	}
	return nil
}
