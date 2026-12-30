package build

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type oldApp struct {
	path    string
	started time.Time
}

// deleteOldApps keeps the newest apps of this environment and platform, and deletes the
// others. The logs stay, because they are small and say what went wrong back then. It
// returns how many apps it deleted. Current is the folder of the build that just ended.
func deleteOldApps(current, environment, platform string, keepApps int) (int, error) {
	builds := filepath.Dir(current)
	entries, err := os.ReadDir(builds)
	if err != nil {
		return 0, fmt.Errorf("find old builds: %w", err)
	}
	var problems []error
	var apps []oldApp
	for _, entry := range entries {
		folder := filepath.Join(builds, entry.Name())
		if folder == current {
			continue
		}
		about, isThere, err := readRecord(folder)
		if err != nil {
			problems = append(problems, err)
			continue // when in doubt, delete nothing
		}
		if !isThere {
			continue
		}
		if about.Environment != environment {
			continue
		}
		for _, build := range about.Builds {
			if build.Platform != platform || build.App == "" {
				continue
			}
			// Only the name counts, so we never delete anything outside of our folder. The
			// project can also have moved since then.
			app := filepath.Join(folder, filepath.Base(build.App))
			if _, err := os.Lstat(app); err == nil && filepath.Dir(app) == folder {
				apps = append(apps, oldApp{path: app, started: about.Started})
			}
		}
	}

	slices.SortFunc(apps, func(a, b oldApp) int { return cmp.Or(b.started.Compare(a.started), cmp.Compare(b.path, a.path)) })
	deleted := 0
	for _, app := range apps[min(len(apps), keepApps-1):] { // the app we just built is one of those we keep
		if err := os.RemoveAll(app.path); err != nil {
			problems = append(problems, fmt.Errorf("delete an old app: %w", err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(problems...)
}
