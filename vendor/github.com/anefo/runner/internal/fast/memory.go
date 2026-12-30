// Package fast remembers what the last app of an environment was made from. When only the
// JavaScript of the app has changed since then, the app needs no build in Gradle or Xcode.
package fast

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anefo/rebundle/android"
	"github.com/anefo/rebundle/inputs"
	"github.com/anefo/rebundle/reads"
	"github.com/anefo/runner/internal/atomicfile"
)

// Memory is what we know about the last app of one environment and platform. It has no
// values of the env file.
type Memory struct {
	Version  int             `json:"version"`
	App      string          `json:"app"` // the APK, or the folder of the iOS app
	Snapshot inputs.Snapshot `json:"snapshot"`
	Bundled  reads.App       `json:"bundled"` // what the bundler has read
	Android  *android.Build  `json:"android,omitempty"`
	IOS      *IOS            `json:"ios,omitempty"`
}

// IOS is what we need to ask Xcode again about the app.
type IOS struct {
	Target    string   `json:"target"`
	Processor []string `json:"processor"`
	Pods      string   `json:"pods"` // see Pods
}

// version changes when a new version of runner makes apps in another way, or reads the
// project in another way. Then every app gets a full build first.
const version = 1

func file(app, environment, platform string) string {
	return filepath.Join(app, ".anefo", "last", url.PathEscape(environment)+"."+platform+".json")
}

// Load returns what we know. Nothing is known before the first build, and after a build that
// is no base for the next one.
func Load(app, environment, platform string) (memory Memory, isKnown bool, err error) {
	content, err := os.ReadFile(file(app, environment, platform))
	if errors.Is(err, fs.ErrNotExist) {
		return Memory{}, false, nil
	}
	if err != nil {
		return Memory{}, false, fmt.Errorf("read about the last app: %w", err)
	}
	if err := json.Unmarshal(content, &memory); err != nil {
		return Memory{}, false, fmt.Errorf("read about the last app: %w", err)
	}
	if memory.Version != version {
		return Memory{}, false, nil
	}
	if _, err := os.Stat(memory.App); errors.Is(err, fs.ErrNotExist) {
		return Memory{}, false, nil // someone has deleted it
	} else if err != nil {
		return Memory{}, false, fmt.Errorf("find the last app: %w", err)
	}
	return memory, true, nil
}

// Save makes the app the base for the next build.
func (m Memory) Save(app, environment, platform string) error {
	m.Version = version
	content, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("remember the app: %w", err)
	}
	name := file(app, environment, platform)
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		return fmt.Errorf("remember the app: %w", err)
	}
	if err := atomicfile.Write(name, content, 0o600); err != nil {
		return fmt.Errorf("remember the app: %w", err)
	}
	return nil
}

// Forget makes the next build a full one.
func Forget(app, environment, platform string) error {
	if err := os.Remove(file(app, environment, platform)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("forget the last app: %w", err)
	}
	return nil
}

// Changes returns what is different since the last app.
func (m Memory) Changes(now inputs.Snapshot) []inputs.Change {
	return slices.DeleteFunc(m.Snapshot.Compare(now), func(change inputs.Change) bool {
		// React Native writes this file when the pods are installed for the first time. It only
		// says which Node to use, and new JavaScript is made with it anyway.
		return change.Kind == inputs.Added && path.Base(change.Name) == ".xcode.env.local"
	})
}

// IsNative reports whether something has changed that is no JavaScript of the project. When
// it says no, that still has to be checked with the bundler.
func IsNative(changes []inputs.Change) bool {
	return slices.ContainsFunc(changes, func(change inputs.Change) bool { return !change.IsScript })
}

// Describe says for a person what has changed, with the most telling names first.
func Describe(changes []inputs.Change) string {
	const most = 3
	changes = slices.Clone(changes)
	slices.SortStableFunc(changes, func(a, b inputs.Change) int { return rank(a) - rank(b) })
	var names []string
	for _, change := range changes[:min(len(changes), most)] {
		_, library, isLibrary := strings.Cut(change.Name, "node_modules/")
		if isLibrary {
			change.Name = library
		}
		names = append(names, change.Name+" "+map[inputs.Kind]string{inputs.Added: "is new", inputs.Removed: "is gone", inputs.Changed: "changed"}[change.Kind])
	}
	text := strings.Join(names, ", ")
	if more := len(changes) - most; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// rank puts libraries first, because a person knows their names, and lockfiles last.
func rank(change inputs.Change) int {
	switch {
	case strings.Contains(change.Name, "node_modules/"):
		return 0
	case strings.Contains(change.Name, "lock"), path.Base(change.Name) == "package.json":
		return 2
	}
	return 1
}
