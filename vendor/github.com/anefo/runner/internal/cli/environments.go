package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/anefo/runner/internal/config"
	"github.com/anefo/runner/internal/menu"
	"github.com/anefo/runner/internal/project"
)

const (
	saveIt       = "Yes, save it"
	changeIt     = "No, change something"
	goBack       = "Nothing, go back"
	noIOSBuild   = "No iOS build"
	noEnvFile    = "No env file"
	debugBuild   = "debug, for development"
	releaseBuild = "release, for testers and stores"
)

// Errors that stop init when nobody can answer, like in CI.
var (
	errUnclear      = errors.New("some parts could not be matched by name, run init in a terminal to choose them")
	errNotConfirmed = errors.New("nothing was saved because nobody can confirm it, add --yes to save without asking")
)

// chooseEnvironments shows the matches, asks for the unclear ones, and returns what
// the person agrees with. With yes it does not ask whether they are correct.
func chooseEnvironments(choose chooseFunc, stderr io.Writer, parts project.Parts, yes bool) ([]project.Environment, error) {
	environments := project.MatchEnvironments(parts)
	if err := printEnvironments(stderr, parts, environments); err != nil {
		return nil, err
	}
	asked, err := askUnclear(choose, parts, environments)
	if errors.Is(err, menu.ErrNotTerminal) {
		return nil, errUnclear
	}
	if err != nil {
		return nil, err
	}
	if asked {
		if err := printEnvironments(stderr, parts, environments); err != nil {
			return nil, err
		}
	}
	for !yes {
		answer, err := choose("Is this correct?", []string{saveIt, changeIt})
		if errors.Is(err, menu.ErrNotTerminal) {
			return nil, errNotConfirmed
		}
		if err != nil {
			return nil, err
		}
		if answer == saveIt {
			break
		}
		if err := changeOne(choose, parts, environments); err != nil {
			return nil, err
		}
		if err := printEnvironments(stderr, parts, environments); err != nil {
			return nil, err
		}
	}
	return environments, nil
}

func askUnclear(choose chooseFunc, parts project.Parts, environments []project.Environment) (asked bool, err error) {
	for i := range environments {
		environment := &environments[i]
		for len(environment.Unclear) > 0 {
			if err := askPart(choose, parts, environment, environment.Unclear[0]); err != nil {
				return asked, err
			}
			environment.Unclear = environment.Unclear[1:]
			asked = true
		}
	}
	return asked, nil
}

func changeOne(choose chooseFunc, parts project.Parts, environments []project.Environment) error {
	index := 0
	if len(environments) > 1 {
		var names []string
		for _, environment := range environments {
			names = append(names, environment.Name)
		}
		name, err := choose("Which environment?", names)
		if err != nil {
			return err
		}
		index = slices.Index(names, name)
	}

	options := []string{string(project.PartBuildType)}
	if len(parts.Schemes) > 0 {
		options = append(options, string(project.PartScheme))
	}
	if len(parts.EnvFiles) > 0 {
		options = append(options, string(project.PartEnvFile))
	}
	answer, err := choose(fmt.Sprintf("What should change in %s?", environments[index].Name), append(options, goBack))
	if err != nil || answer == goBack {
		return err
	}
	return askPart(choose, parts, &environments[index], project.Part(answer))
}

// askPart asks for one part of the environment and changes it.
func askPart(choose chooseFunc, parts project.Parts, environment *project.Environment, part project.Part) error {
	var options []string
	switch part {
	case project.PartBuildType:
		options = []string{debugBuild, releaseBuild}
	case project.PartScheme:
		for _, scheme := range parts.Schemes {
			options = append(options, scheme.Name)
		}
		if parts.HasAndroid { // something has to be built
			options = append(options, noIOSBuild)
		}
	case project.PartEnvFile:
		options = append(slices.Clone(parts.EnvFiles), noEnvFile)
	}
	answer, err := choose(fmt.Sprintf("Which %s is for %s?", part, environment.Name), options)
	if err != nil {
		return err
	}

	switch part {
	case project.PartBuildType:
		environment.BuildType = project.Release
		if answer == debugBuild {
			environment.BuildType = project.Debug
		}
	case project.PartScheme:
		environment.Scheme = nil
		if index := slices.Index(options, answer); index < len(parts.Schemes) {
			environment.Scheme = &parts.Schemes[index]
		}
	case project.PartEnvFile:
		environment.EnvFile = ""
		if answer != noEnvFile {
			environment.EnvFile = answer
		}
	}
	return nil
}

// printEnvironments shows what a build of each environment would use.
func printEnvironments(w io.Writer, parts project.Parts, environments []project.Environment) error {
	const none, unclear = "none", "?"
	var text strings.Builder
	table := tabwriter.NewWriter(&text, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(table, "\nEnvironment\tAndroid\tiOS\tEnv file") // a strings.Builder never fails
	for _, environment := range environments {
		android, ios, envFile := none, none, cmp.Or(environment.EnvFile, none)
		if environment.HasAndroid {
			android = strings.TrimSpace(environment.Flavor + " " + cmp.Or(string(environment.BuildType), unclear))
		}
		if environment.Scheme != nil {
			ios = fmt.Sprintf("%s (%s)", environment.Scheme.Name, cmp.Or(environment.Configuration(), unclear))
		}
		if slices.Contains(environment.Unclear, project.PartScheme) {
			ios = unclear
		}
		if slices.Contains(environment.Unclear, project.PartEnvFile) {
			envFile = unclear
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", environment.Name, android, ios, envFile)
	}
	_ = table.Flush()
	if unused := project.Unused(parts, environments); len(unused) > 0 {
		text.WriteString("\nnot used: " + strings.Join(unused, ", ") + "\n")
	}
	return printf(w, "%s\n", text.String())
}

func newConfig(manager string, environments []project.Environment) config.Config {
	result := config.Config{PackageManager: manager}
	for _, environment := range environments {
		saved := config.Environment{Name: environment.Name, EnvFile: environment.EnvFile}
		if environment.HasAndroid {
			saved.Android = &config.Android{Flavor: environment.Flavor, BuildType: string(environment.BuildType)}
		}
		if environment.Scheme != nil {
			saved.IOS = &config.IOS{Scheme: environment.Scheme.Name, Configuration: environment.Configuration()}
		}
		result.Environments = append(result.Environments, saved)
	}
	return result
}
