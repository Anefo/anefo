package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"

	"github.com/anefo/runner/internal/build"
	"github.com/anefo/runner/internal/config"
	"github.com/anefo/runner/internal/live"
	"github.com/anefo/runner/internal/menu"
	"github.com/anefo/runner/internal/plan"
	"github.com/anefo/runner/internal/request"
	"github.com/anefo/runner/internal/style"
)

// errNoRequest is for a terminal where we cannot ask, like in some CI systems.
var errNoRequest = errors.New("nothing to build, use --project, --environment and --platforms")

// chooseInTableFunc asks the person to pick a row and its columns.
type chooseInTableFunc func(menu.Table) (menu.Picked, error)

// askBuild asks what to build of the app in this folder. The logo stays above the cursor,
// and logoRows says how many lines it has.
func askBuild(stdin io.Reader, stderr io.Writer) (wanted request.Build, logoRows int, err error) {
	settings, err := config.Read(".")
	if err != nil {
		return request.Build{}, 0, fmt.Errorf("%w: %w", plan.ErrRejected, err)
	}
	logoRows, err = menu.PrintLogo(stdin, stderr)
	if err != nil {
		return request.Build{}, 0, err
	}
	choose := func(table menu.Table) (menu.Picked, error) { return menu.ChooseInTable(stdin, stderr, table) }
	check := func(wanted request.Build) error {
		_, err := plan.New(wanted, runtime.GOOS)
		return err
	}
	wanted, err = chooseBuild(choose, check, settings.Environments, build.ReadHistory("."), runtime.GOOS)
	return wanted, logoRows, err
}

var platformNames = map[string]string{request.Android: "Android", request.IOS: "iOS"}

// chooseBuild shows a row for each environment and a column for each platform. The
// check runs while the person chooses, so they see a problem before the build starts. The
// last build is chosen already, because most people build the same thing again.
func chooseBuild(choose chooseInTableFunc, check func(request.Build) error, environments config.Environments, history build.History, system string) (request.Build, error) {
	platforms := []string{request.Android, request.IOS}
	table := menu.Table{}
	lastEnvironment, lastPlatforms := history.Last()
	for _, platform := range platforms {
		table.Columns = append(table.Columns, platformNames[platform])
	}
	for _, environment := range environments {
		row := menu.Row{Name: environment.Name, Blocked: map[int]string{}}
		for i, platform := range platforms {
			if err := plan.CheckPlatform(environment, platform, system); err != nil {
				row.Blocked[i] = err.Error()
			}
		}
		if environment.Name == lastEnvironment {
			table.Start.Row = len(table.Rows)
			for i, platform := range platforms {
				if slices.Contains(lastPlatforms, platform) {
					table.Start.Columns = append(table.Start.Columns, i)
				}
			}
		}
		table.Rows = append(table.Rows, row)
	}
	build := func(row int, columns []int) request.Build {
		wanted := request.Build{Project: ".", Environment: environments[row].Name}
		for _, i := range columns {
			wanted.Platforms = append(wanted.Platforms, platforms[i])
		}
		return wanted
	}
	table.Problem = func(row int, columns []int) string {
		if len(columns) == 0 {
			return "" // the row says why
		}
		if err := check(build(row, columns)); err != nil {
			return strings.TrimPrefix(err.Error(), plan.ErrRejected.Error()+":\n")
		}
		return ""
	}
	picked, err := choose(table)
	if err != nil {
		return request.Build{}, err
	}
	return build(picked.Row, picked.Columns), nil
}

// buildForPerson shows the build while it runs, and then where the apps are. When it
// stays, the person can look around after the build too. The clouds may cover the logo,
// which has logoRows lines above the cursor.
func buildForPerson(ctx context.Context, wanted request.Build, logoRows int, stays bool, stdin io.Reader, stderr io.Writer, run func(build.Reporter) (build.Result, error)) (build.Result, error) {
	screen := live.Screen{
		Above: logoRows,
		Ready: wanted.Environment + " is ready",
		Size:  func() (rows, columns int, err error) { return menu.Size(stderr) },
	}
	history := build.ReadHistory(wanted.Project)
	screen.Parts = []live.Part{{ID: build.Packages, Name: "Packages", LastTime: history.Took(wanted.Environment, build.Packages)}}
	var names []string
	for _, platform := range wanted.Platforms {
		names = append(names, platformNames[platform])
		screen.Parts = append(screen.Parts, live.Part{ID: platform, Name: platformNames[platform], LastTime: history.Took(wanted.Environment, platform)})
	}
	screen.Title = fmt.Sprintf("Building %s for %s", wanted.Environment, strings.Join(names, " and "))

	view := live.Start(stderr, screen)
	stopListening, err := menu.Listen(stdin, func(press menu.Press) {
		// The view remembers an error, and the build or Close returns it.
		switch press.Key {
		case menu.KeyUp:
			_ = view.Look(-1)
		case menu.KeyDown:
			_ = view.Look(1)
		case menu.KeyEnter, menu.KeySpace:
			_ = view.Choose()
		case menu.KeyPageUp:
			_ = view.Page(-1)
		case menu.KeyPageDown:
			_ = view.Page(1)
		case menu.KeyL:
			_ = view.Log()
		case menu.KeyEscape:
			_ = view.Back()
		case menu.KeyClick:
			_ = view.Click(press.Row, press.Column)
		case menu.KeyPlace:
			_ = view.Place(press.Row)
		}
	})
	if err != nil {
		return build.Result{}, errors.Join(err, view.Close(err))
	}
	if menu.IsTerminal(stdin) {
		_ = view.UseMouse(true)
	}
	result, err := run(view)
	var viewErr error
	if stays {
		viewErr = view.Stay(ctx, err)
	}
	return result, errors.Join(err, viewErr, view.UseMouse(false), stopListening(), view.Close(err), printApps(stderr, result))
}

// printApps is for people. Programs read the JSON.
func printApps(w io.Writer, result build.Result) error {
	text := ""
	for _, one := range result.Builds {
		if one.App != "" {
			text += fmt.Sprintf("%s: %s\n", platformNames[one.Platform], style.Blue.Paint(one.App))
		}
	}
	if text == "" {
		return nil
	}
	return printf(w, "%s\n", text)
}
