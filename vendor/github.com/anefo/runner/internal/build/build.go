// Package build carries out a plan and keeps the logs of what it ran.
package build

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/anefo/runner/internal/plan"
	"github.com/anefo/runner/internal/process"
	"github.com/anefo/runner/internal/project"
	"github.com/anefo/runner/internal/redact"
	"github.com/anefo/runner/internal/request"
)

// The results that a build can have.
const (
	Success = "success"
	Failed  = "failed"
)

// Result is what runner reports. Its format is build-result.schema.json in Anefo/spec.
type Result struct {
	Builds []Build `json:"builds"`
}

// Build is the result for one platform.
type Build struct {
	Platform string `json:"platform"`
	Status   string `json:"status"`
	Seconds  int    `json:"seconds"`
	Log      string `json:"log"`
	App      string `json:"app,omitempty"` // only when the build worked
}

// ErrFailed is returned by Run when at least one app could not be built.
var ErrFailed = errors.New("the build failed")

// job is one run of runner.
type job struct {
	plan    plan.Plan
	folder  string   // for the logs and the apps
	secrets []string // the values of the env file, which must not be in a log
	report  Reporter
	clock   *timed // the same as report
	isFull  bool
}

// Options are for the machine and the moment, not for the project.
type Options struct {
	KeepApps int  // how many apps stay of each environment and platform
	Full     bool // never only put new JavaScript into the last app
}

// Run builds the app, for one platform after the other. When only its JavaScript has changed
// since the last time, that goes into the last app. Otherwise Run installs the packages and
// starts Gradle and Xcode. When a build fails, it returns both the result and ErrFailed.
func Run(ctx context.Context, ready plan.Plan, options Options, report Reporter) (Result, error) {
	// In a monorepo all apps share one install, so they share the lock too.
	unlock, err := lock(ready.Install.Folder)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	secrets, err := findSecrets(ready)
	if err != nil {
		return Result{}, err
	}
	started := time.Now()
	folder, err := newFolder(ready.App, started)
	if err != nil {
		return Result{}, err
	}
	// Whatever happens to this build, the menu can offer it again.
	about := record{Environment: ready.Environment.Name, Platforms: ready.Platforms, Started: started}
	if err := saveRecord(folder, about); err != nil {
		if err := report.Note("Warning: " + err.Error()); err != nil {
			return Result{}, err
		}
	}
	clock := newTimed(report, time.Now)
	j := job{plan: ready, folder: folder, secrets: secrets, report: clock, clock: clock, isFull: options.Full}
	result, err := j.run(ctx)
	about.Builds, about.Seconds = result.Builds, clock.seconds
	err = errors.Join(err, tidy(folder, about, options.KeepApps, report.Note))
	return result, redact.Error(err, secrets)
}

func (j job) run(ctx context.Context) (Result, error) {
	bases, err := j.prepare(ctx)
	if err != nil {
		return Result{}, err
	}
	isFull := func(platform string) bool {
		return slices.Contains(j.plan.Platforms, platform) && !bases[platform].isFast()
	}
	// Both checks come before the first build, which takes long.
	var variant project.AndroidVariant
	if isFull(request.Android) {
		if err := j.report.Begin(Work{Part: request.Android, Message: "Checking the Android variant. Gradle can take a few minutes the first time"}); err != nil {
			return Result{}, err
		}
		if variant, err = j.plan.FindVariant(ctx); err != nil {
			return Result{}, err
		}
	}
	if isFull(request.IOS) {
		if err := j.report.Begin(Work{Part: request.IOS, Message: "Checking the iOS configuration"}); err != nil {
			return Result{}, err
		}
		if err := j.plan.CheckConfiguration(ctx); err != nil {
			return Result{}, err
		}
	}

	var result Result
	var failures []error
	for _, platform := range j.plan.Platforms {
		build, isFast, err := j.build(ctx, platform, bases[platform], variant)
		if err != nil && !errors.Is(err, ErrFailed) {
			if build.Status == Success { // it was stopped after that
				result.Builds = append(result.Builds, build)
			}
			return result, errors.Join(append(failures, err)...)
		}
		result.Builds = append(result.Builds, build)
		if err := j.report.End(platform, err == nil); err != nil {
			return result, errors.Join(append(failures, err)...)
		}
		if isFast {
			j.clock.forget(platform) // the next one can be a full one again
		}
		failures = append(failures, err) // one platform can fail and the other work
	}
	return result, errors.Join(failures...)
}

// build makes one app, the fast way when that is possible.
func (j job) build(ctx context.Context, platform string, from base, variant project.AndroidVariant) (build Build, isFast bool, err error) {
	if from.isFast() {
		build, isDone, err := j.swap(ctx, platform, from)
		if isDone || err != nil {
			return build, true, err
		}
		if platform == request.Android { // we have not asked yet
			if variant, err = j.plan.FindVariant(ctx); err != nil {
				return build, false, err
			}
		}
	} else if err := j.explain(platform, from.reason()); err != nil {
		return Build{}, false, err
	}
	var prove prover
	if platform == request.Android {
		build, prove, err = j.buildAndroid(ctx, variant)
	} else {
		build, prove, err = j.buildIOS(ctx)
	}
	if err != nil {
		return build, false, err
	}
	return build, false, j.remember(ctx, platform, build, from.now, prove)
}

// findSecrets reads the env file, only to hide its values.
func findSecrets(ready plan.Plan) ([]string, error) {
	environment := ready.Environment
	known := []string{environment.Name, environment.EnvFile, ready.App}
	if environment.Android != nil {
		known = append(known, environment.Android.Flavor, environment.Android.BuildType)
	}
	if environment.IOS != nil {
		known = append(known, environment.IOS.Scheme, environment.IOS.Configuration)
	}
	// Without a name, react-native-config takes .env.
	return redact.Values(filepath.Join(ready.App, cmp.Or(environment.EnvFile, ".env")), known...)
}

// tidy writes down the build and makes room for the next ones. The app is ready, so a
// problem here is only worth a message.
func tidy(folder string, about record, keepApps int, say func(string) error) error {
	if err := saveRecord(folder, about); err != nil {
		return say("Warning: " + err.Error())
	}
	for _, build := range about.Builds {
		if build.Status != Success {
			continue // the older apps may be the last ones that work
		}
		deleted, err := deleteOldApps(folder, about.Environment, build.Platform, keepApps)
		if err != nil {
			if err := say("Warning: " + err.Error()); err != nil {
				return err
			}
		}
		if deleted > 0 {
			if err := say(fmt.Sprintf("Deleted %d old %s app(s) of %s, kept the newest %d", deleted, build.Platform, about.Environment, keepApps)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (j job) install(ctx context.Context) error {
	path := filepath.Join(j.folder, "install.log")
	if err := j.report.Begin(Work{Part: Packages, Message: "Installing the packages with " + j.plan.Install.Manager, Log: path}); err != nil {
		return err
	}
	err := j.withLog(path, inPackages, func(log io.Writer) error { return project.InstallLocked(ctx, j.plan.Install, log) })
	switch {
	case err == nil:
		return nil
	case errors.Is(err, process.ErrStopped):
		return err
	case errors.Is(err, project.ErrOutdatedLockfile): // this says it all
		return fmt.Errorf("install the packages: %w", err)
	}
	return fmt.Errorf("install the packages: %w\n%s", err, lastLines(path))
}

func (j job) buildAndroid(ctx context.Context, variant project.AndroidVariant) (Build, prover, error) {
	build := Build{Platform: request.Android, Status: Failed, Log: filepath.Join(j.folder, "android.log")}
	if err := j.report.Begin(Work{Part: request.Android, Message: "Building Android " + variant.Name, Log: build.Log}); err != nil {
		return build, nil, err
	}
	begin := time.Now()
	var made project.AndroidApp
	err := j.withLog(build.Log, inGradle, func(log io.Writer) (err error) {
		made, err = project.BuildAndroid(ctx, j.plan.App, variant, j.plan.Environment.EnvFile, log)
		return err
	})
	build.Seconds = int(time.Since(begin).Seconds())
	if errors.Is(err, process.ErrStopped) {
		return build, nil, err
	}
	if err != nil {
		return build, nil, fmt.Errorf("%w: %w\n%s", ErrFailed, err, gradleReason(build.Log))
	}
	if build.App, err = keep(made.Files, j.folder); err != nil {
		return build, nil, fmt.Errorf("%w: %w", ErrFailed, err)
	}
	build.Status = Success
	return build, j.proveAndroid(made, build.App), nil
}

func (j job) buildIOS(ctx context.Context) (build Build, prove prover, err error) {
	begin := time.Now()
	build = Build{Platform: request.IOS, Status: Failed, Log: filepath.Join(j.folder, "pods.log")}
	defer func() { build.Seconds = int(time.Since(begin).Seconds()) }()

	envFile, wanted := j.plan.Environment.EnvFile, j.plan.Environment.IOS
	pods := project.Pods{App: j.plan.App, EnvFile: envFile, GemFolder: filepath.Join(j.plan.App, ".anefo", "gems")}
	if err := j.report.Begin(Work{Part: request.IOS, Message: "Installing the pods", Log: build.Log}); err != nil {
		return build, nil, err
	}
	err = j.withLog(build.Log, inPods, func(log io.Writer) error { return project.InstallPods(ctx, pods, log) })
	if errors.Is(err, process.ErrStopped) {
		return build, nil, err
	}
	if err != nil {
		return build, nil, fmt.Errorf("%w: %w\n%s", ErrFailed, err, podsReason(build.Log))
	}

	// Xcode's files take several GB, so they go away in the end. Every build starts
	// without old files, also when the last one was stopped halfway.
	work := j.iosBuild().WorkFolder
	if err := os.RemoveAll(work); err != nil {
		return build, nil, fmt.Errorf("%w: delete old Xcode files: %w", ErrFailed, err)
	}
	defer func() {
		// The build is what it is, whether this works or not.
		if cleanupErr := os.RemoveAll(work); cleanupErr != nil {
			err = errors.Join(err, j.report.Note(fmt.Sprintf("Warning: delete Xcode's files: %v", cleanupErr)))
		}
	}()

	build.Log = filepath.Join(j.folder, "ios.log")
	if err := j.report.Begin(Work{Part: request.IOS, Message: "Building iOS " + wanted.Scheme + " for the simulator", Log: build.Log}); err != nil {
		return build, nil, err
	}
	var made project.IOSApp
	err = j.withLog(build.Log, inXcode, func(log io.Writer) (err error) {
		made, err = project.BuildIOS(ctx, j.plan.App, j.iosBuild(), log)
		return err
	})
	if errors.Is(err, process.ErrStopped) {
		return build, nil, err
	}
	if err != nil {
		return build, nil, fmt.Errorf("%w: %w\n%s", ErrFailed, err, xcodeReason(build.Log))
	}
	kept := filepath.Join(j.folder, filepath.Base(made.Path))
	if err := os.CopyFS(kept, os.DirFS(made.Path)); err != nil {
		return build, nil, fmt.Errorf("%w: keep the app: %w", ErrFailed, errors.Join(err, os.RemoveAll(kept)))
	}
	build.App, build.Status = kept, Success
	return build, j.proveIOS(made, kept), nil
}

// withLog runs something that writes to a new log file. The log does not get the values
// of the env file, and neither does the reporter, which hears what find sees in it.
func (j job) withLog(path string, find finder, run func(log io.Writer) error) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // in the folder we made
	if err != nil {
		return fmt.Errorf("create log: %w", err)
	}
	log := redact.NewWriter(io.MultiWriter(file, watch{find: find, report: j.report}), j.secrets)
	return errors.Join(run(log), log.Close(), file.Close())
}
