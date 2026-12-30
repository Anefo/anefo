package inputs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// file is something to hash. Its name has slashes and starts at the root.
type file struct {
	name string
	mode fs.FileMode
}

// find returns all files and links of the project, without what is only an output.
func find(ctx context.Context, root string) ([]file, error) {
	place, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("find the project: %w", err)
	}
	var found []file
	links := map[string]string{} // to where each one leads
	seen := map[string]bool{}    // files and folders that we read
	var walk func(folder string) error
	walk = func(folder string) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("read the project: %w", err)
		}
		entries, err := os.ReadDir(filepath.Join(place, filepath.FromSlash(folder)))
		if err != nil {
			return fmt.Errorf("read the project: %w", err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		for _, entry := range entries {
			if isOutput(folder, entry.Name(), names) {
				continue
			}
			name := path.Join(folder, entry.Name())
			seen[name] = true
			if entry.IsDir() {
				if err := walk(name); err != nil {
					return err
				}
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("read the project: %w", err)
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				if links[name], err = follow(place, name); err != nil {
					return err
				}
			}
			found = append(found, file{name, info.Mode()})
		}
		return nil
	}
	seen["."] = true
	if err := walk("."); err != nil {
		return nil, err
	}
	for name, target := range links {
		if target != "" && !seen[target] { // it can be one of the folders that we leave out
			return nil, fmt.Errorf("%w: %s leads to %s", ErrOutside, name, target)
		}
	}
	return found, nil
}

// follow returns where a link leads in the end, from the root and with slashes. It returns
// nothing for a link to nothing.
func follow(root, name string) (string, error) {
	target, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil // its text is in the hash, and a new target is a new file
	}
	if err != nil {
		return "", fmt.Errorf("follow a link: %w", err)
	}
	inside, err := filepath.Rel(root, target)
	if err != nil {
		return "", fmt.Errorf("follow a link: %w", err)
	}
	return filepath.ToSlash(inside), nil
}

// hashAll reads several files at once, because a project can have a hundred thousand.
func hashAll(ctx context.Context, root string, found []file) (map[string]string, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	work := make(chan file)
	var mutex sync.Mutex
	hashes := make(map[string]string, len(found))
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for one := range work {
				hash, err := hashOne(root, one)
				if err != nil {
					stop(err)
					return
				}
				mutex.Lock()
				hashes[one.name] = hash
				mutex.Unlock()
			}
		})
	}
	for _, one := range found {
		select {
		case work <- one:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	workers.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("read the project: %w", err)
	}
	return hashes, nil
}

func hashOne(root string, one file) (string, error) {
	where := filepath.Join(root, filepath.FromSlash(one.name))
	switch {
	case one.mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(where)
		if err != nil {
			return "", fmt.Errorf("read a link: %w", err)
		}
		return "link to " + filepath.ToSlash(target), nil
	case !one.mode.IsRegular(): // reading a pipe could wait forever
		return "no file: " + one.mode.Type().String(), nil
	}
	content, err := os.Open(where) //nolint:gosec // a file of the project
	if err != nil {
		return "", fmt.Errorf("read a file: %w", err)
	}
	defer func() { _ = content.Close() }() // we only read it
	hash := sha256.New()
	if _, err := io.Copy(hash, content); err != nil {
		return "", fmt.Errorf("read %s: %w", one.name, err)
	}
	text := hex.EncodeToString(hash.Sum(nil))
	if one.mode&0o111 != 0 { // a script that cannot run any more changes the build
		text += " program"
	}
	return text, nil
}

// byLibrary makes one hash of all files in an installed library. That keeps a snapshot
// small, and a person wants to read the name of the library.
func byLibrary(hashes map[string]string) map[string]string {
	short := map[string]string{}
	inside := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		if owner := library(name); owner == "" || owner == name {
			short[name] = hashes[name]
		} else {
			inside[owner] = append(inside[owner], strings.TrimPrefix(name, owner)+"\x00"+hashes[name]+"\n")
		}
	}
	for owner, files := range inside {
		sum := sha256.Sum256([]byte(strings.Join(files, "")))
		short[owner] = hex.EncodeToString(sum[:])
	}
	return short
}
