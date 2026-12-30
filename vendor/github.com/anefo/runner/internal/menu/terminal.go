package menu

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// IsTerminal reports whether a person is at the other end of an input or output.
func IsTerminal(stream any) bool {
	file, isFile := stream.(*os.File)
	if !isFile {
		return false
	}
	_, err := stty(file, "-g")
	return err == nil
}

// Size returns the size of the window in characters, or 0 when it is not known.
func Size(out io.Writer) (rows, columns int, err error) {
	terminal, isFile := out.(*os.File)
	if !isFile {
		return 0, 0, nil
	}
	return sizeOf(terminal)
}

// sizeOf returns the size of the window in characters. Some terminals do not know it
// and say 0.
func sizeOf(terminal *os.File) (rows, columns int, err error) {
	size, err := stty(terminal, "size")
	if err != nil {
		return 0, 0, err
	}
	if _, err := fmt.Sscan(size, &rows, &columns); err != nil {
		return 0, 0, fmt.Errorf("read the size of the terminal: %w", err)
	}
	return rows, columns, nil
}

// readKeyByKey makes the terminal send every key at once, without showing it and
// without waiting for Enter. The returned function puts everything back.
//
// It throws away the keys pressed before now. Someone who pressed Enter while waiting
// has not seen the question yet, so that must not answer it.
func readKeyByKey(terminal *os.File) (restore func() error, err error) {
	before, err := stty(terminal, "-g")
	if err != nil {
		return nil, err
	}
	restore = func() error {
		_, err := stty(terminal, before)
		return err
	}
	// With min 0, reading returns at once when no key is waiting.
	if _, err := stty(terminal, "-icanon", "-echo", "-isig", "min", "0", "time", "0"); err != nil {
		return nil, err
	}
	if err := discardKeys(terminal); err != nil {
		return nil, errors.Join(err, restore())
	}
	if _, err := stty(terminal, "min", "1"); err != nil {
		return nil, errors.Join(err, restore())
	}
	return restore, nil
}

// discardMouse throws away what the mouse did in the last moment. The menu has turned it
// off already.
func discardMouse(terminal *os.File) error {
	if _, err := stty(terminal, "min", "0", "time", "1"); err != nil {
		return err
	}
	return discardKeys(terminal)
}

func discardKeys(terminal io.Reader) error {
	keys := make([]byte, 256)
	for {
		_, err := terminal.Read(keys)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("discard old keys: %w", err)
		}
	}
}

// KeepSettings remembers the settings of the terminal behind in, and returns a
// function that puts them back. Use it around a program that may be stopped while it
// hides a password, because typing would stay hidden after it. Without a terminal
// there is nothing to do.
func KeepSettings(in io.Reader) (restore func() error) {
	nothing := func() error { return nil }
	terminal, isFile := in.(*os.File)
	if !isFile {
		return nothing
	}
	before, err := stty(terminal, "-g")
	if err != nil {
		return nothing
	}
	return func() error {
		_, err := stty(terminal, before)
		return err
	}
}

// stty changes terminal settings. It comes with macOS and Linux, and using it
// saves us a dependency.
func stty(terminal *os.File, args ...string) (string, error) {
	cmd := exec.Command("stty", args...) //nolint:gosec,noctx // our own arguments, and it ends at once
	cmd.Stdin = terminal
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("change terminal settings: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}
