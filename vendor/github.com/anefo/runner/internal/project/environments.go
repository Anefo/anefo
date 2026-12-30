package project

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Parts is everything found in a project that can differ between environments.
type Parts struct {
	HasAndroid bool
	HasIOS     bool
	Flavors    []string
	Schemes    []Scheme
	EnvFiles   []string
}

// ErrNoPlatform means that there is nothing to build here.
var ErrNoPlatform = errors.New("no android or ios folder found, run init in the folder of your React Native app")

// Platforms reports which of the two platforms the app folder has.
func Platforms(app string) (hasAndroid, hasIOS bool, err error) {
	if hasAndroid, err = exists(filepath.Join(app, "android")); err != nil {
		return false, false, err
	}
	if hasIOS, err = exists(filepath.Join(app, "ios")); err != nil {
		return false, false, err
	}
	if !hasAndroid && !hasIOS {
		return false, false, ErrNoPlatform
	}
	return hasAndroid, hasIOS, nil
}

// FindParts reads the project in the app folder. It starts Gradle, which can take
// minutes.
func FindParts(ctx context.Context, app string) (Parts, error) {
	var parts Parts
	var err error
	if parts.HasAndroid, parts.HasIOS, err = Platforms(app); err != nil {
		return Parts{}, err
	}
	if parts.EnvFiles, err = EnvFiles(app); err != nil {
		return Parts{}, err
	}
	if parts.Schemes, err = IOSSchemes(app); err != nil {
		return Parts{}, err
	}
	if parts.Flavors, err = AndroidFlavors(ctx, app); err != nil {
		return Parts{}, err
	}
	return parts, nil
}

// Environment is one way to build the app, like staging.
type Environment struct {
	Name       string
	BuildType  BuildType // empty when unclear
	HasAndroid bool
	Flavor     string  // the Android flavor, empty for apps without flavors
	Scheme     *Scheme // the iOS scheme, nil when unclear or when there is no iOS build
	EnvFile    string  // empty when unclear or when there is none
	Unclear    []Part  // the parts a person has to choose
}

// BuildType is the Android build type. It also decides the iOS configuration.
type BuildType string

// The build types that every React Native app has.
const (
	Debug   BuildType = "debug"
	Release BuildType = "release"
)

// Configuration returns the iOS configuration to build, or nothing while the scheme
// or the build type is unclear.
func (e Environment) Configuration() string {
	switch {
	case e.Scheme == nil:
		return ""
	case e.BuildType == Debug:
		return e.Scheme.Debug
	case e.BuildType == Release:
		return e.Scheme.Release
	}
	return ""
}

// Part is a piece of an environment that a name could not settle.
type Part string

// The parts that can be unclear.
const (
	PartBuildType Part = "build type"
	PartScheme    Part = "iOS scheme"
	PartEnvFile   Part = "env file"
)

const development = "development"

// sameWord maps the short forms people use to one word.
var sameWord = map[string]string{
	"dev": development, "develop": development,
	"stg": "staging", "stage": "staging",
	"prod": "production", "prd": "production",
}

// environmentWords are the words that say which environment something belongs to.
var environmentWords = []string{development, "staging", "production", "qa", "uat", "test"}

// reversingWords change the meaning of the word after them: "non prod" is not production.
var reversingWords = []string{"non", "not", "pre"}

const digits = "0123456789"

// item is a flavor, a scheme or an env file, with the words that tell it apart from
// the others of its kind. "Shop Dev" next to "Shop Staging" has only "development".
type item struct {
	name  string
	label string // the words as the project writes them, like "dev"
	words []string
	// isInDoubt is true when an environment word can also come from the app's name.
	isInDoubt bool
}

// MatchEnvironments puts the parts that belong together into environments.
//
// It goes by names only when they leave no doubt. Otherwise the part is listed as
// unclear, because a wrong match would ship the wrong app.
func MatchEnvironments(parts Parts) []Environment {
	var names []string
	for _, scheme := range parts.Schemes {
		names = append(names, scheme.Name)
	}
	flavors, schemes, envFiles := items(parts.Flavors), items(names), items(parts.EnvFiles)
	var mains []item
	switch {
	case len(flavors) > 1:
		mains = withoutShared(flavors, slices.Concat(schemes, envFiles))
	case len(schemes) > 1:
		mains = withoutShared(schemes, envFiles)
	case len(envFiles) > 1:
		mains = slices.Clone(envFiles)
	case len(flavors) == 1:
		mains = flavors
	default:
		mains = []item{{label: defaultLabel}}
	}
	// Env files are not in here: they do not have the app's name, so all their words count.
	schemes = withoutShared(schemes, mains)

	// When all of them are development, that word can come from the app's name. Env files
	// do not have that name.
	comeFromEnvFiles := len(flavors) < 2 && len(schemes) < 2 && len(envFiles) > 1
	isAllDevelopment := !comeFromEnvFiles && !slices.ContainsFunc(mains, func(main item) bool { return !isDevelopment(main) })

	var environments []Environment
	for _, main := range withDifferentLabels(mains) {
		environment := Environment{Name: main.label, BuildType: Release, HasAndroid: parts.HasAndroid}
		isInDoubt := main.isInDoubt || isAllDevelopment || isDevelopment(main) && namesOtherEnvironment(main)
		switch {
		case !isDevelopment(main):
		case isInDoubt: // a debug build cannot be released, so do not guess
			environment.BuildType = ""
			environment.Unclear = append(environment.Unclear, PartBuildType)
		default:
			environment.BuildType = Debug
		}
		switch len(flavors) {
		case 0:
		case 1:
			environment.Flavor = flavors[0].name // the environments can come from the schemes
		default:
			environment.Flavor = main.name
		}
		if parts.HasIOS {
			if match, found := findScheme(schemes, main, mains); found && (!isInDoubt && !match.isInDoubt || !restsOnEnvironment(match, main)) {
				environment.Scheme = &parts.Schemes[slices.Index(names, match.name)]
			} else {
				environment.Unclear = append(environment.Unclear, PartScheme)
			}
		}
		if match, found := find(envFiles, main); found && (!isInDoubt || !restsOnEnvironment(match, main)) {
			environment.EnvFile = match.name
		} else if len(envFiles) > 0 {
			environment.Unclear = append(environment.Unclear, PartEnvFile)
		}
		environments = append(environments, environment)
	}
	return environments
}

// Unused returns the names of the schemes and env files that no environment uses.
func Unused(parts Parts, environments []Environment) []string {
	used := map[string]bool{}
	for _, environment := range environments {
		used[environment.EnvFile] = true
		if environment.Scheme != nil {
			used[environment.Scheme.Name] = true
		}
	}
	var unused []string
	for _, scheme := range parts.Schemes {
		if !used[scheme.Name] {
			unused = append(unused, scheme.Name)
		}
	}
	for _, file := range parts.EnvFiles {
		if !used[file] {
			unused = append(unused, file)
		}
	}
	return unused
}

func isDevelopment(main item) bool {
	return slices.ContainsFunc(main.words, func(word string) bool { return strings.TrimRight(word, digits) == development })
}

// restsOnEnvironment reports whether match was found by an environment word.
func restsOnEnvironment(match, main item) bool {
	return match.name != main.name && slices.ContainsFunc(match.words, isEnvironmentWord)
}

func namesOtherEnvironment(main item) bool {
	return slices.ContainsFunc(main.words, func(word string) bool {
		return isEnvironmentWord(word) && strings.TrimRight(word, digits) != development
	})
}

// withDifferentLabels uses the full name of items that have the same label, because
// each environment needs a name of its own.
func withDifferentLabels(all []item) []item {
	count := map[string]int{}
	for _, one := range all {
		count[one.label]++
	}
	for i := range all {
		if count[all[i].label] > 1 {
			all[i].label = all[i].name
		}
	}
	return all
}

// defaultLabel is the name of an environment whose parts have no word of their own.
const defaultLabel = "default"

func items(names []string) []item {
	var all []item
	for _, name := range names {
		written, words := split(strings.TrimPrefix(name, ".env"))
		all = append(all, item{name: name, label: label(written), words: words})
	}
	return all
}

func label(written []string) string {
	if len(written) == 0 {
		return defaultLabel
	}
	return strings.Join(written, "-")
}

// withoutShared removes the words that all items have, like the name of the app,
// because they tell nothing. A shared word stays when one of others has it too: when
// all schemes are "Free", they do not belong to the paid flavors.
func withoutShared(all, others []item) []item {
	if len(all) < 2 {
		return all
	}
	isShared := func(word string) bool {
		return !isEnvironmentWord(word) && !slices.ContainsFunc(all, func(one item) bool { return !slices.Contains(one.words, word) })
	}
	isInOthers := func(word string) bool {
		return slices.ContainsFunc(others, func(one item) bool { return slices.Contains(one.words, word) })
	}
	var result []item
	for _, one := range all {
		var writtenLeft, wordsLeft []string
		written, words := split(strings.TrimPrefix(one.name, ".env"))
		appName, length, isInDoubt := findAppName(one, all)
		for i, word := range words {
			isAppName := i >= appName && i < appName+length
			if !isAppName && !isShared(word) {
				writtenLeft = append(writtenLeft, written[i])
			}
			tellsNothing := isShared(word) && !isInOthers(word)
			if isAppName {
				tellsNothing = isEnvironmentWord(word) || !isInOthers(word)
			}
			if !tellsNothing {
				wordsLeft = append(wordsLeft, word)
			}
		}
		result = append(result, item{name: one.name, label: label(writtenLeft), words: wordsLeft, isInDoubt: isInDoubt})
	}
	return result
}

// findAppName finds an app name with an environment word in it, like "DevTools" in
// "DevTools", "DevTools Staging" and "Free DevTools". It returns where that starts in
// the words of one and how many words it has, or a length of 0 when there is none.
//
// Two words are the app's name when more names have them, and one of those names an
// environment as well. They are not when another name differs only in the environment
// word: "Dev Shop" next to "Prod Shop". Anything else is in doubt.
func findAppName(one item, all []item) (start, length int, isInDoubt bool) {
	for i := range len(one.words) - 1 {
		environment, next := one.words[i], one.words[i+1]
		if !isEnvironmentWord(environment) || isEnvironmentWord(next) {
			continue
		}
		count, namesEnvironmentToo, isEnvironment, isAgainst := 0, false, false, false
		for _, other := range all {
			at := -1
			for j := range len(other.words) - 1 {
				if other.words[j+1] != next || !isEnvironmentWord(other.words[j]) {
					continue
				}
				if other.words[j] == environment {
					at = j
				} else {
					isEnvironment = true
				}
			}
			if at < 0 {
				// "Shop" next to "Dev Shop" shows that "Dev" can be the environment.
				isAgainst = isAgainst || slices.Contains(other.words, next) || slices.ContainsFunc(other.words, isEnvironmentWord)
				continue
			}
			count++
			rest := slices.Concat(other.words[:at], other.words[at+2:])
			namesEnvironmentToo = namesEnvironmentToo || slices.ContainsFunc(rest, isEnvironmentWord)
		}
		switch {
		case isEnvironment || count < 2 && isAgainst:
		case count > 1 && namesEnvironmentToo && !isAgainst:
			return i, 2, false
		default:
			isInDoubt = true
		}
	}
	return 0, 0, isInDoubt
}

// split turns "freeDev", "Free Dev" and ".free-dev" into the words "free" and
// "development". It also returns them as the project writes them: "free" and "dev".
func split(text string) (written, words []string) {
	letters := []rune(text)
	var spaced strings.Builder
	for i, letter := range letters {
		if i > 0 && unicode.IsUpper(letter) {
			before := letters[i-1]
			endsCapitals := unicode.IsUpper(before) && i+1 < len(letters) && unicode.IsLower(letters[i+1]) // the S of "EUStaging"
			if unicode.IsLower(before) || unicode.IsDigit(before) || endsCapitals {
				spaced.WriteRune(' ')
			}
		}
		spaced.WriteRune(unicode.ToLower(letter))
	}
	reversing := ""
	for _, word := range strings.FieldsFunc(spaced.String(), func(letter rune) bool { return !unicode.IsLetter(letter) && !unicode.IsDigit(letter) }) {
		if reversing != "" {
			written[len(written)-1] += "-" + word
			words[len(words)-1] = reversing + meaning(word)
			if slices.Contains(reversingWords, word) {
				reversing += word // "non pre prod"
			} else {
				reversing = ""
			}
			continue
		}
		written = append(written, word)
		words = append(words, meaning(word))
		if slices.Contains(reversingWords, word) {
			reversing = word
		}
	}
	return written, words
}

// meaning gives the different ways to write a word one form: "dev2" is "development2"
// and "preprod" is "preproduction".
func meaning(word string) string {
	stem := strings.TrimRight(word, digits)
	number := word[len(stem):]
	if same, found := sameWord[stem]; found {
		return same + number
	}
	for _, reversing := range reversingWords {
		if rest, found := strings.CutPrefix(stem, reversing); found && sameWord[rest] != "" {
			return reversing + sameWord[rest] + number
		}
	}
	return word
}

func isEnvironmentWord(word string) bool {
	word = strings.TrimRight(word, digits)
	if slices.Contains(environmentWords, word) {
		return true
	}
	for _, reversing := range reversingWords {
		if rest, found := strings.CutPrefix(word, reversing); found && isEnvironmentWord(rest) {
			return true
		}
	}
	return false
}

// findScheme is find for schemes. The only scheme there is serves every environment,
// unless its name has a word of another environment.
func findScheme(schemes []item, main item, mains []item) (item, bool) {
	if len(schemes) != 1 {
		return find(schemes, main)
	}
	for _, word := range schemes[0].words {
		isKnown := isEnvironmentWord(word) || slices.ContainsFunc(mains, func(one item) bool { return slices.Contains(one.words, word) })
		if isKnown && !slices.Contains(main.words, word) {
			return item{}, false
		}
	}
	return schemes[0], true
}

// find returns the item that belongs to the environment of main.
//
// Some projects have fewer env files than flavors: freeDev and paidDev can share
// .env.dev. So the item with the most words in common wins, if it has no other words
// and no other item comes equally close.
func find(kind []item, main item) (item, bool) {
	hasEnvironments := slices.ContainsFunc(kind, func(one item) bool { return slices.ContainsFunc(one.words, isEnvironmentWord) })
	var best []item
	for _, candidate := range kind {
		if candidate.name == main.name {
			return candidate, true // the environments come from this kind
		}
		isPlain := len(candidate.words) == 0 && len(main.words) > 0 && len(kind) > 1
		if isPlain || !containsAll(main.words, candidate.words) {
			continue
		}
		// "prodTest" does not belong to .env.production: a word that names an
		// environment is never ignored.
		if hasEnvironments && slices.ContainsFunc(main.words, func(word string) bool {
			return isEnvironmentWord(word) && !slices.Contains(candidate.words, word)
		}) {
			continue
		}
		switch {
		case len(best) == 0 || len(candidate.words) > len(best[0].words):
			best = []item{candidate}
		case len(candidate.words) == len(best[0].words):
			best = append(best, candidate)
		}
	}
	if len(best) != 1 {
		return item{}, false
	}
	return best[0], true
}

func containsAll(words, wanted []string) bool {
	for _, word := range wanted {
		if !slices.Contains(words, word) {
			return false
		}
	}
	return true
}
