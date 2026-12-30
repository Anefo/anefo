// Package plan decides what a build request will do, and finds the problems that can
// be seen before anything starts.
package plan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anefo/runner/internal/config"
	"github.com/anefo/runner/internal/project"
	"github.com/anefo/runner/internal/request"
)

// ErrRejected means that the build cannot work, so nothing was started.
var ErrRejected = errors.New("the build cannot start")

const mac = "darwin" // what Go calls macOS

// Plan is a request that passed all checks.
type Plan struct {
	App         string // full path of the app folder
	Install     project.Install
	Environment config.Environment
	Platforms   []string
}

// New checks the request against the app. System is the machine we run on, as in
// runtime.GOOS. The error lists every problem, so a person can fix them in one go.
func New(build request.Build, system string) (Plan, error) {
	app, err := filepath.Abs(build.Project)
	if err != nil {
		return Plan{}, rejected(fmt.Errorf("find the app folder: %w", err))
	}
	info, err := os.Stat(app)
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && !info.IsDir():
		return Plan{}, rejected(fmt.Errorf("there is no folder %s", app))
	case err != nil:
		return Plan{}, rejected(fmt.Errorf("open the app folder: %w", err))
	}
	settings, err := config.Read(app)
	if err != nil {
		return Plan{}, rejected(err)
	}
	environment, found := settings.Environments.Find(build.Environment)
	if !found {
		var names []string
		for _, one := range settings.Environments {
			names = append(names, one.Name)
		}
		return Plan{}, rejected(fmt.Errorf("%s has no environment %q, it has %s", config.FileName, build.Environment, strings.Join(names, ", ")))
	}

	install, err := findInstall(app, settings.PackageManager)
	problems := []error{err, checkEnvFile(app, environment.EnvFile)}
	if slices.Contains(build.Platforms, request.Android) {
		problems = append(problems, checkAndroid(app, environment, system))
	}
	if slices.Contains(build.Platforms, request.IOS) {
		problems = append(problems, checkIOS(app, environment, system))
	}
	if err := rejected(problems...); err != nil {
		return Plan{}, err
	}
	return Plan{App: app, Install: install, Environment: environment, Platforms: build.Platforms}, nil
}

// rejected puts the problems in one error, or returns nil when there are none.
func rejected(problems ...error) error {
	var list strings.Builder
	for _, problem := range problems {
		if problem != nil {
			list.WriteString("\n- " + problem.Error())
		}
	}
	if list.Len() == 0 {
		return nil
	}
	return fmt.Errorf("%w:%s", ErrRejected, list.String())
}

func findInstall(app, manager string) (project.Install, error) {
	install, err := project.FindInstall(app)
	if err != nil {
		return project.Install{}, fmt.Errorf("find the lockfile: %w", err)
	}
	if install.Manager != manager {
		return project.Install{}, fmt.Errorf("%s says %s, but the lockfile is from %s", config.FileName, manager, install.Manager)
	}
	return install, nil
}

func checkEnvFile(app, name string) error {
	if name == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(app, name))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the env file %s is missing", name)
	}
	if err != nil {
		return fmt.Errorf("check the env file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("the env file %s is not a file", name)
	}
	return nil
}

// FindVariant is the last check: only Gradle knows the Android variants, and it can
// run only after the packages are installed.
func (p Plan) FindVariant(ctx context.Context) (project.AndroidVariant, error) {
	android := p.Environment.Android
	variant, err := project.FindAndroidVariant(ctx, p.App, android.Flavor, android.BuildType, p.Environment.EnvFile)
	if errors.Is(err, project.ErrUnknownVariant) {
		return project.AndroidVariant{}, rejected(err)
	}
	if err != nil {
		return project.AndroidVariant{}, fmt.Errorf("check the Android variant: %w", err)
	}
	return variant, nil
}

// checkAndroid does not check the variant, FindVariant does.
func checkAndroid(app string, environment config.Environment, system string) error {
	if err := CheckPlatform(environment, request.Android, system); err != nil {
		return err
	}
	info, err := os.Stat(filepath.Join(app, "android", "gradlew"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return project.ErrNoGradleWrapper
	case err != nil:
		return fmt.Errorf("check android/gradlew: %w", err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		return errors.New("android/gradlew is not a program, run 'chmod +x android/gradlew' and commit it")
	}
	return nil
}

// CheckConfiguration asks Xcode, because only Xcode knows all configurations.
func (p Plan) CheckConfiguration(ctx context.Context) error {
	err := project.CheckIOSConfiguration(ctx, p.App, p.Environment.IOS.Configuration)
	if errors.Is(err, project.ErrUnknownConfiguration) {
		return rejected(err)
	}
	if err != nil {
		return fmt.Errorf("check the iOS configuration: %w", err)
	}
	return nil
}

// checkIOS does not check the configuration, CheckConfiguration does.
func checkIOS(app string, environment config.Environment, system string) error {
	if err := CheckPlatform(environment, request.IOS, system); err != nil {
		return err
	}
	if _, err := project.IOSScheme(app, environment.IOS.Scheme); err != nil {
		return fmt.Errorf("check the iOS scheme: %w", err)
	}
	return nil
}

// CheckPlatform says why this environment cannot be built for the platform here, or
// returns nil when it can. System is the machine we run on, as in New.
func CheckPlatform(environment config.Environment, platform, system string) error {
	switch {
	case platform == request.Android && environment.Android == nil:
		return fmt.Errorf("%s has no Android build in %s", environment.Name, config.FileName)
	case platform == request.IOS && environment.IOS == nil:
		return fmt.Errorf("%s has no iOS build in %s", environment.Name, config.FileName)
	case platform == request.IOS && system != mac:
		return errors.New("iOS apps can be built only on a Mac")
	}
	return nil
}
