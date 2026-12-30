package live

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anefo/runner/internal/style"
)

const (
	mostInside = 10 // an app can have a hundred libraries, and the slow ones matter
	nameWidth  = 34
)

// inside is what a part was busy with. A build tool works on several things at once, but
// names one after the other. The time until the next name counts for the last one, so all
// times together are the time of the part.
type inside struct {
	all     []item
	current int // valid only while it is running
	since   time.Time
	running bool
}

type item struct {
	name string
	took time.Duration
}

func (in *inside) begin(name string, now time.Time) {
	in.pause(now)
	in.current = slices.IndexFunc(in.all, func(one item) bool { return one.name == name })
	if in.current < 0 {
		in.current = len(in.all)
		in.all = append(in.all, item{name: name})
	}
	in.since, in.running = now, true
}

func (in *inside) pause(now time.Time) {
	if in.running {
		in.all[in.current].took += now.Sub(in.since)
	}
	in.running = false
}

// slowest returns the items by their time, with the longest first, and the name of the
// current one.
func (in *inside) slowest(now time.Time) (items []item, current string) {
	items = slices.Clone(in.all)
	if in.running {
		items[in.current].took += now.Sub(in.since)
		current = items[in.current].name
	}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(b.took, a.took) })
	return items, current
}

// insideLines shows the slowest things of a part, in not more lines than there is room
// for. It always shows at least one.
func (v *View) insideLines(one part, room int) []string {
	items, current := one.inside.slowest(v.now())
	if len(items) == 0 {
		return nil
	}
	shown := max(1, min(room, mostInside))
	if len(items) > shown {
		shown = max(1, shown-1) // the last line is for the others
	}
	shown = min(shown, len(items))
	longest := items[0].took

	var lines []string
	for i, item := range items[:shown] {
		paint := plain
		if item.name == current {
			paint = style.Blue.Paint
		}
		color := style.Grey
		if i == 0 {
			color = style.Blue
		}
		lines = append(lines, v.insideLine(item, longest, paint, color))
	}
	if others := items[shown:]; len(others) > 0 && room > 1 {
		var took time.Duration
		for _, other := range others {
			took += other.took
		}
		lines = append(lines, v.line(fmt.Sprintf("    and %d others", len(others)), Duration(took), style.Grey.Paint, style.Grey.Paint))
	}
	return lines
}

// insideLine is a name, a bar and a time. A narrow window gets no bar.
func (v *View) insideLine(one item, longest time.Duration, paintName painter, color style.Color) string {
	const indent, timeWidth = 4, 8
	room := v.width() - indent - nameWidth - timeWidth
	if room < 10 {
		return v.line(strings.Repeat(" ", indent)+one.name, Duration(one.took), paintName, style.Grey.Paint)
	}
	bar := 1
	if longest > 0 {
		bar = max(1, int(int64(room)*int64(one.took)/int64(longest)))
	}
	name := cut(one.name, nameWidth-1)
	name += strings.Repeat(" ", nameWidth-utf8.RuneCountInString(name))
	took := Duration(one.took)
	return strings.Repeat(" ", indent) + paintName(name) + color.Paint(strings.Repeat("━", bar)) +
		strings.Repeat(" ", room-bar+timeWidth-len(took)) + style.Grey.Paint(took)
}

// Look opens the next part when step is 1, or the one before it when step is -1. The first
// step opens the part that is busy, or was the last. A log on the screen moves by a line.
func (v *View) Look(step int) error {
	return v.change(func() {
		if !v.scroll(step) {
			v.look(step)
		}
	})
}

func (v *View) look(step int) {
	if v.open == nobody {
		for i, one := range v.parts {
			if len(one.inside.all) > 0 && (v.open == nobody || one.state != waiting) {
				v.open = i
			}
		}
		return
	}
	for i := v.open + step; i >= 0 && i < len(v.parts); i += step {
		if len(v.parts[i].inside.all) > 0 { // one that has not begun is empty
			v.open = i
			return
		}
	}
}

// Choose opens a part or closes it. When the build is over, the person is done. A log on
// the screen moves by a page.
func (v *View) Choose() error {
	return v.change(func() {
		switch {
		case v.scroll(v.logRows()):
		case v.end != nil:
			v.leave()
		case v.open != nobody:
			v.open = nobody
		default:
			v.look(1)
		}
	})
}

// Back closes the log, or the part that is open. When there is neither and the build is
// over, the person is done.
func (v *View) Back() error {
	return v.change(func() {
		switch {
		case v.log != nil:
			v.closeLog()
		case v.open != nobody:
			v.open = nobody
		case v.end != nil:
			v.leave()
		}
	})
}

func (v *View) leave() {
	select {
	case <-v.finished: // a second key can come before we have ended
	default:
		close(v.finished)
	}
}
