package ios

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Reasons why we do not know how the project makes its app.
var (
	ErrNoScript    = errors.New("no script in the Xcode project runs react-native-xcode.sh")
	ErrManyScripts = errors.New("several scripts in the Xcode project run react-native-xcode.sh")
	ErrOtherScript = errors.New("the Xcode project has a script that may need the JavaScript too")
)

// script is a "Run Script" phase of the Xcode project.
type script struct{ name, shell, text string }

// findScript returns the script that makes the JavaScript.
func (b Build) findScript(ctx context.Context, log io.Writer) (script, error) {
	all, err := b.scripts(ctx, log)
	if err != nil {
		return script{}, err
	}
	var found []script
	var others []string
	for _, one := range all {
		switch {
		case strings.Contains(one.text, "react-native-xcode.sh"):
			found = append(found, one)
		case strings.HasPrefix(one.name, "[CP] "): // CocoaPods writes these, for native code
		case !slices.Contains(b.Harmless, one.name):
			others = append(others, one.name)
		}
	}
	switch {
	case len(found) == 0:
		return script{}, ErrNoScript
	case len(found) > 1:
		return script{}, ErrManyScripts
	case len(others) > 0:
		return script{}, fmt.Errorf("%w: %s", ErrOtherScript, strings.Join(others, ", "))
	}
	return found[0], nil
}

// scripts returns those that Xcode runs when it builds the target of the app.
func (b Build) scripts(ctx context.Context, log io.Writer) ([]script, error) {
	var answer bytes.Buffer
	file := filepath.Join(b.Settings["PROJECT_FILE_PATH"], "project.pbxproj")
	command := exec.CommandContext(ctx, "plutil", "-convert", "json", "-o", "-", file) //nolint:gosec // the project of the caller
	command.Stdout, command.Stderr, command.Env = &answer, log, b.Env
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("read the Xcode project: %w", err)
	}
	var project struct {
		Objects map[string]struct {
			Kind   string   `json:"isa"`
			Name   string   `json:"name"`
			Phases []string `json:"buildPhases"`
			Shell  string   `json:"shellPath"`
			Script text     `json:"shellScript"`
			// Only when installing, which is not a normal build. Xcode writes it as a string.
			OnlyInstalling string `json:"runOnlyForDeploymentPostprocessing"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(answer.Bytes(), &project); err != nil {
		return nil, fmt.Errorf("read the Xcode project: %w", err)
	}
	var found []script
	for _, target := range project.Objects {
		if target.Kind != "PBXNativeTarget" || target.Name != b.Settings["TARGET_NAME"] {
			continue
		}
		for _, id := range target.Phases {
			phase := project.Objects[id]
			if phase.Kind == "PBXShellScriptBuildPhase" && phase.OnlyInstalling != "1" {
				found = append(found, script{name: phase.Name, shell: phase.Shell, text: string(phase.Script)})
			}
		}
	}
	return found, nil
}

// text is a string that old projects have as a list of lines.
type text string

func (t *text) UnmarshalJSON(content []byte) error {
	var lines []string
	if err := json.Unmarshal(content, &lines); err == nil {
		*t = text(strings.Join(lines, "\n"))
		return nil
	}
	if err := json.Unmarshal(content, (*string)(t)); err != nil {
		return fmt.Errorf("read a script: %w", err)
	}
	return nil
}

// runScript runs it as Xcode does: from a file, in the folder of the Xcode project.
func (b Build) runScript(ctx context.Context, wanted script, log io.Writer) (err error) {
	folder, err := os.MkdirTemp("", "rebundle-")
	if err != nil {
		return fmt.Errorf("save the script: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(folder)) }()
	file := filepath.Join(folder, "script.sh")
	content := "#!" + wanted.shell + "\n" + wanted.text
	if err := os.WriteFile(file, []byte(content), 0o700); err != nil { //nolint:gosec // it has to run
		return fmt.Errorf("save the script: %w", err)
	}
	command := exec.CommandContext(ctx, "/bin/sh", "-c", file) //nolint:gosec // the script of the project
	command.Dir, command.Env = b.Settings["PROJECT_DIR"], b.environment()
	if err := b.run(command, log); err != nil {
		return fmt.Errorf("run the script %q of the Xcode project: %w", wanted.name, err)
	}
	return nil
}
