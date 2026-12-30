// Package menu asks the person at the terminal to choose from a list.
package menu

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/anefo/runner/internal/style"
)

// Errors returned by Choose.
var (
	ErrNotTerminal = errors.New("nobody can answer, this is not a terminal")
	ErrCancelled   = errors.New("cancelled")
)

// A line that wraps in a narrow window would take two rows, and erasing by line
// count would leave half of it behind. So long lines are cut while the menu is open.
const (
	menuOpen  = "\x1b[?7l\x1b[?25l" + MouseOn // no wrapping, hide the cursor
	menuClose = MouseOff + "\x1b[?7h\x1b[?25h"
)

// Choose shows the options and returns the one the person picks. It returns
// ErrNotTerminal when nobody is there to answer, like in CI.
func Choose(in io.Reader, out io.Writer, question string, options []string) (string, error) {
	return ask(in, out, func(keyboard io.Reader) (string, error) {
		return choose(keyboard, out, question, options)
	})
}

// CanAsk reports whether someone is there to answer.
func CanAsk(in io.Reader, out io.Writer) bool {
	return !inCI() && IsTerminal(in) && IsTerminal(out)
}

// ask prepares the terminal for a menu, and puts it back in the end.
func ask[T any](in io.Reader, out io.Writer, show func(keyboard io.Reader) (T, error)) (T, error) {
	var none T
	keyboard, isFile := in.(*os.File)
	if !isFile || !CanAsk(in, out) {
		return none, ErrNotTerminal
	}

	// A signal would end the program without running deferred functions, and leave
	// the terminal without echo. So signals become a normal error while we wait.
	stopped := catchSignals()
	defer signal.Stop(stopped)

	restore, err := readKeyByKey(keyboard)
	if err != nil {
		return none, err
	}
	answer, err := orStopped(stopped, func() (T, error) {
		watch := &mouseWatch{Reader: keyboard}
		answer, err := show(watch)
		if watch.isUsed {
			err = errors.Join(err, discardMouse(keyboard))
		}
		return answer, err
	})
	_, screenErr := io.WriteString(out, menuClose) // a signal leaves the menu open
	return answer, errors.Join(err, screenErr, restore())
}

// StopSignals returns all signals that ask us to stop: Ctrl+C, Ctrl+\, kill, and a closed
// window. Whoever catches one has to react to it, because Go then no longer exits.
func StopSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP}
}

// catchSignals returns a channel that receives them.
func catchSignals() chan os.Signal {
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, StopSignals()...)
	return stopped
}

// orStopped returns the answer, or ErrCancelled if a signal arrives first.
func orStopped[T any](stopped <-chan os.Signal, ask func() (T, error)) (T, error) {
	type result struct {
		answer T
		err    error
	}
	answered := make(chan result, 1)
	go func() {
		answer, err := ask()
		answered <- result{answer, err}
	}()
	select {
	case got := <-answered:
		return got.answer, got.err
	case received := <-stopped:
		var none T
		return none, fmt.Errorf("%w: %v", ErrCancelled, received)
	}
}

// inCI is needed because some CI systems run jobs in a terminal too. Nearly all
// of them set CI.
func inCI() bool {
	value := os.Getenv("CI")
	return value != "" && value != "false"
}

// choose is Choose without the terminal, so tests can press the keys.
func choose(in io.Reader, out io.Writer, question string, options []string) (string, error) {
	keys := bufio.NewReader(in)
	screen := &screen{out: out}
	screen.print("%s%s\n%s\n", menuOpen, question, style.Grey.Paint("Up and down to move, Enter to choose"))
	defer screen.print(menuClose)

	current := 0
	for {
		for i, option := range options {
			if i == current {
				screen.print("%s\n", style.Blue.Paint("> "+option))
			} else {
				screen.print("  %s\n", option)
			}
		}
		if screen.err != nil {
			return "", fmt.Errorf("show menu: %w", screen.err)
		}

		press, err := screen.readPress(keys)
		if err != nil {
			return "", err
		}
		if line := len(options) + press.Row; press.Key == KeyClick && line >= 0 && line < len(options) {
			current, press.Key = line, KeyEnter
		}
		switch press.Key {
		case KeyUp:
			current = max(current-1, 0)
		case KeyDown:
			current = min(current+1, len(options)-1)
		case KeyEnter:
			screen.eraseLines(len(options) + 2) // the question and the hint too
			screen.print("%s%s %s\n", menuClose, question, style.Blue.Paint(options[current]))
			return options[current], screen.err
		case KeyCancel:
			return "", ErrCancelled
		}
		screen.eraseLines(len(options))
	}
}

// screen remembers the first error, so callers can check once after many prints.
type screen struct {
	out    io.Writer
	err    error
	button button
}

func (s *screen) print(format string, args ...any) {
	if s.err == nil {
		_, s.err = fmt.Fprintf(s.out, format, args...)
	}
}

func (s *screen) eraseLines(count int) {
	s.print("\x1b[%dA\x1b[J", count) // move up, then clear to the end
}
