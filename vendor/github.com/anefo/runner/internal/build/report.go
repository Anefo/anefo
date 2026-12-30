package build

import (
	"io"
	"regexp"
	"strings"
	"unicode"
)

// Packages is the part of a build that comes before the platforms.
const Packages = "packages"

// Reporter hears what a build does while it runs. An error stops the build.
type Reporter interface {
	// Begin says what starts now, in place of the work before it. A part, such as a
	// platform, can begin several times: iOS is checked before Android is built.
	Begin(work Work) error
	// Doing names what the current work is busy with, such as a library. It can come
	// from another goroutine than the other calls.
	Doing(name string)
	// End says that a part is over.
	End(part string, worked bool) error
	// Note is a message that does not belong to the current work.
	Note(message string) error
}

// Work is one piece of a part.
type Work struct {
	Part    string // Packages or a platform
	Message string
	Log     string // empty when it has no log
}

// Text is a Reporter that writes a line for each piece of work and each note.
type Text func(message string) error

// Begin writes what starts, and where its log is.
func (t Text) Begin(work Work) error {
	if work.Log == "" {
		return t(work.Message)
	}
	return t(work.Message + ", log: " + work.Log)
}

// Doing writes nothing, the log has it.
func (t Text) Doing(string) {}

// End writes nothing, the result has it.
func (t Text) End(string, bool) error { return nil }

// Note writes the message.
func (t Text) Note(message string) error { return t(message) }

// finder returns what a line of a log is about, or nothing.
type finder func(line string) string

const javaScript = "JavaScript" // both platforms bundle it in a step of their own

var (
	startedTask = regexp.MustCompile(`^> Task :(?:(.+):)?([^:\s]+)$`) // a task without work has a word after its name
	xcodeStep   = regexp.MustCompile(`^(\S+) .*\(in target '([^']+)' from project '`)
	podInstall  = regexp.MustCompile(`^Installing (\S+)`)
)

func inGradle(line string) string {
	match := startedTask.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	if strings.HasPrefix(match[2], "createBundle") {
		return javaScript
	}
	return match[1]
}

func inXcode(line string) string {
	match := xcodeStep.FindStringSubmatch(line)
	if match == nil {
		return ""
	}
	if match[1] == "PhaseScriptExecution" && strings.Contains(line, `Bundle\ React\ Native`) {
		return javaScript
	}
	return match[2]
}

func inPods(line string) string {
	if match := podInstall.FindStringSubmatch(line); match != nil {
		return match[1]
	}
	return ""
}

func inPackages(string) string { return "" } // package managers do not say it in a log

// watch tells the reporter what the lines are about. It gets complete lines.
type watch struct {
	find   finder
	report Reporter
}

var _ io.Writer = watch{}

func (w watch) Write(lines []byte) (int, error) {
	for line := range strings.Lines(string(lines)) {
		name := w.find(strings.TrimSpace(line))
		name = strings.Map(func(letter rune) rune {
			if unicode.IsControl(letter) { // it would change the screen
				return -1
			}
			return letter
		}, name)
		if name != "" {
			w.report.Doing(name)
		}
	}
	return len(lines), nil
}
