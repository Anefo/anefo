package reads

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anefo/rebundle/inputs"
)

// Native returns the changes that can matter to the native build. When it returns nothing,
// new JavaScript is all that the app needs. Before is from the finished app, and after from
// the new JavaScript. The snapshot is of the project as it is now.
//
// It cannot know about a script of the native build that uses JavaScript of the app without
// naming the file, for example because it lists a folder or takes the name from a variable.
func Native(root string, now inputs.Snapshot, changes []inputs.Change, before, after App) ([]inputs.Change, error) {
	app := slices.Concat(before.Files, after.Files)
	names := slices.AppendSeq(slices.Clone(app), maps.Keys(now.Files))
	shared, err := usedByBuild(root, sorted(names), slices.Concat(before.Entries, after.Entries))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(changes), func(change inputs.Change) bool {
		return change.IsScript && slices.Contains(app, change.Name) && !shared[change.Name]
	}), nil
}

// usedByBuild returns the JavaScript that a native build can use. It starts at the files that
// tell the build what to do, looks which scripts they name, then which ones those name, and
// so on. A name can also be in a comment, and then we count too much. That costs time, but
// never gives a wrong app.
func usedByBuild(root string, names, entries []string) (map[string]bool, error) {
	scripts, commands := newIndex(), map[string][]text{}
	var queue []text
	for _, name := range names {
		switch {
		case slices.Contains(strings.Split(name, "/"), "node_modules"):
		case path.Base(name) == "package.json":
			own, err := readManifest(root, name)
			if err != nil {
				return nil, err
			}
			// The one with the entry is the app itself, and nobody uses that as a package.
			if folder := path.Dir(name); own.Name != "" && !slices.ContainsFunc(entries, func(entry string) bool {
				return folder == "." || strings.HasPrefix(entry, folder+"/")
			}) {
				scripts.packages[own.Name] = folder
			}
			for program, file := range own.programs() {
				scripts.programs[program] = path.Join(path.Dir(name), file)
			}
			for command, content := range own.Scripts {
				one := text{name: name, content: []byte(content)}
				if slices.Contains(ofInstall, command) {
					queue = append(queue, one) // the package manager runs these by itself
				} else {
					commands[command] = append(commands[command], one)
				}
			}
		case isBuildFile(name):
			one, err := readText(root, name)
			if err != nil {
				return nil, err
			}
			queue = append(queue, one)
		// The build names the first file too, but only to start the bundler.
		case canRun(name) && !slices.Contains(entries, name):
			scripts.add(name)
		}
	}
	used := map[string]bool{}
	for len(queue) > 0 {
		now := queue[0]
		queue = queue[1:]
		for _, name := range scripts.namedIn(now) {
			if used[name] {
				continue
			}
			used[name] = true
			next, err := readText(root, name)
			if err != nil {
				return nil, err
			}
			queue = append(queue, next)
		}
		for _, word := range calledIn(now) {
			for command, contents := range commands {
				if calls(word, command) {
					queue = append(queue, contents...)
					delete(commands, command) // once is enough
				}
			}
		}
	}
	return used, nil
}

// ofInstall has the commands that a package manager runs by itself.
var ofInstall = []string{
	"preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare",
	"predependencies", "dependencies", "postdependencies", "pnpm:devPreinstall",
}

// calls reports whether a word runs this command. It can be a pattern, as in "run-s icons:*",
// or start with something else, as in "npm:icons" and "nx run app:icons".
func calls(word, command string) bool {
	_, rest, _ := strings.Cut(word, ":")
	for _, one := range []string{word, rest} {
		if strings.Trim(one, "*:/.") == "" {
			continue
		}
		for _, name := range []string{one, "pre" + one, "post" + one} { // npm runs all three
			if isIt, err := path.Match(name, command); isIt && err == nil {
				return true
			}
		}
	}
	return false
}

// readText returns nothing for a file that only the finished app had, and for a link to a
// folder, because the files in there have names of their own.
func readText(root, name string) (text, error) {
	file := filepath.Join(root, filepath.FromSlash(name))
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
		return text{}, nil
	}
	if err != nil {
		return text{}, fmt.Errorf("find the scripts of the native build: %w", err)
	}
	content, err := os.ReadFile(file) //nolint:gosec // in the project
	if err != nil {
		return text{}, fmt.Errorf("find the scripts of the native build: %w", err)
	}
	if bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0 { // a program or an image, as Git decides it
		return text{}, nil
	}
	return text{name: name, content: content}, nil
}

// manifest is what we need from a package.json.
type manifest struct {
	Name    string            `json:"name"`
	Scripts map[string]string `json:"scripts"`
	Bin     json.RawMessage   `json:"bin"`
}

// programs returns the files that the package manager lets others start by a name alone.
func (m manifest) programs() map[string]string {
	var file string
	if json.Unmarshal(m.Bin, &file) == nil && file != "" {
		return map[string]string{path.Base(m.Name): file}
	}
	var files map[string]string
	if json.Unmarshal(m.Bin, &files) != nil {
		return nil // it has none
	}
	return files
}

func readManifest(root, name string) (manifest, error) {
	file, err := readText(root, name)
	if err != nil || len(file.content) == 0 {
		return manifest{}, err
	}
	var found manifest
	if err := json.Unmarshal(file.content, &found); err != nil {
		return manifest{}, fmt.Errorf("read %s: %w", name, err)
	}
	return found, nil
}

// isBuildFile is about the files that a native build starts with.
func isBuildFile(name string) bool {
	if base := path.Base(name); base == "Podfile" || strings.HasPrefix(base, "react-native.config.") {
		return true
	}
	folders := strings.Split(path.Dir(name), "/")
	// Gradle runs this code. The other Kotlin and Java is compiled into the app.
	if slices.Contains(folders, "buildSrc") || slices.Contains(folders, "build-logic") {
		return true
	}
	if !slices.Contains(folders, "ios") && !slices.Contains(folders, "android") {
		return path.Ext(name) == ".podspec"
	}
	return canRun(name) && !isScript(name) || slices.Contains([]string{
		".gradle", ".kts", ".properties", ".cmake", ".txt",
		".podspec", ".pbxproj", ".xcscheme", ".xcconfig", ".env", ".local",
	}, path.Ext(name))
}

// canRun is about files that a build file can start, or that such a file can use.
func canRun(name string) bool {
	return isScript(name) || slices.Contains([]string{".sh", ".bash", ".zsh", ".rb", ".py", ".gradle", ".kts", ".json", ".yml", ".yaml", ""}, path.Ext(name))
}
