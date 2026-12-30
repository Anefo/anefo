// Package redact hides the values of an env file in the logs of a build.
package redact

import (
	"bytes"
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

// shortest is the shortest value we look for. Hiding every "1" or "no" would make a log
// unreadable, and nobody can keep a secret in it.
const shortest = 4

// plainWords are settings and no secrets. A log uses them too: hiding "error" would hide
// why a build failed.
var plainWords = []string{
	"true", "false", "null", "none", "undefined", "auto", "default", "enabled", "disabled",
	"error", "warn", "warning", "info", "debug", "trace", "verbose", "silent",
	"development", "staging", "production", "release", "test", "testing", "local", "localhost", "http", "https",
}

// react-native-config prints the whole file in this line on iOS, also the short values.
var printedFile = regexp.MustCompile(`read dotenv \{.*`)

var entry = regexp.MustCompile(`^\s*(?:export\s+)?[\w.-]+\s*=\s*(.*?)\s*$`)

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
	for line := range strings.Lines(string(content)) {
		match := entry.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		value := strings.Trim(match[1], `"'`)
		isKnown := slices.ContainsFunc(known, func(text string) bool {
			return strings.Contains(strings.ToLower(text), strings.ToLower(value))
		})
		if len(value) < shortest || isKnown || slices.Contains(plainWords, strings.ToLower(value)) {
			continue
		}
		// The same value as Xcode, the shell and Objective-C write it.
		values = append(values, value,
			strings.ReplaceAll(value, "//", "/$()/"),
			strings.ReplaceAll(value, `"`, `\"`),
			escapeForShell(value))
	}
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) }) // a value can be part of another
	return slices.Compact(values), nil
}

func escapeForShell(value string) string {
	var escaped strings.Builder
	for _, letter := range value {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./", letter) {
			escaped.WriteRune('\\')
		}
		escaped.WriteRune(letter)
	}
	return escaped.String()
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
