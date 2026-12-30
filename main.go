// Command anefo builds React Native apps on your own machine.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/anefo/runner/command"
)

// version is set when a release is built.
var version = "development"

const exitInvalid = 2 // nothing has started, as in runner

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run chooses the brick that does the work.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	runner := command.Program{Menu: "anefo", Build: "anefo build"}
	first := ""
	if len(args) > 0 {
		first = args[0]
	}
	switch first {
	case "", "init", "--full", "-full", "--help", "-help", "-h":
		return command.Run(ctx, runner, args, stdin, stdout, stderr)
	case "help":
		return command.Run(ctx, runner, []string{"--help"}, stdin, stdout, stderr)
	case "build":
		// For runner alone this is a command. Here it must not look like a build that worked.
		if len(args) > 1 && args[1] == "init" {
			_, _ = fmt.Fprintln(stderr, "error: 'anefo build' has no command \"init\", use 'anefo init'")
			return exitInvalid
		}
		return command.Run(ctx, runner, args[1:], stdin, stdout, stderr)
	case "version", "--version", "-version", "-v":
		if _, err := fmt.Fprintln(stdout, "anefo", version); err != nil {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "error: there is no command %q, see 'anefo help'\n", first)
	return exitInvalid
}
