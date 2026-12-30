package menu

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// Key is a key that means something to us.
type Key int

// The keys.
const (
	KeyOther Key = iota
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyEnter
	KeySpace
	KeyEscape
	KeyPageUp
	KeyPageDown
	KeyL
	KeyCancel // Ctrl+C, or the terminal was closed
	KeyButton // the button of the mouse went down
	KeyClick
	KeyWheelUp
	KeyWheelDown
	KeyPlace // the answer to AskPlace
)

// Press is a key, or something that the mouse did.
type Press struct {
	Key Key
	// Row and Column are only for KeyButton, KeyClick and KeyPlace. The first ones are 1.
	Row, Column int
}

const (
	ctrlC  = 0x03
	ctrlD  = 0x04
	escape = 0x1b
)

func readKey(keys *bufio.Reader) (Press, error) {
	first, err := keys.ReadByte()
	if errors.Is(err, io.EOF) {
		return Press{Key: KeyCancel}, nil // the terminal was closed
	}
	if err != nil {
		return Press{}, fmt.Errorf("read key: %w", err)
	}
	switch first {
	case '\r', '\n':
		return Press{Key: KeyEnter}, nil
	case ' ':
		return Press{Key: KeySpace}, nil
	case 'l', 'L':
		return Press{Key: KeyL}, nil
	case ctrlC, ctrlD:
		return Press{Key: KeyCancel}, nil
	case escape:
		return readArrow(keys)
	}
	return Press{}, nil
}

// readArrow reads the rest of a key that a terminal sends as several bytes at once. An
// arrow is escape, then [ or O, then a letter. Others have numbers before a last letter or
// a ~. The Esc key itself sends only escape, so nothing more is waiting.
func readArrow(keys *bufio.Reader) (Press, error) {
	if keys.Buffered() < 2 {
		return Press{Key: KeyEscape}, nil
	}
	rest := make([]byte, 2)
	if _, err := io.ReadFull(keys, rest); err != nil {
		return Press{}, fmt.Errorf("read key: %w", err)
	}
	for rest[len(rest)-1] >= '0' && rest[len(rest)-1] <= ';' || string(rest) == mouseStart {
		next, err := keys.ReadByte()
		if errors.Is(err, io.EOF) {
			return Press{}, nil // the rest has never come
		}
		if err != nil {
			return Press{}, fmt.Errorf("read key: %w", err)
		}
		rest = append(rest, next)
	}
	text := string(rest)
	switch text {
	case "[5~":
		return Press{Key: KeyPageUp}, nil
	case "[6~":
		return Press{Key: KeyPageDown}, nil
	case "[A", "OA":
		return Press{Key: KeyUp}, nil
	case "[B", "OB":
		return Press{Key: KeyDown}, nil
	case "[C", "OC":
		return Press{Key: KeyRight}, nil
	case "[D", "OD":
		return Press{Key: KeyLeft}, nil
	}
	if strings.HasPrefix(text, mouseStart) {
		return readMouse(text), nil
	}
	return readPlace(text), nil
}

// Listen calls press for every key, until the returned function is called. That also
// gives the terminal back as it was. Ctrl+C still sends its signal. Ctrl+Z does nothing:
// it would stop us at once, without a chance to give the terminal back. Whoever turns
// the mouse on has to turn it off before stop. Without a terminal nothing happens.
func Listen(in io.Reader, press func(Press)) (stop func() error, err error) {
	terminal, isFile := in.(*os.File)
	if !isFile || !IsTerminal(in) {
		return func() error { return nil }, nil
	}
	restore := KeepSettings(in)
	// A read ends after a tenth of a second without a key. So nobody has to interrupt it.
	if _, err := stty(terminal, "-icanon", "-echo", "susp", "undef", "min", "0", "time", "1"); err != nil {
		return nil, errors.Join(err, restore())
	}
	quit, done := make(chan struct{}), make(chan struct{})
	watch := &mouseWatch{Reader: terminal}
	go func() {
		defer close(done)
		listen(watch, press, quit)
	}()
	return func() error {
		close(quit)
		<-done
		if watch.isUsed {
			return errors.Join(discardKeys(terminal), restore())
		}
		return restore()
	}, nil
}

func listen(terminal io.Reader, press func(Press), quit <-chan struct{}) {
	buffer := make([]byte, 256)
	var typed []byte
	var button button
	for {
		select {
		case <-quit:
			return
		default:
		}
		began := time.Now()
		count, err := terminal.Read(buffer)
		// The keys are only a help while something else runs, so an error is not worth
		// stopping that. A closed terminal answers at once, again and again.
		if err != nil && time.Since(began) < 50*time.Millisecond {
			time.Sleep(100 * time.Millisecond)
		}
		typed = append(typed, buffer[:count]...)
		rest := 0
		if count > 0 { // more can be on its way
			rest = unfinished(typed)
		}
		for _, key := range keysIn(typed[:len(typed)-rest]) {
			press(button.follow(key))
		}
		typed = typed[len(typed)-rest:]
	}
}

var startOfKey = regexp.MustCompile("\x1b(\\[<?[0-9:;]*|O)?$")

// unfinished returns how many bytes at the end can be the start of a longer key. Over a
// slow connection the bytes of one key can come one after the other. When nothing
// follows, it was the Esc key.
func unfinished(typed []byte) int { return len(startOfKey.Find(typed)) }

// keysIn returns the keys in what a terminal sent at once.
func keysIn(typed []byte) []Press {
	var pressed []Press
	keys := bufio.NewReader(bytes.NewReader(typed))
	for {
		if _, err := keys.Peek(1); err != nil {
			return pressed
		}
		key, err := readKey(keys)
		if err != nil {
			return pressed
		}
		pressed = append(pressed, key)
	}
}
