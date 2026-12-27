package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
)

var lockfiles = map[string]string{
	"package-lock.json": "npm",
	"yarn.lock":         "yarn",
	"pnpm-lock.yaml":    "pnpm",
	"bun.lock":          "bun",
	"bun.lockb":         "bun",
}

func packageManager() (string, error) {
	var found []string
	for file, manager := range lockfiles {
		_, err := os.Stat(file)
		if err == nil && !slices.Contains(found, manager) {
			found = append(found, manager)
		}
	}
	if len(found) == 0 {
		return "", errors.New("no lockfile found, run anefo init in your project folder")
	}
	if len(found) > 1 {
		slices.Sort(found)
		return "", fmt.Errorf("found lockfiles for %v, keep only one", found)
	}
	return found[0], nil
}
