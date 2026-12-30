package menu

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/anefo/runner/internal/style"
)

//go:embed logo.txt
var logo string

// Logo returns the lines of the logo without colors.
func Logo() []string { return strings.Split(strings.TrimSuffix(logo, "\n"), "\n") }

// logoColors has one color for each line of the logo, like a clear sky.
var logoColors = []style.Color{27, 27, 27, 33, 33, 39, 39, 45, 81, 81}

// PrintLogo greets a person at a terminal, and returns how many lines it wrote. Programs
// and narrow windows do not get it.
func PrintLogo(in io.Reader, out io.Writer) (rows int, err error) {
	display, isFile := out.(*os.File)
	if !isFile || !CanAsk(in, out) {
		return 0, nil
	}
	_, columns, err := sizeOf(display)
	if err != nil {
		return 0, err
	}
	drawn := drawLogo(columns)
	if _, err := io.WriteString(out, drawn); err != nil {
		return 0, fmt.Errorf("show the logo: %w", err)
	}
	return strings.Count(drawn, "\n"), nil
}

// drawLogo returns nothing when the logo is too wide. The size can be 0, see sizeOf.
func drawLogo(columns int) string {
	var drawn strings.Builder
	drawn.WriteByte('\n')
	for i, line := range Logo() {
		if columns > 0 && utf8.RuneCountInString(line) > columns {
			return ""
		}
		drawn.WriteString(logoColors[i].Paint(line) + "\n")
	}
	drawn.WriteByte('\n')
	return drawn.String()
}
