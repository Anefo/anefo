package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/anefo/rebundle/android"
	"github.com/anefo/rebundle/inputs"
	"github.com/anefo/rebundle/ios"
	"github.com/anefo/rebundle/reads"
	"github.com/anefo/runner/internal/fast"
	"github.com/anefo/runner/internal/process"
	"github.com/anefo/runner/internal/project"
	"github.com/anefo/runner/internal/request"
)

// base is what we know before a platform is built.
type base struct {
	memory  fast.Memory
	isKnown bool            // there is a memory
	now     inputs.Snapshot // empty when there is a problem
	changes []inputs.Change
	problem string // why it needs a full build, although there is a memory
}

// isFast reports whether new JavaScript is probably all that the app needs.
func (b base) isFast() bool {
	return b.isKnown && b.problem == "" && !fast.IsNative(b.changes)
}

// prepare installs the packages and compares the project with the last app of each platform.
// When only JavaScript of the project has changed, the packages are the right ones already.
func (j job) prepare(ctx context.Context) (map[string]base, error) {
	bases := map[string]base{}
	isAnyKnown := false
	for _, platform := range j.plan.Platforms {
		var one base
		if !j.isFull {
			var err error
			if one.memory, one.isKnown, err = fast.Load(j.plan.App, j.plan.Environment.Name, platform); err != nil {
				one.isKnown, one.problem = true, firstLine(err)
			}
		}
		bases[platform] = one
		isAnyKnown = isAnyKnown || one.isKnown
	}
	if isAnyKnown {
		if err := j.report.Begin(Work{Part: Packages, Message: "Looking for changes since the last build"}); err != nil {
			return nil, err
		}
		if err := j.compare(ctx, bases); err != nil {
			return nil, err
		}
		areAllFast := true
		for _, one := range bases {
			areAllFast = areAllFast && one.isFast()
		}
		if areAllFast {
			err := j.report.End(Packages, true)
			j.clock.forget(Packages) // it says nothing about the next install
			return bases, err
		}
	}
	if err := j.install(ctx); err != nil {
		return nil, err
	}
	// Building the pods changes a few packages, and the install has undone that.
	if err := j.compare(ctx, bases); err != nil {
		return nil, err
	}
	return bases, j.report.End(Packages, true)
}

func (j job) project() fast.Project {
	project := fast.Project{Root: j.plan.Install.Folder}
	if name := j.plan.Environment.EnvFile; name != "" {
		project.EnvFile = filepath.Join(j.plan.App, name)
	}
	return project
}

// compare reads the project. A problem there only means a full build.
func (j job) compare(ctx context.Context, bases map[string]base) error {
	var files map[string]string
	for platform, one := range bases {
		now, err := fast.Take(ctx, j.project(), platform, files)
		if ctx.Err() != nil {
			return process.ErrStopped
		}
		if err != nil {
			one.now, one.changes, one.problem = inputs.Snapshot{}, nil, firstLine(err)
			bases[platform] = one
			continue
		}
		files, one.now = now.Files, now
		if one.isKnown && one.memory.Version > 0 {
			one.changes, one.problem = one.memory.Changes(now), ""
			if platform == request.IOS {
				if pods, err := fast.Pods(j.plan.App); err != nil {
					one.problem = firstLine(err)
				} else if pods != one.memory.IOS.Pods {
					one.problem = "other pods are installed now"
				}
			}
		}
		bases[platform] = one
	}
	return nil
}

var platformNames = map[string]string{request.Android: "Android", request.IOS: "iOS"}

// explain says why a platform gets a full build. The first one needs no reason.
func (j job) explain(platform, reason string) error {
	if reason == "" {
		return nil
	}
	return j.report.Note(platformNames[platform] + " needs a full build: " + reason)
}

func (b base) reason() string {
	if !b.isKnown || b.problem != "" {
		return b.problem
	}
	return fast.Describe(slices.DeleteFunc(slices.Clone(b.changes), func(change inputs.Change) bool { return change.IsScript }))
}

// These errors are in the JavaScript of the project, so a full build would only find the same
// ones much later.
var (
	javaScriptError = regexp.MustCompile(`\b(SyntaxError|TransformError)\b`)
	missingModule   = regexp.MustCompile(`\bUnableToResolveError\b|Unable to resolve module`)
)

// isMistake looks in the log for an error in the JavaScript. A file that is gone is unclear,
// because a full build can make it.
func isMistake(log string, changes []inputs.Change) bool {
	lines := readEnd(log, wholeLog)
	if slices.ContainsFunc(lines, missingModule.MatchString) {
		return !slices.ContainsFunc(changes, func(change inputs.Change) bool { return change.Kind == inputs.Removed })
	}
	return slices.ContainsFunc(lines, javaScriptError.MatchString)
}

// swap puts new JavaScript into the last app. It returns false when the app needs a full
// build after all, and has said why.
func (j job) swap(ctx context.Context, platform string, from base) (build Build, isDone bool, err error) {
	begin := time.Now()
	build = Build{Platform: platform, Status: Failed, Log: filepath.Join(j.folder, platform+"-javascript.log")}
	if err := j.report.Begin(Work{Part: platform, Message: "Putting new JavaScript into the last " + platformNames[platform] + " app", Log: build.Log}); err != nil {
		return build, true, err
	}
	listener, err := reads.Listen()
	if err != nil {
		return build, false, j.explain(platform, firstLine(err))
	}
	defer func() { err = errors.Join(err, listener.Close()) }()

	app := filepath.Join(j.folder, filepath.Base(from.memory.App))
	memory := from.memory
	memory.App, memory.Snapshot = app, from.now
	err = j.withLog(build.Log, inPackages, func(log io.Writer) error {
		if platform == request.Android {
			return j.android(ctx, *memory.Android, listener).Swap(ctx, from.memory.App, app, log)
		}
		return j.swapIOS(ctx, from.memory, listener, app, log)
	})
	var native []inputs.Change
	if err == nil {
		if memory.Bundled, err = listener.App(j.plan.Install.Folder); err == nil {
			native, err = reads.Native(j.plan.Install.Folder, from.now, from.changes, from.memory.Bundled, memory.Bundled)
		}
	}
	build.Seconds = int(time.Since(begin).Seconds())
	switch {
	case ctx.Err() != nil, errors.Is(err, process.ErrStopped):
		return build, true, errors.Join(process.ErrStopped, os.RemoveAll(app))
	case err != nil && isMistake(build.Log, from.changes):
		return build, true, errors.Join(fmt.Errorf("%w: make the JavaScript\n%s", ErrFailed, xcodeReason(build.Log)), os.RemoveAll(app))
	case err != nil:
		return build, false, errors.Join(os.RemoveAll(app), j.explain(platform, firstLine(err)))
	case len(native) > 0:
		return build, false, errors.Join(os.RemoveAll(app), j.explain(platform, fast.Describe(native)))
	}
	// The app is ready. Without the memory, only the next build is slower.
	if err := memory.Save(j.plan.App, j.plan.Environment.Name, platform); err != nil {
		if err := j.report.Note("Warning: " + firstLine(err)); err != nil {
			return build, true, err
		}
	}
	build.App, build.Status = app, Success
	return build, true, nil
}

// prover makes the JavaScript of a finished app again and compares the result. It returns
// what we have to know for the next time.
type prover func(ctx context.Context, listener reads.Listener, log io.Writer) (fast.Memory, error)

// remember finds out whether new JavaScript can go into this app the next time. The app is
// ready, so a problem here is only worth a message.
func (j job) remember(ctx context.Context, platform string, built Build, now inputs.Snapshot, prove prover) error {
	// It names no log, because the one of the build is what a person wants to read.
	if err := j.report.Begin(Work{Part: platform, Message: "Checking that new JavaScript can go into this app the next time"}); err != nil {
		return err
	}
	err := j.proveAndSave(ctx, platform, built, now, prove)
	if err == nil {
		return nil
	}
	err = errors.Join(err, fast.Forget(j.plan.App, j.plan.Environment.Name, platform))
	switch {
	case ctx.Err() != nil, errors.Is(err, process.ErrStopped):
		return errors.Join(process.ErrStopped, err)
	case errors.Is(err, android.ErrNoJavaScript), errors.Is(err, ios.ErrNoJavaScript), errors.Is(err, errNotRead):
		return nil // a debug build gets it from Metro while it runs
	}
	return j.report.Note("The next " + platformNames[platform] + " build is a full one too: " + firstLine(err))
}

// errNotRead means that we could not read the project, and have said so already.
var errNotRead = errors.New("the project was not read")

func (j job) proveAndSave(ctx context.Context, platform string, built Build, now inputs.Snapshot, prove prover) (err error) {
	if now.Files == nil {
		return errNotRead
	}
	listener, err := reads.Listen()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, listener.Close()) }()
	var memory fast.Memory
	err = j.withLog(filepath.Join(j.folder, platform+"-proof.log"), inPackages, func(log io.Writer) (err error) {
		memory, err = prove(ctx, listener, log)
		return err
	})
	if err != nil {
		return err
	}
	if memory.Bundled, err = listener.App(j.plan.Install.Folder); err != nil {
		return err
	}
	// The build has read the files minutes after us. When someone has changed one meanwhile,
	// the app can have either version of it.
	after, err := fast.Take(ctx, j.project(), platform, nil)
	if err != nil {
		return err
	}
	meanwhile := slices.DeleteFunc(fast.Memory{Snapshot: now}.Changes(after), func(change inputs.Change) bool {
		// The pods change a few packages themselves, and the next install undoes that.
		return strings.Contains(change.Name, "node_modules/")
	})
	if meanwhile, err = reads.Native(j.plan.Install.Folder, after, meanwhile, memory.Bundled, memory.Bundled); err != nil {
		return err
	}
	if len(meanwhile) > 0 {
		return fmt.Errorf("during the build, %s", fast.Describe(meanwhile)) //nolint:err113 // only for a person
	}
	memory.App, memory.Snapshot = built.App, now
	return memory.Save(j.plan.App, j.plan.Environment.Name, platform)
}

func (j job) android(ctx context.Context, build android.Build, listener reads.Listener) android.Build {
	build.Env = listener.Env(project.EnvironmentFor(j.plan.Environment.EnvFile))
	build.Run = runWith(ctx)
	return build
}

func (j job) proveAndroid(made project.AndroidApp, app string) prover {
	return func(ctx context.Context, listener reads.Listener, log io.Writer) (fast.Memory, error) {
		if made.Unknown != nil {
			return fast.Memory{}, made.Unknown
		}
		if len(made.Files) > 1 {
			return fast.Memory{}, errors.New("the project splits its APK")
		}
		again := filepath.Join(j.folder, "proof", filepath.Base(app))
		err := j.android(ctx, made.JavaScript, listener).Prove(ctx, app, again, log)
		return fast.Memory{Android: &made.JavaScript}, errors.Join(err, os.RemoveAll(filepath.Dir(again)))
	}
}

func (j job) iosBuild() project.IOSBuild {
	wanted := j.plan.Environment.IOS
	return project.IOSBuild{
		Scheme: wanted.Scheme, Configuration: wanted.Configuration, EnvFile: j.plan.Environment.EnvFile,
		WorkFolder: filepath.Join(j.plan.App, ".anefo", "xcode"),
	}
}

func iosWith(ctx context.Context, app project.IOSApp, listener reads.Listener) ios.Build {
	return ios.Build{Settings: app.Settings, Env: listener.Env(app.Env), Run: runWith(ctx)}
}

// swapIOS asks Xcode for its settings again and does not remember them, because they can
// have values of the env file.
func (j job) swapIOS(ctx context.Context, from fast.Memory, listener reads.Listener, app string, log io.Writer) (err error) {
	wanted := j.iosBuild()
	known, err := project.AskIOSApp(ctx, j.plan.App, wanted, from.IOS.Target, from.IOS.Processor)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(wanted.WorkFolder)) }()
	build := iosWith(ctx, known, listener)
	if err := build.Swap(ctx, from.App, log); err != nil {
		return err
	}
	if err := os.CopyFS(app, os.DirFS(build.App())); err != nil {
		return fmt.Errorf("keep the app: %w", err)
	}
	return nil
}

func (j job) proveIOS(made project.IOSApp, app string) prover {
	return func(ctx context.Context, listener reads.Listener, log io.Writer) (fast.Memory, error) {
		pods, err := fast.Pods(j.plan.App)
		if err != nil {
			return fast.Memory{}, err
		}
		err = iosWith(ctx, made, listener).Prove(ctx, app, log)
		memory := fast.Memory{IOS: &fast.IOS{Target: made.Settings["TARGET_NAME"], Processor: made.Processor, Pods: pods}}
		return memory, errors.Join(err, os.RemoveAll(j.iosBuild().WorkFolder))
	}
}

// runWith starts the programs like our other build tools, so nothing hangs and nothing
// stays behind.
func runWith(ctx context.Context) func(*exec.Cmd) error {
	return func(cmd *exec.Cmd) error {
		return process.RunAlone(ctx, process.Command{
			Name: cmd.Path, Args: cmd.Args[1:], Dir: cmd.Dir, Env: cmd.Env, Output: cmd.Stdout, MayBeSilent: 10 * time.Minute,
		})
	}
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}
