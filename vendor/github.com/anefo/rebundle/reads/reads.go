// Package reads finds out which files of a project the bundler puts into the app. A changed
// file that is not one of them can be a part of the native build, whatever its name is. So can
// one that a script of the native build uses too.
package reads

import (
	_ "embed" // for the program that listens
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrNotHeard means that no Node program has made JavaScript with our environment, or that
// we could not see what it has read.
var ErrNotHeard = errors.New("could not find out which files the bundler reads")

//go:embed listen.cjs
var program []byte

// Listener hears what the bundler reads. Use a new one for each app, and close it in the end.
type Listener struct{ folder string }

// Listen makes a Listener.
func Listen() (Listener, error) {
	folder, err := os.MkdirTemp("", "rebundle-reads-")
	if err != nil {
		return Listener{}, fmt.Errorf("listen to the bundler: %w", err)
	}
	listener := Listener{folder: folder}
	if err := os.WriteFile(listener.program(), program, 0o600); err != nil {
		return Listener{}, errors.Join(fmt.Errorf("listen to the bundler: %w", err), listener.Close())
	}
	return listener, nil
}

func (l Listener) program() string { return filepath.Join(l.folder, "listen.cjs") }

// Close deletes the files of the Listener.
func (l Listener) Close() error {
	if err := os.RemoveAll(l.folder); err != nil {
		return fmt.Errorf("stop listening to the bundler: %w", err)
	}
	return nil
}

// Env adds the Listener to the environment of a program that makes the JavaScript.
func (l Listener) Env(environment []string) []string {
	quoted := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(l.program()) + `"`
	options := "--require=" + quoted
	for _, one := range slices.Backward(environment) { // the last one counts
		if own, isThere := strings.CutPrefix(one, "NODE_OPTIONS="); isThere {
			options = strings.TrimSpace(own + " " + options)
			break
		}
	}
	return append(slices.Clone(environment), "NODE_OPTIONS="+options, "REBUNDLE_LISTEN="+l.folder)
}

// App is what the bundler has put into an app. The names are as in inputs.Snapshot, without
// the libraries, because a change in one always needs a native build.
type App struct {
	Entries []string `json:"entries"` // where the bundler starts, such as index.js
	Files   []string `json:"files"`
}

// App returns what we have heard.
func (l Listener) App(root string) (App, error) {
	entries, err := os.ReadDir(l.folder)
	if err != nil {
		return App{}, fmt.Errorf("find what the bundler reads: %w", err)
	}
	root, err = filepath.EvalSymlinks(root) // the bundler uses the real paths
	if err != nil {
		return App{}, fmt.Errorf("find the project: %w", err)
	}
	var app App
	for _, entry := range entries {
		if !entry.IsDir() { // our program
			continue
		}
		start, files, err := readMap(filepath.Join(l.folder, entry.Name()))
		if err != nil {
			return App{}, err
		}
		app.Entries = append(app.Entries, ofProject(root, []string{start})...)
		app.Files = append(app.Files, ofProject(root, files)...)
	}
	if len(app.Files) == 0 {
		return App{}, fmt.Errorf("%w: no Node program with our options has made any JavaScript", ErrNotHeard)
	}
	return App{Entries: sorted(app.Entries), Files: sorted(app.Files)}, nil
}

func sorted(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}

// ofProject returns the names of the files that are a part of the project. The others are a
// library, or have a name that is no path, such as __prelude__.
func ofProject(root string, files []string) []string {
	var names []string
	for _, file := range files {
		name, err := filepath.Rel(root, file)
		if err != nil || !filepath.IsLocal(name) {
			continue
		}
		name = filepath.ToSlash(name)
		if !slices.Contains(strings.Split(name, "/"), "node_modules") {
			names = append(names, name)
		}
	}
	return names
}

// readMap returns the first file of one bundle, and all of them.
func readMap(folder string) (start string, files []string, err error) {
	entry, err := os.ReadFile(filepath.Join(folder, "entry")) //nolint:gosec // our own file
	if errors.Is(err, fs.ErrNotExist) {                       // the folder is there from the start
		return "", nil, fmt.Errorf("%w: it did not end well", ErrNotHeard)
	}
	if err != nil {
		return "", nil, fmt.Errorf("read a source map: %w", err)
	}
	content, err := os.ReadFile(filepath.Join(folder, "map")) //nolint:gosec // our own file
	if err != nil {
		return "", nil, fmt.Errorf("read a source map: %w", err)
	}
	var found sourceMap
	if err := json.Unmarshal(content, &found); err != nil {
		return "", nil, fmt.Errorf("read a source map: %w", err)
	}
	files = found.all()
	// If another version of the bundler writes other names, we would not see it later.
	start, err = filepath.EvalSymlinks(string(entry))
	if err != nil || !slices.Contains(files, start) {
		return "", nil, fmt.Errorf("%w: its source map does not have the first file, %q", ErrNotHeard, entry)
	}
	return start, files, nil
}

// sourceMap can have parts that are source maps too.
type sourceMap struct {
	Sources  []string `json:"sources"`
	Sections []struct {
		Map sourceMap `json:"map"`
	} `json:"sections"`
}

func (m sourceMap) all() []string {
	sources := m.Sources
	for _, section := range m.Sections {
		sources = append(sources, section.Map.all()...)
	}
	return sources
}
