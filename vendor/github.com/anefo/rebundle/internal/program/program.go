//go:build unix

// Package program runs a program, and can stop it together with what it started.
package program

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Run waits for the program. All that it prints goes to the log. The caller of rebundle can
// bring its own way to run it, and then that also has to stop the children.
func Run(cmd *exec.Cmd, own func(*exec.Cmd) error, log io.Writer) error {
	cmd.Stdout, cmd.Stderr = log, log
	if own != nil {
		return own(cmd)
	}
	// Go alone stops only the program, and the bundler would still write its JavaScript.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a group of its own
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone // it was faster, so this is no problem
		}
		if err != nil {
			return fmt.Errorf("stop the program: %w", err)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second // for one that has left the group and keeps the log open
	return cmd.Run()                //nolint:wrapcheck // the callers say what they wanted
}
