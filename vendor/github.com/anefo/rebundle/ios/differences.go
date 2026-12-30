package ios

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// differences returns the names of the files that are not the same in both apps.
func differences(one, other string) ([]string, error) {
	first, err := describe(one)
	if err != nil {
		return nil, err
	}
	second, err := describe(other)
	if err != nil {
		return nil, err
	}
	var names []string
	for name, what := range first {
		if !bytes.Equal(second[name], what) {
			names = append(names, name)
		}
	}
	for name := range second {
		if _, isThere := first[name]; !isThere {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// describe returns for every file what it is, who may run it, and a hash.
func describe(app string) (map[string][]byte, error) {
	found := map[string][]byte{}
	err := filepath.WalkDir(app, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(app, path)
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		info, err := entry.Info()
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		hash := sha256.New()
		// Who may read a file depends on the settings of the user, not on the build.
		_, _ = fmt.Fprintln(hash, info.Mode().Type(), info.Mode()&0o100)
		if info.Mode()&fs.ModeSymlink != 0 {
			leads, err := os.Readlink(path)
			_, _ = io.WriteString(hash, leads)
			found[name] = hash.Sum(nil)
			return err //nolint:wrapcheck // wrapped below
		}
		file, err := os.Open(path) //nolint:gosec // inside the app
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		_, err = io.Copy(hash, file)
		found[name] = hash.Sum(nil)
		return errors.Join(err, file.Close())
	})
	if err != nil {
		return nil, fmt.Errorf("read the app: %w", err)
	}
	return found, nil
}
