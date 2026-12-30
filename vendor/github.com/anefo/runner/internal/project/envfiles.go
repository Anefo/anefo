package project

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// notForBuilds are the endings of env files that no build should use: examples to
// copy, settings of one person's machine, and the files of dotenvx and dotenv-vault.
// Those hold keys, and an app would ship them to everyone who has it.
var notForBuilds = []string{"example", "sample", "template", "dist", "local", "bak", "keys", "vault"}

// loginFile belongs to dotenv-vault. Only this exact name does: .env.production.me can
// be the Middle East.
const loginFile = ".env.me"

// EnvFiles returns the names of the env files in the app folder, like .env.staging.
// It never opens them, because they can hold secrets.
func EnvFiles(app string) ([]string, error) {
	entries, err := fs.ReadDir(os.DirFS(app), ".")
	if err != nil {
		return nil, fmt.Errorf("find env files: %w", err)
	}
	var names []string
	for _, entry := range entries {
		parts := strings.Split(entry.Name(), ".") // .env.staging is "", "env", "staging"
		isEnvFile := len(parts) >= 2 && parts[0] == "" && parts[1] == "env" && entry.Name() != loginFile
		if isEnvFile && !entry.IsDir() && !slices.Contains(notForBuilds, parts[len(parts)-1]) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
