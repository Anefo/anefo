// Package redact hides the values of an env file in the logs of a build.
package redact

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
)

const hidden = "***"

const quotes = "\"'`"

// shortest is the shortest value we look for. Hiding every "1" or "no" would make a log
// unreadable, and nobody can keep a secret in it.
const shortest = 4

// plainWords are settings and no secrets. A log uses them too: hiding "error" would hide
// why a build failed, and we look for some of them ourselves to find the reason.
var plainWords = []string{
	"true", "false", "null", "none", "undefined", "auto", "default", "enabled", "disabled",
	"build", "task", "module", "failed", "failure", "exception", "error", "warn", "warning", "info", "debug", "trace", "verbose", "silent",
	"development", "staging", "production", "release", "test", "testing", "local", "localhost", "http", "https",
}

// react-native-config prints the whole file in this line on iOS, also the short values.
var printedFile = regexp.MustCompile(`read dotenv \{.*`)

// keyStart is where a key of the file begins, up to its value. dotenv also knows "KEY: value".
var keyStart = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?([\w.-]+)(?:[ \t]*=[ \t]*|:[ \t]+)`)

// secondWord comes after the first word of a value without quotes, such as "Task Manager".
// For the shell it is a command then, and the key gets no value. With any sign in it, such as
// > or = or ;, the key can get one, so only a plain word counts.
var secondWord = regexp.MustCompile(`^[ \t]+([\pL\pN][^\s=;&|<>\\]*)(?:\s|$)`)

// keepsKeys are the commands after which a key keeps its value, in bash or in sh.
var keepsKeys = []string{
	"export", "readonly", "declare", "typeset", "local", "eval", "exec", "set", "unset", "shift", "trap", "times",
	"source", "break", "continue", "return", "exit",
}

// hasNoValue reports whether the shell gives a key no value, by what comes after its first word.
func hasNoValue(after string) bool {
	match := secondWord.FindStringSubmatch(after)
	return match != nil && !slices.Contains(keepsKeys, match[1])
}

// How the shell reads a value: parts without a space between them, each with its own rules.
const (
	variable  = `\$(?:\{[^}]*\}|[A-Za-z_]\w*)`
	shellPart = `"((?:\\.|[^"\\])*)"|\$?'([^']*)'|\\\r?\n|\\(.)|(` + variable + `)|([^\s"'\\])`
)

var (
	// A value in quotes can have a comment after it, and more than one line, such as a private key.
	quoted = regexp.MustCompile("(?s)^(?:\"((?:\\\\.|[^\"\\\\])*)\"|'([^']*)'|`([^`]*)`)")
	// The shell ends a value at one of ; & | and other tools do not.
	wholeValue = regexp.MustCompile(`(?s)^(?:` + shellPart + `)+`)
	shellValue = regexp.MustCompile(`(?s)^(?:` + strings.Replace(shellPart, `([^\s`, `([^\s;&|`, 1) + `)+`)
	shellParts = regexp.MustCompile("(?s)" + shellPart)
	// In double quotes a backslash works only before these, and before the end of a line.
	inDoubleQuotes = regexp.MustCompile("\\\\(?:\r?\n|[\"$`\\\\])|" + variable)

	anyEscape         = regexp.MustCompile(`(?s)\\(.)`)
	escapedOrVariable = regexp.MustCompile(`\\\$|` + variable)

	anyComment    = regexp.MustCompile(`#`)
	spacedComment = regexp.MustCompile(`\s#`)
	// Line breaks that are written as text.
	lineBreaks = strings.NewReplacer(`\r\n`, "\n", `\n`, "\n", `\r`, "\n")
)

// withVariables is what the tools do that know variables, but no other rules of the shell.
func withVariables(value string, valueOf func(string) string) string {
	return escapedOrVariable.ReplaceAllStringFunc(value, func(found string) string {
		if found[0] == '$' {
			return os.Expand(found, valueOf)
		}
		return "$"
	})
}

func readAsShell(value string, valueOf func(string) string) string {
	var read strings.Builder
	for _, part := range shellParts.FindAllStringSubmatch(value, -1) {
		read.WriteString(inDoubleQuotes.ReplaceAllStringFunc(part[1], func(found string) string {
			if found[0] == '$' {
				return os.Expand(found, valueOf)
			}
			return strings.Trim(found[1:], "\r\n")
		}))
		read.WriteString(part[2] + part[3] + os.Expand(part[4], valueOf) + part[5])
	}
	return read.String()
}

// Values reads the values to hide from an env file. They stay in memory. A missing file
// has none. Known are texts that are no secret, such as the name of the environment: a
// value that is part of one of them is not hidden, because the log needs those texts.
func Values(path string, known ...string) ([]string, error) {
	content, err := os.ReadFile(path) //nolint:gosec // the env file of the environment
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the env file to hide its values: %w", err)
	}
	var values []string
	for _, value := range readings(string(content)) {
		word := strings.ToLower(strings.Trim(value, quotes))
		isKnown := slices.ContainsFunc(known, func(text string) bool {
			return strings.Contains(strings.ToLower(text), word)
		})
		if len(word) < shortest || isKnown || slices.Contains(plainWords, word) {
			continue
		}
		// The same value as Xcode, the shell and Objective-C write it.
		values = append(values, value,
			strings.ReplaceAll(value, "//", "/$()/"),
			strings.ReplaceAll(value, `"`, `\"`),
			escapeForShell(value))
	}
	slices.Sort(values)
	values = slices.Compact(values)
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) }) // a value can be part of another
	return values, nil
}

// readings returns each value in every way that a tool can read it. The tools do not agree
// about comments and quotes, and to hide too much is better than to show a secret.
func readings(content string) []string {
	earlier := map[string]string{} // by key, for a value such as "$USER:password"
	found := readingsWith(content, earlier, func(name string) string { return cmp.Or(earlier[name], os.Getenv(name)) })
	clear(earlier)
	found = append(found,
		readingsWith(content, earlier, func(name string) string { return cmp.Or(os.Getenv(name), earlier[name]) })...)
	for _, value := range found { // a log has one line at a time
		for line := range strings.Lines(value) {
			found = append(found, strings.TrimSpace(line))
			for part := range strings.Lines(lineBreaks.Replace(line)) {
				found = append(found, strings.TrimSpace(part))
			}
		}
	}
	return found
}

// readingsWith also writes the value of each key to earlier.
func readingsWith(content string, earlier map[string]string, lookUp func(string) string) []string {
	var found []string
	valueOf := func(name string) string {
		name, fallback, _ := strings.Cut(name, ":-")
		return cmp.Or(lookUp(name), fallback)
	}
	// From each key on, because a quote that does not close must not hide the next keys from us.
	content = strings.TrimPrefix(content, "\ufeff") // some editors on Windows write it
	for _, at := range keyStart.FindAllStringSubmatchIndex(content, -1) {
		name, rest := content[at[2]:at[3]], content[at[1]:]
		line, _, _ := strings.Cut(rest, "\n")
		isExported := strings.Contains(content[at[0]:at[2]], "export")
		var values []string
		for _, pattern := range []*regexp.Regexp{shellValue, wholeValue} {
			word := pattern.FindString(rest)
			if isExported || !hasNoValue(rest[len(word):]) {
				values = append(values, readAsShell(word, valueOf))
			}
		}
		// Some tools start a comment at every #, and some only after a space.
		for _, text := range []string{spacedComment.Split(line, 2)[0], anyComment.Split(line, 2)[0], line} {
			text = strings.TrimSpace(text)
			values = append(values, strings.Trim(text, quotes), text)
		}
		if match := quoted.FindStringSubmatch(rest); match != nil {
			values = append(values, match[1]+match[2]+match[3], // only one of them is there
				anyEscape.ReplaceAllString(match[1], "$1"))
		}
		for _, value := range values {
			found = append(found, value, os.Expand(value, valueOf), withVariables(value, valueOf))
		}
		earlier[name] = values[0] // as the shell reads it, or else all of it up to a comment
	}
	return found
}

func escapeForShell(value string) string {
	var result strings.Builder
	for _, letter := range value {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./", letter) {
			result.WriteRune('\\')
		}
		result.WriteRune(letter)
	}
	return result.String()
}

// Text returns the text without the values.
func Text(text string, values []string) string {
	for _, value := range values {
		text = strings.ReplaceAll(text, value, hidden)
	}
	return printedFile.ReplaceAllString(text, "read dotenv {"+hidden+"}")
}

// Error returns an error whose message does not have the values.
func Error(err error, values []string) error {
	if err == nil {
		return nil
	}
	return redactedError{error: err, message: Text(err.Error(), values)}
}

type redactedError struct {
	error
	message string
}

func (e redactedError) Error() string { return e.message }
func (e redactedError) Unwrap() error { return e.error }

// Writer passes complete lines on, without the values. Close writes the last line.
type Writer struct {
	out    io.Writer
	values []string
	rest   []byte // the start of a line that is not complete yet
}

// NewWriter returns a Writer that hides the values.
func NewWriter(out io.Writer, values []string) *Writer { return &Writer{out: out, values: values} }

func (w *Writer) Write(data []byte) (int, error) {
	w.rest = append(w.rest, data...)
	end := bytes.LastIndexByte(w.rest, '\n')
	if end < 0 {
		return len(data), nil
	}
	lines := string(w.rest[:end+1])
	w.rest = append(w.rest[:0], w.rest[end+1:]...)
	return len(data), w.pass(lines)
}

// Close writes what came after the last line break. It does not close the other writer.
func (w *Writer) Close() error {
	rest := string(w.rest)
	w.rest = nil
	return w.pass(rest)
}

func (w *Writer) pass(text string) error {
	if _, err := io.WriteString(w.out, Text(text, w.values)); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	return nil
}
