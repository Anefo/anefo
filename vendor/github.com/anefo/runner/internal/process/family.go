package process

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// family is a program and everything it started, directly or not.
type family struct {
	first int
	// members holds the start time of each program. A number alone is not enough,
	// because the system gives the number of an ended program to a new one.
	members map[int]string
	lookErr error // from the last look
	send    func(number int, signal syscall.Signal) error
}

type running struct {
	parent  int
	started string
}

func newFamily(first int) *family {
	f := &family{first: first, members: map[int]string{}, send: send}
	f.look()
	return f
}

// look remembers new members. It has to happen while they run: when a parent ends,
// the system forgets who started its children.
func (f *family) look() map[int]running {
	all, err := list()
	f.lookErr = err
	f.add(all)
	return all
}

func (f *family) add(all map[int]running) {
	if program, found := all[f.first]; found && len(f.members) == 0 {
		f.members[f.first] = program.started
	}
	for grew := true; grew; {
		grew = false
		for number, program := range all {
			_, known := f.members[number]
			parentStarted, parentKnown := f.members[program.parent]
			if !known && parentKnown && all[program.parent].started == parentStarted {
				f.members[number] = program.started
				grew = true
			}
		}
	}
}

// stop asks every member to stop, and kills the ones that do not. If one refuses,
// for example because it runs as root, stop still stops the others and reports the
// refusal at the end.
func (f *family) stop() error {
	asked := map[int]bool{}
	refused := map[int]error{}
	giveUp := time.Now().Add(patience)
	for {
		all := f.look()
		if f.lookErr != nil {
			return errors.Join(f.lookErr, joined(refused))
		}
		left := 0
		for number, started := range f.members {
			if all[number].started != started || refused[number] != nil {
				continue // it ended, or there is nothing more we can do
			}
			left++
			var err error
			switch {
			case time.Now().After(giveUp):
				err = f.send(number, syscall.SIGKILL)
			case !asked[number]:
				asked[number] = true
				// A paused program sees the first signal only after the second.
				err = errors.Join(f.send(number, syscall.SIGTERM), f.send(number, syscall.SIGCONT))
			}
			if err != nil {
				refused[number] = err
			}
		}
		if left == 0 {
			return joined(refused)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func joined(problems map[int]error) error {
	return errors.Join(slices.Collect(maps.Values(problems))...)
}

func send(number int, signal syscall.Signal) error {
	err := syscall.Kill(number, signal)
	if err != nil && !errors.Is(err, syscall.ESRCH) { // ESRCH: it just ended
		return fmt.Errorf("stop program %d: %w", number, err)
	}
	return nil
}

// list returns every running program on the machine, by number. It works with the
// ps of both macOS and Linux.
func list() (map[int]running, error) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,stat=,lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	// Its own group keeps Ctrl+C away from ps, which we need at that very moment.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list running programs: %w", err)
	}
	all := map[int]running{}
	for line := range strings.Lines(string(output)) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		number, numberErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if err := errors.Join(numberErr, parentErr); err != nil {
			return nil, fmt.Errorf("list running programs: %w", err)
		}
		if strings.HasPrefix(fields[2], "Z") {
			continue // it ended, and only its entry is left
		}
		all[number] = running{parent: parent, started: strings.Join(fields[3:], " ")}
	}
	return all, nil
}
