package menu

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/anefo/runner/internal/style"
)

// The terminal tells us about clicks and the wheel, with places that can be larger than
// 223. While this is on, it does not select text by itself.
const (
	MouseOn  = "\x1b[?1000h\x1b[?1006h"
	MouseOff = "\x1b[?1006l\x1b[?1000l"
)

// AskPlace makes the terminal answer with the place of the cursor, as KeyPlace. A click
// comes with a place in the window, but we only know where our lines are from the cursor.
const AskPlace = "\x1b[6n"

const mouseStart = "[<"

// readMouse understands a report like [<0;12;5m: the button, the column and the row. A
// small m is for letting go. A click counts only then, because nothing comes after it that
// could reach the shell when the click ends us.
func readMouse(report string) Press {
	var button, column, row int
	var last rune
	if _, err := fmt.Sscanf(report, mouseStart+"%d;%d;%d%c", &button, &column, &row, &last); err != nil {
		return Press{}
	}
	switch {
	case button == 0 && last == 'M':
		return Press{KeyButton, row, column}
	case button == 0 && last == 'm':
		return Press{KeyClick, row, column}
	case button == 64:
		return Press{Key: KeyWheelUp}
	case button == 65:
		return Press{Key: KeyWheelDown}
	}
	return Press{}
}

// button remembers where the button went down.
type button struct{ down Press }

// follow returns the same press, but a click only when the mouse did not move before it.
// Someone who drags wants to select text, or has changed their mind.
func (b *button) follow(press Press) Press {
	switch press.Key {
	case KeyButton:
		b.down = press
	case KeyClick:
		down := b.down
		b.down = Press{}
		if down != (Press{KeyButton, press.Row, press.Column}) {
			return Press{}
		}
	}
	return press
}

// readPlace understands the answer to AskPlace, like [5;1R.
func readPlace(report string) Press {
	var row, column int
	if _, err := fmt.Sscanf(report, "[%d;%dR", &row, &column); err != nil {
		return Press{}
	}
	return Press{KeyPlace, row, column}
}

// readPress returns the next key. The row of a click is counted from the cursor, so -1 is
// the last line that we have written. The wheel moves like the arrows.
func (s *screen) readPress(keys *bufio.Reader) (Press, error) {
	next := func() (Press, error) {
		press, err := readKey(keys)
		return s.button.follow(press), err
	}
	press, err := next()
	for err == nil && press.Key == KeyClick {
		s.print(AskPlace)
		var answer Press
		answer, err = next()
		if answer.Key == KeyPlace {
			press.Row -= answer.Row
			return press, err
		}
		press = answer // the person was faster than the terminal
	}
	switch press.Key {
	case KeyWheelUp:
		press.Key = KeyUp
	case KeyWheelDown:
		press.Key = KeyDown
	}
	return press, err
}

// isOn reports whether a place is on this text in the line. The first place is 1.
func isOn(text, line string, place int) bool {
	before, _, isFound := strings.Cut(style.Plain(line), text)
	start := utf8.RuneCountInString(before) + 1
	return isFound && place >= start && place < start+utf8.RuneCountInString(text)
}

// mouseWatch remembers whether the mouse was used. Then more can be on its way, and it
// would end up as text in the shell.
type mouseWatch struct {
	io.Reader
	isUsed bool
}

func (w *mouseWatch) Read(into []byte) (int, error) {
	count, err := w.Reader.Read(into)
	w.isUsed = w.isUsed || strings.Contains(string(into[:count]), mouseStart)
	return count, err //nolint:wrapcheck // the reader below it is the one that failed
}
