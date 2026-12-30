package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/anefo/runner/internal/atomicfile"
)

const recordName = "build.json"

// record is what we write down about a build, next to its logs. We write it when the
// build begins, and again when it is over.
type record struct {
	Environment string    `json:"environment"`
	Platforms   []string  `json:"platforms"` // empty in records of older versions
	Started     time.Time `json:"started"`
	Builds      []Build   `json:"builds"`
	// Seconds is how long each part took that worked, with its checks.
	Seconds map[string]int `json:"seconds,omitempty"`
}

// saveRecord makes it possible to find this build again later.
func saveRecord(folder string, about record) error {
	text, err := json.MarshalIndent(about, "", "  ")
	if err != nil {
		return fmt.Errorf("write down the build: %w", err)
	}
	if err := atomicfile.Write(filepath.Join(folder, recordName), text, 0o600); err != nil {
		return fmt.Errorf("write down the build: %w", err)
	}
	return nil
}

// readRecord returns false when the folder has none, or is a file that is not ours.
func readRecord(folder string) (about record, isThere bool, err error) {
	content, err := os.ReadFile(filepath.Join(folder, recordName)) //nolint:gosec // in our own folder
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return record{}, false, nil
	}
	if err == nil {
		err = json.Unmarshal(content, &about)
	}
	if err != nil {
		return record{}, false, fmt.Errorf("read about an old build: %w", err)
	}
	return about, true, nil
}

// History is what we know about the builds of an app, with the newest first.
type History []record

// ReadHistory reads it. It only makes the next build more comfortable, so what cannot be
// read is left out.
func ReadHistory(app string) History {
	builds := filepath.Join(app, ".anefo", "builds")
	entries, err := os.ReadDir(builds)
	if err != nil {
		return nil
	}
	var history History
	for _, entry := range entries {
		if about, isThere, err := readRecord(filepath.Join(builds, entry.Name())); err == nil && isThere {
			history = append(history, about)
		}
	}
	slices.SortStableFunc(history, func(a, b record) int { return b.Started.Compare(a.Started) })
	return history
}

// Last returns what was built the last time, whether it worked or not.
func (h History) Last() (environment string, platforms []string) {
	if len(h) == 0 {
		return "", nil
	}
	last := h[0]
	if len(last.Platforms) > 0 {
		return last.Environment, last.Platforms
	}
	for _, build := range last.Builds {
		platforms = append(platforms, build.Platform)
	}
	return last.Environment, platforms
}

// Took returns how long a part needed the last time that it worked. It is 0 when
// that is not known, or was less than a second. All environments install the same packages.
func (h History) Took(environment, part string) time.Duration {
	for _, about := range h {
		if seconds, worked := about.Seconds[part]; worked && (part == Packages || about.Environment == environment) {
			return time.Duration(seconds) * time.Second
		}
	}
	return 0
}

// timed is a Reporter that also measures how long each part takes.
type timed struct {
	Reporter
	now     func() time.Time
	part    string // the one that is busy, or empty
	since   time.Time
	took    map[string]time.Duration
	seconds map[string]int // only of the parts that worked
}

func newTimed(report Reporter, now func() time.Time) *timed {
	return &timed{Reporter: report, now: now, took: map[string]time.Duration{}, seconds: map[string]int{}}
}

// Begin ends the time of the part before, which can go on later.
func (t *timed) Begin(work Work) error {
	t.count()
	t.part, t.since = work.Part, t.now()
	return t.Reporter.Begin(work) //nolint:wrapcheck // we only listen
}

// End writes the time down.
func (t *timed) End(part string, worked bool) error {
	t.count()
	t.part = ""
	if worked {
		t.seconds[part] = int(t.took[part].Round(time.Second).Seconds())
	}
	return t.Reporter.End(part, worked) //nolint:wrapcheck // we only listen
}

// forget is for a part that did not do its usual work, so its time says nothing.
func (t *timed) forget(part string) { delete(t.seconds, part) }

func (t *timed) count() {
	if t.part != "" {
		t.took[t.part] += t.now().Sub(t.since)
	}
}
