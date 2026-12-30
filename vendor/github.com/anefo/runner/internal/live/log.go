package live

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/anefo/runner/internal/build"
	"github.com/anefo/runner/internal/style"
)

// Another screen, as less and vim use it. What was on the first one comes back after it.
const (
	otherScreen = "\x1b[?1049h"
	firstScreen = "\x1b[?1049l"
)

const (
	mostRead  = 4 << 20 // a log can have hundreds of megabytes, and the end matters
	mostLines = 100_000
)

// logFile is the end of a log, which can still grow.
type logFile struct {
	path  string
	file  *os.File
	lines []string
	rest  []byte // the start of a line that is not complete yet
	isCut bool   // the first line is not the first of the file
}

func openLogFile(path string) (*logFile, error) {
	file, err := os.Open(path) //nolint:gosec // our own log
	if err != nil {
		return nil, fmt.Errorf("open the log: %w", err)
	}
	log := &logFile{path: path, file: file}
	size, err := file.Seek(0, io.SeekEnd)
	if err == nil {
		log.isCut = size > mostRead
		_, err = file.Seek(max(0, size-mostRead), io.SeekStart)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read the log: %w", err), file.Close())
	}
	if err := log.read(); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if log.isCut && len(log.lines) > 0 {
		log.lines = log.lines[1:] // it starts in the middle
	}
	return log, nil
}

// read adds what is new in the file.
func (l *logFile) read() error {
	added, err := io.ReadAll(io.LimitReader(l.file, mostRead))
	if err != nil {
		return fmt.Errorf("read the log: %w", err)
	}
	l.rest = append(l.rest, added...)
	end := bytes.LastIndexByte(l.rest, '\n')
	if end < 0 {
		return nil
	}
	l.lines = append(l.lines, strings.Split(string(l.rest[:end]), "\n")...)
	l.rest = bytes.Clone(l.rest[end+1:])
	return nil
}

// count includes a last line that is not complete. A program can stop without a line
// break, and then that line can be the one that says why.
func (l *logFile) count() int {
	if len(l.rest) > 0 {
		return len(l.lines) + 1
	}
	return len(l.lines)
}

func (l *logFile) line(index int) string {
	if index == len(l.lines) {
		return string(l.rest)
	}
	return l.lines[index]
}

// drop removes the oldest lines when there are too many, and returns how many.
func (l *logFile) drop() int {
	count := max(0, len(l.lines)-mostLines)
	if count > 0 {
		l.lines = append([]string(nil), l.lines[count:]...)
		l.isCut = true
	}
	return count
}

// logView is the log of a part, in place of everything else.
type logView struct {
	part    int
	log     *logFile // nil when there is none
	problem string   // why there is none
	top     int      // the first line on the screen
	follows bool     // the last line stays on the screen while the log grows
}

// Log shows the log of the part that is open, or of the one that is busy. When a log is
// there already, it goes away.
func (v *View) Log() error {
	return v.change(func() {
		if v.log != nil {
			v.closeLog()
			return
		}
		v.openLog()
	})
}

func (v *View) openLog() {
	v.log = &logView{part: v.logPart(), follows: true}
	v.write(otherScreen + wheelIsArrows)
}

// logPart chooses the part whose log helps most.
func (v *View) logPart() int {
	if v.open != nobody && v.parts[v.open].log != "" {
		return v.open
	}
	best := nobody
	for i, one := range v.parts {
		if one.log == "" {
			continue
		}
		if best == nobody || one.state == running || one.state == failed || v.parts[best].state == worked {
			best = i
		}
	}
	return best
}

func (v *View) closeLog() {
	if v.log.log != nil {
		_ = v.log.log.file.Close() // we only read it
	}
	v.log, v.skyShown = nil, ""
	v.write(firstScreen)
	for _, note := range v.notes {
		v.writeNote(note)
	}
	v.notes = nil
}

// refresh reads what is new. A part can go on with another log, such as iOS after its
// pods.
func (v *View) refresh() {
	view := v.log
	if view.part == nobody {
		view.part = v.logPart()
	}
	if view.part == nobody {
		view.problem = "There is no log yet"
		return
	}
	path := v.parts[view.part].log
	if view.log != nil && view.log.path != path {
		_ = view.log.file.Close() // we only read it
		view.log, view.top, view.follows = nil, 0, true
	}
	var err error
	if view.log == nil {
		view.log, err = openLogFile(path)
	} else {
		err = view.log.read()
	}
	view.problem = ""
	if err != nil { // a problem here must not stop the build
		view.problem = err.Error()
		return
	}
	view.top = max(0, view.top-view.log.drop())
}

// drawLog fills the whole window.
func (v *View) drawLog() {
	v.refresh()
	view := v.log
	rows := v.logRows()
	count := 0
	if view.log != nil {
		count = view.log.count()
	}
	last := max(0, count-rows)
	if view.follows || view.top >= last {
		view.top, view.follows = last, true
	}
	var screen strings.Builder
	screen.WriteString("\x1b[H")
	for i := range rows {
		text, paint := "", plain
		switch {
		case view.problem != "" && i == 0:
			text, paint = view.problem, style.Grey.Paint
		case view.problem == "" && view.top+i < count:
			text = clean(view.log.line(view.top + i))
			if build.IsError(text) {
				paint = style.Red.Paint
			} else if build.IsWarning(text) {
				paint = style.Yellow.Paint
			}
		}
		screen.WriteString("\x1b[K" + paint(cut(text, v.columns)) + "\n")
	}
	screen.WriteString("\x1b[K\n\x1b[K" + v.logStatus())
	v.write(screen.String())
}

// logRows is how many lines of a log fit. An empty line and the status are below them.
func (v *View) logRows() int {
	rows := v.rows
	if rows == 0 {
		rows = 24
	}
	return max(1, rows-2)
}

// logStatus says which keys there are, and how the build is going.
func (v *View) logStatus() string {
	status, paint := "", style.Grey.Paint
	if v.log.log != nil {
		status = filepath.Base(v.log.log.path)
	}
	if v.end != nil {
		status, paint = v.ending()
	}
	width := v.columns
	if width == 0 {
		width = 80
	}
	return v.fit(width, "↑ ↓ Scroll   Space Page   Esc Back", status, style.Grey.Paint, paint)
}

// scroll moves by this many lines, and returns false when no log is on the screen.
func (v *View) scroll(lines int) bool {
	if v.log == nil {
		return false
	}
	v.log.follows = false // drawing turns it on again at the end
	v.log.top = max(0, v.log.top+lines)
	return true
}

// Page moves a log by a whole window. It does nothing without a log.
func (v *View) Page(step int) error {
	return v.change(func() { v.scroll(step * v.logRows()) })
}
