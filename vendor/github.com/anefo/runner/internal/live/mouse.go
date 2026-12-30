package live

import (
	"strings"
	"unicode/utf8"

	"github.com/anefo/runner/internal/menu"
)

// While a log is on the screen, the terminal keeps the mouse, so its text can be selected.
// On that other screen, terminals can turn the wheel into arrow keys. We do not turn this
// off again: many have it on from the start, and it means nothing on the first screen.
const wheelIsArrows = "\x1b[?1007h"

// The keys below the parts.
const (
	betweenKeys = "   "
	lookKey     = "↑ ↓ Look inside"
	logKey      = "l Log"
	stopKey     = "Ctrl+C Stop" // a click cannot stop a build, that would happen by accident
	finishKey   = "Enter Finish"
)

// The lines that do not belong to a part.
const (
	otherLine = -1
	keysLine  = -2
)

// click waits for the terminal to say where the cursor is.
type click struct {
	row, column int
	lines       []int // what was on the screen, see View.onLine
}

// UseMouse says whether someone reads what the mouse does.
func (v *View) UseMouse(isUsed bool) error {
	return v.change(func() { v.usesMouse = isUsed })
}

// setMouse turns the mouse on or off. After a failure the terminal gets it back, so the
// reason can be selected and copied.
func (v *View) setMouse() {
	wanted := v.usesMouse && v.log == nil && (v.end == nil || v.end.result == nil)
	switch {
	case wanted && !v.hasMouse:
		v.write(menu.MouseOn)
	case !wanted && v.hasMouse:
		v.write(menu.MouseOff)
	}
	v.hasMouse = wanted
}

// Click remembers a click, and asks where the cursor is. The answer comes to Place.
func (v *View) Click(row, column int) error {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	if v.hasMouse {
		v.clicked = &click{row, column, v.onLine}
		v.write(menu.AskPlace)
	}
	return v.err
}

// Place says in which row the cursor is, and then we know what was clicked.
func (v *View) Place(row int) error {
	return v.change(func() {
		if v.clicked == nil || v.log != nil {
			return
		}
		one := *v.clicked
		v.clicked = nil
		line := one.row - row + len(one.lines) // the cursor is below the last line
		if line < 0 || line >= len(one.lines) {
			return
		}
		switch what := one.lines[line]; {
		case what == keysLine:
			v.clickKey(one.column)
		case what == otherLine:
		case what == v.open:
			v.open = nobody
		case len(v.parts[what].inside.all) > 0: // one that has not begun is empty
			v.open = what
		}
	})
}

func (v *View) clickKey(column int) {
	start := 1
	for key := range strings.SplitSeq(v.keys(), betweenKeys) {
		length := utf8.RuneCountInString(key)
		if column >= start && column < start+length {
			switch key {
			case lookKey:
				v.look(1)
			case logKey:
				v.openLog()
			case finishKey:
				v.leave()
			}
			return
		}
		start += length + len(betweenKeys)
	}
}

// keys says which keys there are.
func (v *View) keys() string {
	last := stopKey
	if v.end != nil {
		last = finishKey
	}
	return strings.Join([]string{lookKey, logKey, last}, betweenKeys)
}
