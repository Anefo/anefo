package menu

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/anefo/runner/internal/style"
)

// Table lets the person pick one row, and one or more of its columns.
type Table struct {
	Columns []string
	Rows    []Row
	// Problem says why these columns of a row cannot be used now, or returns nothing.
	// The person sees it while choosing, and cannot go on with it.
	Problem func(row int, columns []int) string
	// Start is what is chosen at first. Without columns, all of the row are.
	Start Picked
}

// Row is one line of a table.
type Row struct {
	Name string
	// Blocked has a reason for each column that this row never has, by its index.
	Blocked map[int]string
}

// Picked is the row and the columns that the person chose, by their index.
type Picked struct {
	Row     int
	Columns []int
}

// ChooseInTable shows the table and returns what the person picks. It returns
// ErrNotTerminal when nobody is there to answer, like in CI.
func ChooseInTable(in io.Reader, out io.Writer, table Table) (Picked, error) {
	return ask(in, out, func(keyboard io.Reader) (Picked, error) {
		display, _ := out.(*os.File) // ask has checked it
		rows, columns, err := sizeOf(display)
		if err != nil {
			return Picked{}, err
		}
		window := window{rows: cmp.Or(rows, 24), columns: cmp.Or(columns, 80)}
		return table.choose(keyboard, out, window)
	})
}

// window is the size of the terminal in characters.
type window struct{ rows, columns int }

// choose is ChooseInTable without the terminal, so tests can press the keys.
func (t Table) choose(in io.Reader, out io.Writer, window window) (Picked, error) {
	keys := bufio.NewReader(in)
	screen := &screen{out: out}
	screen.print(menuOpen)
	defer screen.print(menuClose)

	// The person can want both columns and pass a row that has only one. The next row
	// gets both again.
	row, wanted, isRefused := t.Start.Row, t.Start.Columns, false
	if len(wanted) == 0 {
		wanted = t.choices(Row{})[0]
	}
	for {
		picked := Picked{Row: row, Columns: t.pick(t.Rows[row], wanted)}
		problem := t.Problem(row, picked.Columns)
		lines, rows := t.draw(picked, problem, isRefused, window)
		screen.print("%s\n", strings.Join(lines, "\n"))
		if screen.err != nil {
			return Picked{}, fmt.Errorf("show table: %w", screen.err)
		}
		press, err := screen.readPress(keys)
		if err != nil {
			return Picked{}, err
		}
		if press.Key == KeyClick {
			line := len(lines) + press.Row
			switch {
			case line < 0 || line >= len(lines): // not on the table
			case rows[line] != noRow:
				row = rows[line]
				wanted = t.click(row, t.columnAt(press.Column), picked, wanted)
			case isOn(buildKey, lines[line], press.Column):
				press.Key = KeyEnter
			}
		}
		if press.Key == KeyCancel {
			return Picked{}, ErrCancelled
		}
		screen.eraseLines(len(lines))
		isRefused = false
		switch press.Key {
		case KeyUp:
			row = max(row-1, 0)
		case KeyDown:
			row = min(row+1, len(t.Rows)-1)
		case KeyLeft:
			wanted = t.next(t.Rows[row], wanted, -1)
		case KeyRight, KeySpace:
			wanted = t.next(t.Rows[row], wanted, 1)
		case KeyEnter:
			if len(picked.Columns) > 0 && problem == "" {
				return picked, screen.err
			}
			isRefused = true
		}
	}
}

// click returns what the person wants after a click on a row. A box in another row takes
// only that column, and one in the current row turns it on or off. At least one stays on.
func (t Table) click(row, column int, picked Picked, wanted []int) []int {
	if !slices.Contains(t.choices(t.Rows[row])[0], column) {
		return wanted // it is on the name, or the column is blocked
	}
	if row != picked.Row {
		return []int{column}
	}
	var clicked []int
	for i := range t.Columns {
		if slices.Contains(picked.Columns, i) != (i == column) {
			clicked = append(clicked, i)
		}
	}
	if len(clicked) == 0 {
		return wanted
	}
	return clicked
}

// columnAt returns which box is at a place in a line, or noColumn. The first place is 1.
func (t Table) columnAt(place int) int {
	start := len(mark) + t.nameWidth() + 1
	for i, column := range t.Columns {
		start += len(gap)
		width := max(len(emptyBox), utf8.RuneCountInString(column))
		if place >= start && place < start+width {
			return i
		}
		start += width
	}
	return noColumn
}

// choices returns what the person can pick in a row: all columns together, or each one
// alone. The first choice is empty when the row has no columns.
func (t Table) choices(row Row) [][]int {
	var free []int
	for i := range t.Columns {
		if _, isBlocked := row.Blocked[i]; !isBlocked {
			free = append(free, i)
		}
	}
	choices := [][]int{free}
	if len(free) > 1 {
		for _, column := range free {
			choices = append(choices, []int{column})
		}
	}
	return choices
}

// pick returns the wanted columns that the row has, or all it has when that is none.
func (t Table) pick(row Row, wanted []int) []int {
	all := t.choices(row)[0]
	var both []int
	for _, column := range all {
		if slices.Contains(wanted, column) {
			both = append(both, column)
		}
	}
	if len(both) == 0 {
		return all
	}
	return both
}

// next returns the choice after the current one, or before it when step is -1. A row
// with only one choice does not change what the person wants for the other rows.
func (t Table) next(row Row, wanted []int, step int) []int {
	choices := t.choices(row)
	if len(choices) == 1 {
		return wanted
	}
	current := t.pick(row, wanted)
	index := slices.IndexFunc(choices, func(choice []int) bool { return slices.Equal(choice, current) })
	return choices[(index+step+len(choices))%len(choices)]
}

const (
	mark     = "> "
	gap      = "     "
	emptyBox = "[ ]"
	buildKey = "Enter to build"
	noRow    = -1
	noColumn = -1
)

func (t Table) nameWidth() int {
	width := 10
	for _, row := range t.Rows {
		width = max(width, utf8.RuneCountInString(row.Name))
	}
	return width
}

// draw returns the lines of the whole table, with the hint below it, and which row is on
// each line.
func (t Table) draw(picked Picked, problem string, isRefused bool, window window) (lines []string, rows []int) {
	header := strings.Repeat(" ", len(mark)+t.nameWidth())
	for _, column := range t.Columns {
		header += gap + column
	}
	const top = 3 // the header, the line below it, and the cursor
	below := t.explain(picked, problem, isRefused, window.columns, window.rows-top-1)
	room := window.rows - top - len(below)
	step := 1
	if len(t.Rows)*2 <= room {
		step = 2 // an empty line between the rows
	}
	first, last := visible(len(t.Rows), picked.Row, max(1, room/step))

	lines, rows = []string{style.Grey.Paint(header), ""}, []int{noRow, noRow}
	for i := first; i < last; i++ {
		if step == 2 && i > first {
			lines, rows = append(lines, ""), append(rows, noRow)
		}
		lines, rows = append(lines, t.drawRow(i, picked)), append(rows, i)
	}
	for _, line := range below {
		lines, rows = append(lines, line), append(rows, noRow)
	}
	return lines, rows
}

func (t Table) drawRow(index int, picked Picked) string {
	row, isCurrent := t.Rows[index], index == picked.Row
	line := strings.Repeat(" ", len(mark)) + row.Name
	if isCurrent {
		line = style.Blue.Paint(mark + row.Name)
	}
	line += strings.Repeat(" ", t.nameWidth()-utf8.RuneCountInString(row.Name))
	for i, column := range t.Columns {
		box := style.Grey.Paint(emptyBox)
		if _, isBlocked := row.Blocked[i]; isBlocked {
			box = style.Grey.Paint(" - ")
		} else if isCurrent && slices.Contains(picked.Columns, i) {
			box = style.Blue.Paint("[x]")
		}
		line += gap + box + strings.Repeat(" ", max(0, utf8.RuneCountInString(column)-len(emptyBox)))
	}
	return line
}

// explain says what is wrong with the current row, and which keys there are. It returns
// not more lines than there is room for, unless the keys alone need more.
func (t Table) explain(picked Picked, problem string, isRefused bool, columns, room int) []string {
	color := style.Yellow
	if isRefused {
		color = style.Red
	}
	var notes []string
	blocked := t.Rows[picked.Row].Blocked
	for i := range t.Columns {
		if reason, isBlocked := blocked[i]; isBlocked {
			noteColor := style.Grey
			if len(picked.Columns) == 0 {
				noteColor = color // it is the reason why nothing can be built
			}
			notes = append(notes, paintAll(noteColor, wrap(reason, columns))...)
		}
	}
	if problem != "" {
		notes = append(notes, paintAll(color, wrap(problem, columns))...)
	}

	keys := append([]string{""}, paintAll(style.Grey, hint(columns))...)
	room = max(1, room-len(keys)-1) // with an empty line above the notes
	if hidden := len(notes) - room + 1; hidden > 1 {
		notes = append(notes[:room-1], color.Paint(fmt.Sprintf("and %d more lines", hidden)))
	}
	if len(notes) == 0 {
		return keys
	}
	return slices.Concat([]string{""}, notes, keys)
}

// hint keeps the last key in one piece, because a click on it builds.
func hint(columns int) []string {
	lines := wrap("Choose with the arrows or the mouse,", columns)
	last := len(lines) - 1
	if len(lines[last])+1+len(buildKey) > columns {
		return append(lines, buildKey)
	}
	lines[last] += " " + buildKey
	return lines
}

// visible returns which rows fit in the window, with the current one among them.
func visible(count, current, room int) (first, last int) {
	first = max(0, min(current-room/2, count-room))
	return first, min(count, first+room)
}

func paintAll(color style.Color, lines []string) []string {
	var painted []string
	for _, line := range lines {
		painted = append(painted, color.Paint(line))
	}
	return painted
}

// wrap breaks lines between words. The terminal would cut them off, see menuOpen.
func wrap(text string, columns int) []string {
	var lines []string
	for paragraph := range strings.SplitSeq(text, "\n") {
		line := ""
		for word := range strings.FieldsSeq(paragraph) {
			if line != "" && utf8.RuneCountInString(line+" "+word) > columns {
				lines = append(lines, line)
				line = ""
			}
			line = strings.TrimSpace(line + " " + word)
		}
		lines = append(lines, line)
	}
	return lines
}
