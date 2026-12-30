// Package inputs finds out what changed in a React Native project since an earlier build.
//
// It does not look for native changes, because one could be missed. It reads every file,
// and leaves out only what the build tools write themselves. Whoever uses it can then
// skip the native build only when all changes are known to be harmless.
package inputs

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
)

// ErrOutside means that the project has a link to a place that we do not read. Something
// can change there without us noticing.
var ErrOutside = errors.New("a link leads to a place outside of the project, or to files that a build makes")

// Snapshot is what a build was made from.
type Snapshot struct {
	// Files has a hash for each file, by its path with slashes. An installed library is
	// one entry, such as node_modules/react-native-svg.
	Files map[string]string `json:"files"`
	// Facts are things that are not in a file, such as the version of Xcode.
	Facts map[string]string `json:"facts"`
}

// Take reads the project. The root is the folder where the packages are installed, so in
// a monorepo it has all the apps.
func Take(ctx context.Context, root string, facts map[string]string) (Snapshot, error) {
	found, err := find(ctx, root)
	if err != nil {
		return Snapshot{}, err
	}
	hashes, err := hashAll(ctx, root, found)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Files: byLibrary(hashes), Facts: maps.Clone(facts)}, nil
}

// Kind says what happened to something.
type Kind string

// The kinds of a Change.
const (
	Added   Kind = "added"
	Removed Kind = "removed"
	Changed Kind = "changed"
)

// Change is one difference between two snapshots.
type Change struct {
	Name string // a path, a library or a fact
	Kind Kind
	// IsScript is true for JavaScript and TypeScript of the project itself. The native
	// code is not made from it, as far as its name can tell. A build script can have such a
	// name too, so check that the bundler reads the file before you rely on this.
	IsScript bool
}

// Compare returns what is different now, sorted by name.
func (s Snapshot) Compare(now Snapshot) []Change {
	changes := compare(s.Files, now.Files)
	for i := range changes {
		changes[i].IsScript = isScript(changes[i].Name)
	}
	changes = append(changes, compare(s.Facts, now.Facts)...)
	slices.SortFunc(changes, func(a, b Change) int { return cmp.Compare(a.Name, b.Name) })
	return changes
}

func compare(before, now map[string]string) []Change {
	var changes []Change
	for name, value := range now {
		if old, isThere := before[name]; !isThere {
			changes = append(changes, Change{Name: name, Kind: Added})
		} else if old != value {
			changes = append(changes, Change{Name: name, Kind: Changed})
		}
	}
	for name := range before {
		if _, isThere := now[name]; !isThere {
			changes = append(changes, Change{Name: name, Kind: Removed})
		}
	}
	return changes
}
