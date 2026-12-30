// Package style colors text for a terminal.
package style

import (
	"fmt"
	"os"
	"regexp"
)

// Color is a number in the list of 256 colors that terminals share.
type Color int

// The colors we use, and what they mean.
const (
	Blue   Color = 33  // what matters most
	Green  Color = 114 // it worked
	Yellow Color = 221 // needs attention
	Red    Color = 203 // it failed
	Grey   Color = 245 // less important
)

// Paint returns the text in this color, or as it is when the person turned colors off.
func (c Color) Paint(text string) string {
	if os.Getenv("NO_COLOR") != "" {
		return text
	}
	return fmt.Sprintf("\x1b[38;5;%dm%s\x1b[0m", c, text)
}

var paint = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Plain returns the text without its colors.
func Plain(text string) string { return paint.ReplaceAllString(text, "") }
