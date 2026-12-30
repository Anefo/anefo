package build

import (
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/anefo/runner/internal/project"
)

const mostLines = 20

// wholeLog is more than any build prints, and still fits in memory.
const wholeLog = 64 << 20

// lastLines returns the end of a log, which nearly always says why an install failed.
func lastLines(path string) string {
	return strings.Join(lastOf(readEnd(path, 1<<20)), "\n")
}

var (
	gradleTask = regexp.MustCompile(`^> Task (\S+)( FAILED)?`)
	// JavaScript tools print a call inside the tool on each of these lines. There are
	// so many that they would push out the error itself.
	stackLine = regexp.MustCompile(`^\s+at \S`)
	color     = regexp.MustCompile("\x1b\\[[0-9;]*m")
)

// gradleReason returns the parts of a Gradle log that say why the build failed: what
// the failed tasks printed, such as compiler errors, and Gradle's own explanation. The
// end of the log has only general advice.
func gradleReason(path string) string {
	lines := readEnd(path, wholeLog)
	var failed []string
	for _, line := range lines {
		if match := gradleTask.FindStringSubmatch(line); match != nil && match[2] != "" {
			failed = append(failed, match[1])
		}
	}

	var printed, explained []string
	task, isExplaining, isOver := "", false, false
	for _, line := range lines {
		if match := gradleTask.FindStringSubmatch(line); match != nil {
			task = match[1]
			continue
		}
		switch {
		case strings.HasPrefix(line, "FAILURE: "):
			isOver = true // no task prints after this
		case strings.HasPrefix(line, "* What went wrong:"):
			isExplaining = true
		case strings.HasPrefix(line, "* "): // advice
			isExplaining = false
		case strings.TrimSpace(line) == "", stackLine.MatchString(line), strings.ContainsAny(line, "▒▓"): // the last is Metro's logo
		case isExplaining:
			explained = append(explained, line)
		case !isOver && slices.Contains(failed, task):
			printed = append(printed, line)
		}
	}
	reason := slices.Concat(lastOf(printed), explained[:min(len(explained), mostLines)])
	if len(reason) == 0 { // Gradle did not get far enough to explain it
		reason = lastOf(lines)
	}
	if advice := project.GradleMemoryAdvice(strings.Join(lines, "\n")); advice != "" {
		reason = append(reason, advice)
	}
	return strings.Join(reason, "\n")
}

var (
	// "App.swift:12:19: error: wrong type" from a compiler, "error: ..." from a script or
	// Xcode, "error Unable to resolve module" from Metro, and "TransformError [SyntaxError]:
	// ..." from Node. "ld: ..." is the linker.
	xcodeError = regexp.MustCompile(`(^|[\s:])error: \S|^error \S|^\w*Error( \[\w+\])?: \S|^ld: `)
	// The linker lists what is missing or there twice in indented lines after this one.
	linkerList    = regexp.MustCompile(`^Undefined symbols|^duplicate symbol `)
	linkerWarning = regexp.MustCompile(`^ld: warning`)
	// The lines that belong to an error: the code around it, and the files that Metro tried.
	errorDetail = regexp.MustCompile(`^\s*>?\s*\d*\s*\||^  \* |^None of these files exist`)
)

var (
	// Errors of other tools: Kotlin, Gradle, npm, pnpm and CocoaPods.
	otherError = regexp.MustCompile(`^e: |^BUILD FAILED|\bFAILED( \*\*)?$|^npm (error|ERR!)|^\s*ERR_PNPM_|^\[!\]`)
	// The same for warnings, of compilers and of the package managers.
	warning = regexp.MustCompile(`(^|[\s:])warning: |^warning |^w: |^npm (warn|WARN) |^\s*WARN `)
)

// IsError reports whether a line of any log is an error.
func IsError(line string) bool { return isXcodeError(line) || otherError.MatchString(line) }

// IsWarning reports whether a line of any log is a warning.
func IsWarning(line string) bool { return warning.MatchString(line) }

func isXcodeError(line string) bool {
	return xcodeError.MatchString(line) && !linkerWarning.MatchString(line)
}

// xcodeReason returns the errors in an Xcode log. They are somewhere between thousands
// of lines, and the end has only the names of the steps that failed.
func xcodeReason(path string) string {
	var reason []string
	isDetail, isLinkerList := false, false
	lines := readEnd(path, wholeLog)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		isError := isXcodeError(line)
		isLinkerList = linkerList.MatchString(line) || isLinkerList && strings.HasPrefix(line, "  ")
		isDetail = isError || isLinkerList || isDetail && errorDetail.MatchString(line)
		if isDetail && len(reason) < 2*mostLines && !slices.Contains(reason, line) {
			reason = append(reason, line)
		}
	}
	if len(reason) == 0 {
		reason = lastOf(lines)
	}
	return strings.Join(reason, "\n")
}

// podsReason returns the last message of CocoaPods, which starts with [!].
func podsReason(path string) string {
	lines := readEnd(path, wholeLog)
	for i, line := range slices.Backward(lines) {
		if strings.HasPrefix(line, "[!]") {
			return strings.Join(lines[i:min(len(lines), i+mostLines)], "\n")
		}
	}
	return strings.Join(lastOf(lines), "\n")
}

func lastOf(lines []string) []string { return lines[max(0, len(lines)-mostLines):] }

// readEnd returns the lines at the end of a log. It has no error, because the one that
// made us look is more important: without the log there is just less to show.
func readEnd(path string, most int64) []string {
	log, err := os.Open(path) //nolint:gosec // our own log
	if err != nil {
		return nil
	}
	defer func() { _ = log.Close() }()
	size, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		return nil
	}
	start := max(0, size-most)
	end, err := io.ReadAll(io.NewSectionReader(log, start, size-start))
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(color.ReplaceAllString(string(end), "")), "\n")
	if start > 0 {
		lines = lines[1:] // the first one is cut
	}
	return lines
}
