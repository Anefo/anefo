// Package process runs a program and can stop everything that program started.
package process

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// ErrStopped is returned by Run when its context ended before the program did.
var ErrStopped = errors.New("stopped")

const (
	lookEvery = 200 * time.Millisecond
	patience  = 5 * time.Second // how long programs get to stop by themselves
)

// Run runs the program until it ends. If it fails, or if ctx ends first, Run also
// stops every program it started, and returns when none is left, or with an
// error that names the ones it could not stop. After a
// success nothing is stopped, because a program may leave a helper running on
// purpose.
//
// The program shares our terminal, so it can ask the person for a password. That is
// why it cannot simply get its own process group, which a single signal could stop:
// only one group can read from a terminal. Some programs, like yarn 1, also put
// their scripts in other groups. So Run remembers every program it sees instead.
func Run(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start program: %w", err)
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()

	family := newFamily(cmd.Process.Pid)
	ticker := time.NewTicker(lookEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			family.look()
		case err := <-finished:
			// ErrWaitDelay means that the program was fine, but that something it left
			// running still had its output open.
			if err == nil || errors.Is(err, exec.ErrWaitDelay) {
				return nil
			}
			// Ctrl+C reaches the program too, so it can end just before ctx does.
			return errors.Join(err, family.stop())
		case <-ctx.Done():
			err := family.stop()
			if err != nil { // the program itself may be the one we could not stop
				err = errors.Join(err, cmd.Process.Kill())
			}
			select {
			case <-finished:
			case <-time.After(patience): // do not wait forever for one that refuses
			}
			return errors.Join(ErrStopped, err)
		}
	}
}
