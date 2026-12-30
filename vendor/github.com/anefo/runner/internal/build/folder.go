package build

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/anefo/runner/internal/plan"
)

// ourFolder makes .anefo in the app. This is where everything we keep goes.
func ourFolder(app string) (string, error) {
	ours := filepath.Join(app, ".anefo")
	if err := os.MkdirAll(ours, 0o750); err != nil {
		return "", fmt.Errorf("create .anefo folder: %w", err)
	}
	// This makes Git ignore the folder, without a change to the project's own files.
	if err := os.WriteFile(filepath.Join(ours, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		return "", fmt.Errorf("create .anefo folder: %w", err)
	}
	return ours, nil
}

// newFolder makes the folder for the files of one build, like
// .anefo/builds/20261228-195200 in the app.
func newFolder(app string, now time.Time) (string, error) {
	ours, err := ourFolder(app)
	if err != nil {
		return "", err
	}
	builds := filepath.Join(ours, "builds")
	if err := os.MkdirAll(builds, 0o750); err != nil {
		return "", fmt.Errorf("create build folder: %w", err)
	}
	name := now.Format("20060102-150405")
	for i := 1; ; i++ {
		folder := filepath.Join(builds, name)
		if i > 1 { // another build started in the same second
			folder += fmt.Sprintf("-%d", i)
		}
		err := os.Mkdir(folder, 0o750)
		if err == nil {
			return folder, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("create build folder: %w", err)
		}
	}
}

// lock makes sure that only one build at a time uses an install folder. Two installs
// would delete each other's packages. The lock ends with our process, whatever happens to it.
func lock(folder string) (unlock func(), err error) {
	ours, err := ourFolder(folder)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(ours, "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // in our folder
	if err != nil {
		return nil, fmt.Errorf("lock the install folder: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: another build is running in %s", plan.ErrRejected, folder)
		}
		return nil, fmt.Errorf("lock the install folder: %w", err)
	}
	return func() { _ = file.Close() }, nil
}

// keep copies the APKs to the folder of this build, because the next build replaces
// them. It returns the path of the APK, or of the folder when there are several.
func keep(apks []string, folder string) (kept string, err error) {
	defer func() {
		if err != nil && kept != "" { // with a full disk, half an app would only take space
			err = errors.Join(err, os.RemoveAll(kept))
			kept = ""
		}
	}()
	if len(apks) == 1 {
		return copyTo(folder, apks[0])
	}
	folder = filepath.Join(folder, "apks")
	if err := os.Mkdir(folder, 0o750); err != nil {
		return "", fmt.Errorf("keep the app: %w", err)
	}
	for _, apk := range apks {
		if _, err := copyTo(folder, apk); err != nil {
			return folder, err
		}
	}
	return folder, nil
}

func copyTo(folder, path string) (copied string, err error) {
	source, err := os.Open(path) //nolint:gosec // Gradle told us about it
	if err != nil {
		return "", fmt.Errorf("keep the app: %w", err)
	}
	defer func() { _ = source.Close() }()
	copied = filepath.Join(folder, filepath.Base(path))
	target, err := os.OpenFile(copied, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640) //nolint:gosec // in our folder, and others may install it
	if err != nil {
		return "", fmt.Errorf("keep the app: %w", err)
	}
	_, err = io.Copy(target, source)
	if err := errors.Join(err, target.Close()); err != nil {
		return copied, fmt.Errorf("keep the app: %w", err)
	}
	return copied, nil
}
