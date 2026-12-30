package main

import (
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	t.Chdir(t.TempDir()) // not a React Native app
	tests := []struct {
		args           string
		stdin          string
		code           int
		stdout, stderr string // a part of it
	}{
		{"--version", "", 0, "anefo development", ""},
		{"version", "", 0, "anefo development", ""},
		{"help", "", 0, "", "anefo build --project ."},
		{"--help", "", 0, "", "anefo init"},
		{"build --help", "", 0, "", "-environment"},
		{"init", "", 1, "", "error: "},
		{"build --project . --environment staging --platforms android", "", 2, "", "create it with the command 'init'"},
		{"build", `{"project":".","environment":"staging","platforms":["android"]}`, 2, "", "create it with the command 'init'"},
		{"build", `{"nonsense":1}`, 2, "", "nonsense"},
		{"build init", "", 2, "", "use 'anefo init'"},
		{"build init --yes", "", 2, "", "use 'anefo init'"},
		{"ship", "", 2, "", `there is no command "ship"`},
		{"--nonsense", "", 2, "", `there is no command "--nonsense"`},
	}
	for _, test := range tests {
		var stdout, stderr strings.Builder
		code := run(t.Context(), strings.Fields(test.args), strings.NewReader(test.stdin), &stdout, &stderr)
		if code != test.code || !strings.Contains(stdout.String(), test.stdout) || !strings.Contains(stderr.String(), test.stderr) {
			t.Errorf("anefo %s: code %d, want %d\nstdout %s\nstderr %s", test.args, code, test.code, stdout.String(), stderr.String())
		}
	}
}
