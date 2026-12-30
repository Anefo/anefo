package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ErrSilent means that a program was stopped because it printed nothing for too long. A
// build tool that hangs would block the machine forever.
var ErrSilent = errors.New("it hangs")

// Command is a build tool to run without a person.
type Command struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string
	Output io.Writer // gets everything it prints
	Errors io.Writer // gets what it prints as an error, when that must not be in Output
	// MayBeSilent is how long it may print nothing before we stop it.
	MayBeSilent time.Duration
}

// RunAlone runs a build tool that starts many programs of its own. When ctx ends it asks
// all of them to stop, and stops waiting a few seconds later.
//
// The tool gets a new session, so it has its own process group and no terminal. A script
// that asks something gets an error and does not wait for an answer. A background helper
// that the tool shares between builds, like the Gradle daemon, is in no group of ours
// and stays.
func RunAlone(ctx context.Context, command Command) error {
	program, err := findProgram(command.Name, command.Env)
	if err != nil {
		return err
	}
	watched, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	silence := time.AfterFunc(command.MayBeSilent, func() { stop(ErrSilent) })
	defer silence.Stop()

	cmd := exec.CommandContext(watched, program, command.Args...) //nolint:gosec // the caller decides what runs
	cmd.Dir = command.Dir
	cmd.Env = command.Env
	output := watchedWriter{Writer: command.Output, silence: silence, limit: command.MayBeSilent}
	cmd.Stdout = output
	cmd.Stderr = output
	if command.Errors != nil {
		cmd.Stderr = watchedWriter{Writer: command.Errors, silence: silence, limit: command.MayBeSilent}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) // negative: the whole group
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return fmt.Errorf("stop %s: %w", command.Name, err)
		}
		return nil
	}
	cmd.WaitDelay = patience

	err = cmd.Run()
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // it was fine, but something it left running has its output open
		return nil
	case ctx.Err() != nil:
		return ErrStopped
	case errors.Is(context.Cause(watched), ErrSilent):
		return fmt.Errorf("%w: it printed nothing for %v, so it was stopped", ErrSilent, command.MayBeSilent)
	}
	return err //nolint:wrapcheck // the caller knows what it ran
}

// findProgram looks in the PATH that the program will get. Go looks in ours, which can
// have another version of the same program.
func findProgram(name string, environment []string) (string, error) {
	path, isSet := "", false
	for _, variable := range environment {
		if value, found := strings.CutPrefix(variable, "PATH="); found {
			path, isSet = value, true // the last one counts
		}
	}
	if !isSet || strings.Contains(name, "/") {
		return name, nil
	}
	for _, folder := range filepath.SplitList(path) {
		if !filepath.IsAbs(folder) {
			continue
		}
		if program, err := exec.LookPath(filepath.Join(folder, name)); err == nil {
			return program, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// watchedWriter restarts the time that a program may be silent at everything it prints.
type watchedWriter struct {
	io.Writer
	silence *time.Timer
	limit   time.Duration
}

func (w watchedWriter) Write(data []byte) (int, error) {
	w.silence.Reset(w.limit)
	return w.Writer.Write(data) //nolint:wrapcheck // it stands in for the other writer
}
