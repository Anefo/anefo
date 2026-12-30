// Package command is all of runner, for another program that wants to have it inside. It is
// the only package that others can use.
package command

import (
	"context"
	"io"

	"github.com/anefo/runner/internal/cli"
)

// Program says how a person starts runner, for the help.
type Program = cli.Program

// Run executes one command: "init", a build with flags or JSON, or the menu without anything.
// It returns the exit code: 0 when it worked, 1 when it failed, and 2 when the request was
// wrong, so nothing has started.
func Run(ctx context.Context, program Program, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cli.Run(ctx, program, args, stdin, stdout, stderr)
}
