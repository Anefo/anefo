package project

import (
	"bytes"
	"context"
	_ "embed" // for variantsScript
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/anefo/rebundle/android"
	"github.com/anefo/runner/internal/process"
)

// Errors returned by the functions that ask Gradle.
var (
	ErrNoGradleWrapper = errors.New("android/gradlew is missing, add the Gradle wrapper to the project")
	ErrNoAndroidApp    = errors.New("no Android app module found in the android folder")
	ErrSeveralApps     = errors.New("several Android app modules found, only one is supported")
)

//go:embed variants.init.gradle
var variantsScript []byte

//go:embed build.init.gradle
var buildScript []byte

// AndroidVariant is one way to build the Android app, like stagingRelease.
type AndroidVariant struct {
	Module    string `json:"module"` // Gradle's path of the app, like :app
	Name      string `json:"name"`
	Flavor    string `json:"flavor"`
	BuildType string `json:"buildType"`
}

// AndroidFlavors asks Gradle for the flavors of the app, already combined when
// there are several groups, like freeDev. The list is empty when the app has no
// flavors or no android folder.
func AndroidFlavors(ctx context.Context, app string) ([]string, error) {
	variants, err := androidVariants(ctx, app, "")
	var flavors []string
	for _, variant := range variants {
		if variant.Flavor != "" && !slices.Contains(flavors, variant.Flavor) {
			flavors = append(flavors, variant.Flavor)
		}
	}
	return flavors, err
}

// ErrUnknownVariant means that the app has no Android variant with these names.
var ErrUnknownVariant = errors.New("this Android variant does not exist")

// FindAndroidVariant asks Gradle for the variant with this flavor and build type. The
// flavor is empty for an app without flavors.
func FindAndroidVariant(ctx context.Context, app, flavor, buildType, envFile string) (AndroidVariant, error) {
	variants, err := androidVariants(ctx, app, envFile)
	if err != nil {
		return AndroidVariant{}, err
	}
	var names []string
	for _, variant := range variants {
		if variant.Flavor == flavor && variant.BuildType == buildType {
			return variant, nil
		}
		names = append(names, strings.TrimSpace(variant.Flavor+" "+variant.BuildType))
	}
	return AndroidVariant{}, fmt.Errorf("%w: %q, the app has %s", ErrUnknownVariant, strings.TrimSpace(flavor+" "+buildType), strings.Join(names, ", "))
}

// ErrNoAPK means that Gradle was fine but built nothing we can use.
var ErrNoAPK = errors.New("gradle built no APK")

type apk struct {
	File    string `json:"file"`
	IsSplit bool   `json:"isSplit"` // it holds only a part, such as one processor type
}

// AndroidApp is what Gradle has built.
type AndroidApp struct {
	// Files are the paths of the APKs. That is one, unless the project splits them and builds
	// none that has everything.
	Files []string
	// JavaScript says how Gradle has made it, or Unknown why that is not known.
	JavaScript android.Build
	Unknown    error
}

// BuildAndroid builds the variant. All that Gradle prints goes to the log.
func BuildAndroid(ctx context.Context, app string, variant AndroidVariant, envFile string, log io.Writer) (built AndroidApp, err error) {
	temp, err := os.MkdirTemp("", "anefo-")
	if err != nil {
		return AndroidApp{}, fmt.Errorf("create temporary folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(temp) }()
	script, answer := filepath.Join(temp, "javascript.init.gradle"), filepath.Join(temp, "javascript.json")
	if err := os.WriteFile(script, android.GradleScript, 0o600); err != nil {
		return AndroidApp{}, fmt.Errorf("write Gradle script: %w", err)
	}
	// Plugins such as react-native-config look at the name of the task to find out what
	// is built. So the usual task has to come first, and ours only looks at the result.
	assemble := variant.Module + ":assemble" + strings.ToUpper(variant.Name[:1]) + variant.Name[1:]
	var apks []apk
	err = runGradle(ctx, gradleRun{
		folder: filepath.Join(app, "android"), script: buildScript, envFile: envFile, output: log,
		// It prints the name of every task it starts, and no single task should take this long.
		mayBeSilent: 30 * time.Minute,
		args: []string{
			"--console=plain", "-Danefo.variant=" + variant.Name,
			"--init-script", script, "-Drebundle.variant=" + variant.Name, "-Drebundle.output=" + answer,
			assemble, variant.Module + ":anefoFindApks", variant.Module + ":rebundleRecord",
		},
	}, &apks)
	if err != nil {
		return AndroidApp{}, err
	}
	built.JavaScript, built.Unknown = android.Read(answer)
	for _, one := range apks {
		if !one.IsSplit {
			built.Files = []string{one.File}
			return built, nil
		}
		built.Files = append(built.Files, one.File)
	}
	if len(built.Files) == 0 {
		return AndroidApp{}, ErrNoAPK
	}
	return built, nil
}

// androidVariants returns the variants of the one app in the project, or nothing when
// it has no android folder.
func androidVariants(ctx context.Context, app, envFile string) ([]AndroidVariant, error) {
	folder, err := filepath.Abs(filepath.Join(app, "android"))
	if err != nil {
		return nil, fmt.Errorf("find android folder: %w", err)
	}
	if found, err := exists(folder); err != nil || !found {
		return nil, err
	}
	variants, err := gradleVariants(ctx, folder, envFile)
	if err != nil {
		return nil, err
	}

	if len(variants) == 0 { // an app without flavors still has one variant
		return nil, ErrNoAndroidApp
	}

	for _, variant := range variants {
		if variant.Module != variants[0].Module {
			return nil, fmt.Errorf("%w: %s and %s", ErrSeveralApps, variants[0].Module, variant.Module)
		}
	}
	return variants, nil
}

func gradleVariants(ctx context.Context, folder, envFile string) ([]AndroidVariant, error) {
	var output bytes.Buffer
	var variants []AndroidVariant
	err := runGradle(ctx, gradleRun{
		folder: folder, script: variantsScript, envFile: envFile, output: &output,
		mayBeSilent: 15 * time.Minute, // it is always silent, and may have to download Gradle first
		args: []string{
			"--quiet",
			"--no-configure-on-demand", // load every module
			"help",                     // the cheapest task, it builds nothing
		},
	}, &variants)
	if err != nil {
		text := strings.TrimSpace(output.String())
		return nil, fmt.Errorf("ask Gradle for the Android variants: %w\n%s", err, strings.TrimSpace(text+"\n"+GradleMemoryAdvice(text)))
	}
	return variants, nil
}

// GradleMemoryAdvice returns what to do when the output of a failed Gradle run shows
// that its memory ran out, or nothing. Often Gradle says only that it lost its
// background process, the daemon, which tells a person nothing.
func GradleMemoryAdvice(output string) string {
	signs := []string{
		"OutOfMemoryError", "Java heap space", "GC overhead limit exceeded", "Metaspace",
		"daemon disappeared", "message from the daemon", "message to the daemon",
	}
	// Java refused to start because of a wrong setting, and repeats the setting.
	if strings.Contains(output, "Could not create the Java Virtual Machine") {
		return ""
	}
	ranOut := false
	for line := range strings.Lines(output) {
		if strings.Contains(line, " -X") {
			continue // Gradle prints its settings, like -XX:MaxMetaspaceSize=512m, for other problems too
		}
		ranOut = ranOut || slices.ContainsFunc(signs, func(sign string) bool { return strings.Contains(line, sign) })
	}
	if !ranOut {
		return ""
	}
	return "Gradle probably ran out of memory. Raise -Xmx and -XX:MaxMetaspaceSize at org.gradle.jvmargs in android/gradle.properties, " +
		"and check that this machine has that much free memory."
}

type gradleRun struct {
	folder  string // the android folder
	script  []byte // our own script, which writes the result
	envFile string // empty when the environment has none
	args    []string
	output  io.Writer
	// mayBeSilent is how long Gradle may print nothing before we stop it.
	mayBeSilent time.Duration
}

// runGradle runs the project's own Gradle with a script that writes its result to a
// file. A file is safer than reading what Gradle prints, because build scripts can
// print anything.
func runGradle(ctx context.Context, run gradleRun, result any) error {
	gradlew := filepath.Join(run.folder, "gradlew")
	if found, err := exists(gradlew); err != nil {
		return err
	} else if !found {
		return ErrNoGradleWrapper
	}
	temp, err := os.MkdirTemp("", "anefo-")
	if err != nil {
		return fmt.Errorf("create temporary folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(temp) }()
	scriptFile, resultFile := filepath.Join(temp, "anefo.init.gradle"), filepath.Join(temp, "result.json")
	if err := os.WriteFile(scriptFile, run.script, 0o600); err != nil {
		return fmt.Errorf("write Gradle script: %w", err)
	}

	args := append([]string{
		"--no-configuration-cache", // a cached run would skip our script
		"--init-script", scriptFile,
		"-Danefo.output=" + resultFile,
	}, run.args...)
	err = process.RunAlone(ctx, process.Command{
		Name: gradlew, Args: args, Dir: run.folder, Env: EnvironmentFor(run.envFile), Output: run.output, MayBeSilent: run.mayBeSilent,
	})
	if errors.Is(err, process.ErrSilent) {
		return fmt.Errorf("run Gradle: %w. It may have too little memory, see org.gradle.jvmargs in android/gradle.properties, or the network may not answer", err)
	}
	if err != nil {
		return fmt.Errorf("run Gradle: %w", err)
	}

	data, err := os.ReadFile(resultFile) //nolint:gosec // our own temporary file
	if err != nil {
		return fmt.Errorf("read Gradle result: %w", err)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("read Gradle result: %w", err)
	}
	return nil
}

// EnvironmentFor is what the build tools get. It tells react-native-config which env file to use. A value that is set
// on this machine for something else must not end up in the app.
func EnvironmentFor(envFile string) []string {
	environment := slices.DeleteFunc(withoutBundler(os.Environ()), func(variable string) bool { return strings.HasPrefix(variable, "ENVFILE=") })
	if envFile != "" {
		environment = append(environment, "ENVFILE="+envFile)
	}
	return environment
}

// withoutBundler undoes what "bundle exec" did to the environment, when someone starts
// runner with it, for example from fastlane. Every Ruby that we start, also the scripts
// of Xcode, would otherwise load the gems of that other program. Without "bundle exec" it
// changes nothing, because then a person set the variables.
func withoutBundler(environment []string) []string {
	const (
		original = "BUNDLER_ORIG_" // Bundler keeps the old values under these names
		wasUnset = "BUNDLER_ENVIRONMENT_PRESERVER_INTENTIONALLY_NIL"
	)
	before := map[string]string{}
	for _, variable := range environment {
		if name, value, _ := strings.Cut(variable, "="); strings.HasPrefix(name, original) {
			before[strings.TrimPrefix(name, original)] = value
		}
	}
	if len(before) == 0 {
		return environment
	}
	result := slices.DeleteFunc(slices.Clone(environment), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		_, isChanged := before[name]
		return isChanged || strings.HasPrefix(name, "BUNDLER_") || name == "BUNDLE_GEMFILE" || name == "BUNDLE_LOCKFILE" || name == "BUNDLE_BIN_PATH"
	})
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if before[name] != wasUnset && !strings.HasPrefix(name, "BUNDLER_") {
			result = append(result, name+"="+before[name])
		}
	}
	return result
}
