// Package live shows a person at a terminal what a build is doing.
package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anefo/runner/internal/build"
	"github.com/anefo/runner/internal/process"
	"github.com/anefo/runner/internal/sky"
	"github.com/anefo/runner/internal/style"
)

const (
	redrawEvery = 100 * time.Millisecond
	widest      = 64 // on a wide screen, the times would be far away from the names
)

// A line that wraps would take two rows, and moving up by line count would then miss one.
const (
	begin  = "\x1b[?7l\x1b[?25l" // no wrapping, hide the cursor
	end    = "\x1b[?7h\x1b[?25h"
	wrap   = "\x1b[?7h"
	noWrap = "\x1b[?7l"

	// Terminals that know these show everything between them at once, others ignore them.
	startFrame = "\x1b[?2026h"
	endFrame   = "\x1b[?2026l"
)

// Part is one line on the screen.
type Part struct {
	ID   string // as the build names it
	Name string // as people name it
	// LastTime is how long it took in an earlier build, or 0.
	LastTime time.Duration
}

// Screen is what the person sees, and how large the terminal is.
type Screen struct {
	Title string // while it builds
	Ready string // the title when all worked
	Parts []Part // in the order in which they run
	// Above is how many lines above the cursor the sky may replace, such as the logo.
	Above int
	// Size returns the size of the terminal in characters, or 0 when it does not know.
	Size func() (rows, columns int, err error)
}

type state int

const (
	waiting state = iota
	running
	worked
	failed
	stopped
)

type part struct {
	Part
	state   state
	started time.Time     // when it began the last time
	took    time.Duration // before that
	doing   string
	log     string
	inside  inside
}

// View draws the parts of a build again and again, until Close. It is a build.Reporter.
type View struct {
	out io.Writer
	now func() time.Time

	mutex     sync.Mutex // the build, its programs and the clock all change the screen
	screen    Screen
	parts     []part
	started   time.Time
	drawn     []int // how long the lines are that are on the screen
	onLine    []int // the part on each of them, or otherLine or keysLine
	frame     int
	rows      int // the size of the terminal, or 0
	columns   int
	resized   chan os.Signal
	open      int // the part that the person looks into, or nobody
	end       *ending
	log       *logView  // nil when no log is on the screen
	sky       *sky.Sky  // nil when this build has none
	clear     float64   // how much of it is free
	skyAt     time.Time // when that was
	skyShown  string    // the picture that is on the screen, or empty
	notes     []string  // that came while a log was on the screen
	usesMouse bool
	hasMouse  bool   // the terminal tells us about it
	clicked   *click // that waits for the place of the cursor
	err       error  // the first one, after which nothing is written

	quit     chan struct{}
	done     chan struct{}
	finished chan struct{} // closed when the person has seen the end
}

// nobody is no part.
const nobody = -1

// ending is how the build ended.
type ending struct {
	at     time.Time
	result error
}

var _ build.Reporter = (*View)(nil)

// Start begins to draw.
func Start(out io.Writer, screen Screen) *View {
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	view := newView(out, screen, time.Now, resized)
	view.quit, view.done = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(view.done)
		clock := time.NewTicker(redrawEvery)
		defer clock.Stop()
		for {
			select {
			case <-clock.C:
				if err := view.change(func() { view.frame++ }); err != nil {
					return // the build hears about it at its next call
				}
			case <-view.quit:
				return
			}
		}
	}()
	return view
}

func newView(out io.Writer, screen Screen, now func() time.Time, resized chan os.Signal) *View {
	view := &View{out: out, now: now, screen: screen, started: now(), resized: resized, open: nobody, skyAt: now(), finished: make(chan struct{})}
	view.readSize()
	for _, one := range screen.Parts {
		view.parts = append(view.parts, part{Part: one})
	}
	view.write(begin)
	view.openSky()
	view.draw()
	return view
}

// change changes something and draws the result. It returns the first error of all.
func (v *View) change(what func()) error {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	what()
	v.draw()
	return v.err
}

// Begin shows the work below its part. A part that was busy waits again.
func (v *View) Begin(work build.Work) error {
	return v.change(func() {
		one := v.find(work.Part)
		if one == nil {
			return
		}
		for i := range v.parts {
			if other := &v.parts[i]; other != one && other.state == running {
				other.state, other.took = waiting, v.taken(other)
				other.inside.pause(v.now())
			}
		}
		if one.state != running {
			one.state, one.started = running, v.now()
		}
		one.doing = work.Message
		if work.Log != "" { // a check has none, and the log before it still helps
			one.log = work.Log
		}
		what, _, _ := strings.Cut(work.Message, ". ") // the rest is advice
		one.inside.begin(what, v.now())
	})
}

// Doing replaces the work with a name. The clock draws it, because a build tool can
// name hundreds of things in a second.
func (v *View) Doing(name string) {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	for i := range v.parts {
		if v.parts[i].state == running && v.parts[i].doing != name {
			v.parts[i].doing = name
			v.parts[i].inside.begin(name, v.now())
		}
	}
}

// End shows whether the part worked.
func (v *View) End(id string, isWorking bool) error {
	return v.change(func() {
		if one := v.find(id); one != nil {
			v.finish(one, isWorking)
		}
	})
}

func (v *View) finish(one *part, isWorking bool) {
	one.took = v.taken(one)
	one.inside.pause(v.now())
	one.state = failed
	if isWorking {
		one.state = worked
	}
}

// taken is how long the part was busy until now.
func (v *View) taken(one *part) time.Duration {
	if one.state != running {
		return one.took
	}
	return one.took + v.now().Sub(one.started)
}

// Note writes the message above the parts, where it stays.
func (v *View) Note(message string) error {
	v.mutex.Lock()
	defer v.mutex.Unlock()
	if v.log != nil {
		v.notes = append(v.notes, message)
		return v.err
	}
	v.writeNote(message)
	v.draw()
	return v.err
}

func (v *View) writeNote(message string) {
	v.skyShown = ""
	v.write(v.up() + "\x1b[J" + wrap + message + "\n" + noWrap)
	v.drawn = nil
}

// Stay shows how the build ended, until the person is done with looking or the context
// ends.
func (v *View) Stay(ctx context.Context, result error) error {
	select {
	case <-ctx.Done(): // the person stopped the build
		return nil
	default:
	}
	err := v.change(func() { v.finishAll(result) })
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-v.finished:
	case <-v.done: // the terminal is gone, so no key can come any more
		v.mutex.Lock()
		defer v.mutex.Unlock()
		return v.err
	}
	return nil
}

// Close draws the end of the build and gives the terminal back. The error is how the
// build ended.
func (v *View) Close(result error) error {
	if v.quit != nil {
		close(v.quit)
		<-v.done
		signal.Stop(v.resized)
	}
	v.mutex.Lock()
	defer v.mutex.Unlock()
	v.finishAll(result)
	if v.log != nil {
		v.closeLog()
	}
	v.usesMouse = false
	v.setMouse()
	// Nothing is drawn after this, so the paths of the logs can take several rows.
	up := v.up() // it may read the size, which the lines need
	v.write(up + "\x1b[J" + end + strings.Join(v.last(), "\n") + "\n\n")
	v.drawn = nil
	return v.err
}

func (v *View) finishAll(result error) {
	if v.end != nil {
		return
	}
	for i := range v.parts {
		if v.parts[i].state == running {
			v.finish(&v.parts[i], false)
			if errors.Is(result, process.ErrStopped) {
				v.parts[i].state = stopped
			}
		}
	}
	v.end = &ending{at: v.now(), result: result}
}

func (v *View) find(id string) *part {
	index := slices.IndexFunc(v.parts, func(one part) bool { return one.ID == id })
	if index < 0 {
		return nil
	}
	return &v.parts[index]
}

// draw replaces the lines on the screen, in one write so it does not flicker.
func (v *View) draw() {
	v.setMouse()
	if v.log != nil {
		v.followWindow()
		v.drawLog()
		return
	}
	up := v.up() // it may read the size, which the lines need
	lines, onLine := v.lines()
	if v.rows > 1 && len(lines) >= v.rows {
		first := len(lines) - v.rows + 1 // what scrolls away cannot be replaced
		lines, onLine = lines[first:], onLine[first:]
	}
	picture := v.drawSky(len(lines))
	// Each line is cleared before it is written. After it, the cursor can still be on the
	// last letter, when that is at the edge of the window.
	const clearLine = "\x1b[K"
	v.write(startFrame + up + picture + clearLine + strings.Join(lines, "\n"+clearLine) + "\n\x1b[J" + endFrame)
	v.drawn, v.onLine = nil, nil
	if picture != "" {
		for range sky.Rows {
			v.drawn, v.onLine = append(v.drawn, sky.Columns), append(v.onLine, otherLine)
		}
		v.drawn, v.onLine = append(v.drawn, 0), append(v.onLine, otherLine)
	}
	v.onLine = append(v.onLine, onLine...)
	for _, line := range lines {
		length := utf8.RuneCountInString(style.Plain(line))
		if v.columns > 0 {
			length = min(length, v.columns) // the terminal cuts off the rest
		}
		v.drawn = append(v.drawn, length)
	}
}

// up moves to the first line that is on the screen. When the window became narrower,
// the terminal has broken long lines into several rows. When it became lower, the first
// lines are out of reach.
func (v *View) up() string {
	v.followWindow()
	count := len(v.drawn)
	for _, length := range v.drawn {
		if v.columns > 0 && length > v.columns {
			count += (length - 1) / v.columns
		}
	}
	if v.rows > 0 {
		count = min(count, v.rows-1)
	}
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("\x1b[%dA", count)
}

// followWindow reads the size again when it has changed.
func (v *View) followWindow() {
	select {
	case <-v.resized:
		v.readSize()
	default:
	}
}

func (v *View) readSize() {
	// A build must not fail because of this. Without the size, the old one is still good.
	if rows, columns, err := v.screen.Size(); err == nil {
		v.rows, v.columns, v.skyShown = rows, columns, ""
	}
}

func (v *View) write(text string) {
	if v.err != nil {
		return
	}
	if _, err := io.WriteString(v.out, text); err != nil {
		v.err = fmt.Errorf("show the build: %w", err)
	}
}

// lines returns what is on the screen while the person can press keys, and what each line
// belongs to, see View.onLine.
func (v *View) lines() (lines []string, onLine []int) {
	var reason []string
	if v.end != nil && v.end.result != nil {
		reason = append([]string{""}, strings.Split(v.end.result.Error(), "\n")...)
	}
	add := func(what int, added ...string) {
		lines = append(lines, added...)
		for range added {
			onLine = append(onLine, what)
		}
	}
	const around = 2 + 2 // the title and the keys, each with an empty line
	room := 24
	if v.rows > 0 {
		room = v.rows - 1 // the cursor is below the last line
	}
	room -= around + len(v.parts)

	add(otherLine, v.title(), "")
	for i, one := range v.parts {
		add(i, v.partLine(one))
		switch {
		case i == v.open:
			inside := v.insideLines(one, room)
			room -= len(inside)
			add(i, inside...)
		case one.state == running:
			room--
			add(i, v.line("  "+one.doing, "", style.Grey.Paint, plain))
		}
	}
	if room > 1 {
		for _, line := range reason[:min(len(reason), room)] {
			add(otherLine, cut(clean(line), v.columns))
		}
	}
	if v.rows > 0 && len(lines)+2 >= v.rows {
		return lines, onLine // the build matters more than the keys
	}
	add(otherLine, "")
	add(keysLine, v.line(v.keys(), "", style.Grey.Paint, plain))
	return lines, onLine
}

// last returns the lines that stay on the screen after we have ended.
func (v *View) last() []string {
	lines := append(v.lastSky(), v.title(), "")
	for i, one := range v.parts {
		lines = append(lines, v.partLine(one))
		if i == v.open {
			lines = append(lines, v.insideLines(one, mostInside)...)
		}
		if one.state == failed && one.log != "" {
			lines = append(lines, style.Grey.Paint("  log: "+one.log))
		}
	}
	return lines
}

func (v *View) title() string {
	if v.end == nil {
		return v.line(v.screen.Title, clock(v.now().Sub(v.started)), plain, plain)
	}
	title, paint := v.ending()
	return v.line(title, Duration(v.end.at.Sub(v.started)), paint, style.Grey.Paint)
}

// ending says how the build ended.
func (v *View) ending() (title string, paint painter) {
	switch {
	case errors.Is(v.end.result, process.ErrStopped):
		return "Stopped", style.Yellow.Paint
	case v.end.result != nil:
		var names []string
		for _, one := range v.parts {
			if one.state == failed {
				names = append(names, one.Name)
			}
		}
		if len(names) > 0 {
			return strings.Join(names, " and ") + " failed", style.Red.Paint
		}
		return "Nothing was built", style.Red.Paint
	}
	return v.screen.Ready, style.Green.Paint
}

func (v *View) partLine(one part) string {
	const spinner = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"
	mark, took := " ", Duration(one.took)
	paintMark, paintName := plain, plain
	switch one.state {
	case waiting:
		took, paintName = v.lastTime(one, ""), style.Grey.Paint
	case running:
		mark, took = string([]rune(spinner)[v.frame%utf8.RuneCountInString(spinner)]), v.lastTime(one, clock(v.taken(&one)))
		paintMark, paintName = style.Blue.Paint, style.Blue.Paint
	case worked:
		mark, paintMark = "✓", style.Green.Paint
	case failed:
		mark, paintMark, paintName = "✗", style.Red.Paint, style.Red.Paint
	case stopped:
		mark, paintMark = "-", style.Yellow.Paint
	}
	return paintMark(mark) + " " + v.fit(v.width()-2, one.Name, took, paintName, style.Grey.Paint)
}

// lastTime puts how long the part took in an earlier build before the time it has now. It
// goes away with the end of the build, and in a window that is too narrow.
func (v *View) lastTime(one part, now string) string {
	if one.LastTime == 0 || v.end != nil {
		return now
	}
	both := "last time " + Duration(one.LastTime)
	if now != "" {
		both += fmt.Sprintf("%8s", now)
	}
	const around = 2 + 3 // the mark, and some space
	if around+utf8.RuneCountInString(one.Name)+len(both) > v.width() {
		return now
	}
	return both
}

type painter func(string) string

func plain(text string) string { return text }

func (v *View) line(left, right string, paintLeft, paintRight painter) string {
	return v.fit(v.width(), left, right, paintLeft, paintRight)
}

// fit puts one text at the start of a line and one at its end. The first is cut when
// there is not enough room for both.
func (v *View) fit(width int, left, right string, paintLeft, paintRight painter) string {
	room := width - utf8.RuneCountInString(right)
	if right != "" {
		room-- // a space between them
	}
	left = cut(left, max(1, room))
	if right == "" {
		return paintLeft(left)
	}
	space := strings.Repeat(" ", max(1, width-utf8.RuneCountInString(left+right)))
	return paintLeft(left) + space + paintRight(right)
}

// A line of a log can have codes that color it, move the cursor, or set the title.
var codes = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)?")

// clean returns a line that takes exactly one row. Everything here moves up by line
// count, so no text may move the cursor by itself.
func clean(line string) string {
	line = strings.ReplaceAll(codes.ReplaceAllString(line, ""), "\t", "    ")
	return strings.Map(func(letter rune) rune {
		if unicode.IsControl(letter) {
			return -1
		}
		return letter
	}, line)
}

// cut shortens a text that has more letters than there is room for. No room means that
// nobody knows how much there is.
func cut(text string, room int) string {
	if letters := []rune(text); room > 0 && len(letters) > room {
		return string(letters[:room-1]) + "…"
	}
	return text
}

func (v *View) width() int {
	if v.columns == 0 {
		return widest
	}
	return min(widest, v.columns)
}

// clock is a time that still runs, like 1:04.
func clock(passed time.Duration) string {
	seconds := int(passed.Seconds())
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

// Duration is a time that is over, like 1m 04s.
func Duration(took time.Duration) string {
	seconds := int(took.Round(time.Second).Seconds())
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	return fmt.Sprintf("%dm %02ds", seconds/60, seconds%60)
}
