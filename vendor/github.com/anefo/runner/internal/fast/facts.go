package fast

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/anefo/rebundle/inputs"
	"github.com/anefo/runner/internal/request"
)

// Project is what we have to know to read one.
type Project struct {
	Root    string // where the packages are installed
	EnvFile string // its full path, or empty. It can be outside of the root
}

// Take reads the project as it is now, and what else the build of a platform depends on.
// Files is the result of an earlier call, when it is known already.
func Take(ctx context.Context, project Project, platform string, files map[string]string) (inputs.Snapshot, error) {
	now := inputs.Snapshot{Files: files}
	if files == nil {
		var err error
		if now, err = inputs.Take(ctx, project.Root, nil); err != nil {
			return inputs.Snapshot{}, fmt.Errorf("read the project: %w", err)
		}
	}
	facts, err := facts(ctx, project, platform, now.Files)
	now.Facts = facts
	return now, err
}

// facts are the things outside of the project that can change the native part of an app.
func facts(ctx context.Context, project Project, platform string, files map[string]string) (map[string]string, error) {
	found := map[string]string{}
	for _, variable := range os.Environ() {
		if name, value, _ := strings.Cut(variable, "="); !isOfTerminal(name) {
			found["the variable "+name] = hash([]byte(value)) // it can be a password
		}
	}
	if project.EnvFile != "" {
		content, err := os.ReadFile(project.EnvFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read the env file: %w", err)
		}
		found["the env file"] = hash(content)
	}
	if platform == request.IOS {
		answer, err := exec.CommandContext(ctx, "xcodebuild", "-version").Output()
		if err != nil {
			return nil, fmt.Errorf("ask for the version of Xcode: %w", err)
		}
		found["Xcode"] = strings.TrimSpace(string(answer))
	} else {
		// Gradle reads this for every project of the machine.
		folder := os.Getenv("GRADLE_USER_HOME")
		if folder == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fmt.Errorf("find the settings of Gradle: %w", err)
			}
			folder = filepath.Join(home, ".gradle")
		}
		content, err := os.ReadFile(filepath.Join(folder, "gradle.properties")) //nolint:gosec // Gradle reads it too
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read the settings of Gradle: %w", err)
		}
		found["gradle.properties of this machine"] = hash(content)
	}
	uses, err := usesGit(project.Root, files)
	if err != nil || !uses {
		return found, err
	}
	// A version can say which commit it is, and whether there is something that is not in it.
	for fact, args := range map[string][]string{
		"the last commit": {"describe", "--always", "--long", "--all", "--abbrev=40"},
		"Git's status":    {"status", "--porcelain"},
	} {
		answer, err := exec.CommandContext(ctx, "git", append([]string{"-C", project.Root}, args...)...).Output() //nolint:gosec // the folder of the project
		if err != nil {
			return nil, fmt.Errorf("ask Git: %w", err)
		}
		found[fact] = strings.TrimSpace(string(answer))
	}
	if found["Git's status"] != "" { // which files these are makes no difference
		found["Git's status"] = "there are changes without a commit"
	}
	return found, nil
}

func hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// isOfTerminal is about variables that are different in every window or folder. Any other
// one can change what a build tool does.
func isOfTerminal(name string) bool {
	return slices.Contains([]string{
		"_", "SHLVL", "PWD", "OLDPWD", "COLUMNS", "LINES", "WINDOWID", "TMPDIR", "NO_COLOR", "COLORTERM", "COLORFGBG",
		"SECURITYSESSIONID", "SSH_AUTH_SOCK", "SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "LaunchInstanceID", "STY", "TMUX", "TMUX_PANE",
		"GIT_ASKPASS", "XPC_FLAGS", "XPC_SERVICE_NAME", "INFOPATH", "CLAUDECODE",
	}, name) || slices.ContainsFunc([]string{"TERM", "ITERM_", "LC_TERMINAL", "VSCODE_", "KITTY_", "WEZTERM_", "ALACRITTY_", "GHOSTTY_", "STARSHIP_", "ANEFO_", "__CF"}, func(start string) bool {
		return strings.HasPrefix(name, start)
	})
}

// asksGit finds a build that puts the commit or the number of commits into the app. We leave
// out the folder of Git, so we would not notice a new commit. The word in a comment counts too,
// because there are too many ways to write a command. That costs time, but never a wrong app.
var asksGit = regexp.MustCompile(`(?m)(?:^|[^\w./:-]|/bin/)git(?:['"]?[\s,);]|['"]?$)` +
	`|\b(?:android)?[gG]it-?[vV]ersion(?:ing)?\b|\bgrgit\b|\.git/(?:HEAD|refs|logs|packed-refs)|\B\.git['"]`) // plugins of Gradle, and its files

// usesGit looks in the files of the native build, in the scripts that those name, and so on.
// Other scripts, such as one for a release, say nothing about the app.
func usesGit(root string, files map[string]string) (bool, error) {
	var queue []string               // the files that a native build starts with, and then what it uses
	scripts := map[string][]string{} // by their name without the ending
	commands := map[string][]byte{}  // of package.json
	for name := range files {
		folders := strings.Split(path.Dir(name), "/")
		isBuild := slices.Contains(folders, "ios") || slices.Contains(folders, "android")
		// Gradle runs this code. The other Kotlin and Java is compiled into the app.
		isGradleCode := slices.Contains(folders, "buildSrc") || slices.Contains(folders, "build-logic")
		short := strings.TrimSuffix(path.Base(name), path.Ext(name))
		switch ending := path.Ext(name); {
		case slices.Contains(folders, "node_modules"):
		case strings.HasPrefix(name, ".github/"), strings.HasPrefix(name, ".claude/"), strings.HasPrefix(name, ".husky/"): // for other tools
		case path.Base(name) == "package.json":
			found, err := readCommands(root, name)
			if err != nil {
				return false, err
			}
			for command, content := range found {
				commands[command] = append(append(commands[command], '\n'), content...)
			}
		case slices.Contains([]string{".js", ".cjs", ".mjs", ".ts"}, ending):
			scripts[short] = append(scripts[short], name) // a screen can be in a folder with this name
		case isGradleCode && slices.Contains([]string{".kt", ".java", ".groovy", ".gradle", ".kts"}, ending):
			queue = append(queue, name)
		case !slices.Contains([]string{".gradle", ".kts", ".pbxproj", ".xcscheme", ".sh", ".rb", ".py", ".properties", ""}, ending):
		case isBuild:
			queue = append(queue, name)
		default:
			scripts[short] = append(scripts[short], name)
		}
	}
	for len(queue) > 0 {
		content, err := readScript(root, queue[0])
		if err != nil {
			return false, err
		}
		queue = queue[1:]
		for texts := [][]byte{content}; len(texts) > 0; texts = texts[1:] {
			if asksGit.Match(texts[0]) {
				return true, nil
			}
			for _, word := range scriptName.FindAllSubmatch(texts[0], -1) {
				short := string(word[1])
				queue = append(queue, scripts[short]...)
				delete(scripts, short) // once is enough
				if command, isThere := commands[short]; isThere {
					texts = append(texts, command)
					delete(commands, short)
				}
			}
		}
	}
	return false, nil
}

// scriptName finds what can be the name of a script: the end of a path, a name with an
// ending, or a command after a package manager.
var scriptName = regexp.MustCompile(`(?:[/'"]?\b(?:npm|yarn|pnpm|bun)\b(?:[\s'",]+(?:run|--(?:prefix|cwd|dir)[\s'",]+\S+|-\S+))*[\s'",]+|[/'"])([\w:-]+)(?:\.\w+)?\b`)

// readScript returns nothing for a file that is no script.
func readScript(root, name string) ([]byte, error) {
	file := filepath.Join(root, filepath.FromSlash(name))
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return nil, nil //nolint:nilerr // a link to a folder or to nothing
	}
	content, err := os.ReadFile(file) //nolint:gosec // in the project
	if err != nil {
		return nil, fmt.Errorf("look for Git in the build: %w", err)
	}
	if bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0 {
		return nil, nil // a program or an image
	}
	if path.Ext(name) == ".pbxproj" { // it has each script in one line
		content = bytes.ReplaceAll(bytes.ReplaceAll(content, []byte(`\n`), []byte("\n")), []byte(`\t`), []byte("\t"))
	}
	return content, nil
}

func readCommands(root, name string) (map[string]string, error) {
	content, err := readScript(root, name)
	if err != nil || len(content) == 0 {
		return nil, err
	}
	var found struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(content, &found); err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return found.Scripts, nil
}

// Pods returns a hash of what CocoaPods has installed. The pods are no part of a snapshot,
// because they are made from it, but someone can install them for another branch.
func Pods(app string) (string, error) {
	content, err := os.ReadFile(filepath.Join(app, "ios", "Pods", "Manifest.lock")) //nolint:gosec // in the project
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil // it does not use CocoaPods, or they are gone
	}
	if err != nil {
		return "", fmt.Errorf("read what CocoaPods has installed: %w", err)
	}
	return hash(content), nil
}
