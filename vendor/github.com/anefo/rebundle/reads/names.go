package reads

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// text is something that can name scripts and commands.
type text struct {
	name    string // the file, for relative names
	content []byte
}

// index finds scripts by what others can call them.
type index struct {
	places map[string][]string // the path without an ending, and for an index file also its folder
	ends   map[string][]string // the same places, by their last two parts
	shorts map[string][]string // the name of the file, without its ending
	// packages has the folder of each package of a monorepo, because node_modules has a link
	// to it with the name of the package.
	packages map[string]string
	programs map[string]string // the file of each "bin" of such a package
}

func newIndex() index {
	return index{places: map[string][]string{}, ends: map[string][]string{}, shorts: map[string][]string{}, packages: map[string]string{}, programs: map[string]string{}}
}

func (i index) add(name string) {
	place := stem(name)
	i.addPlace(place, name)
	switch ending := path.Ext(place); ending {
	case ".rb", ".py", ".json": // their languages, or Node, can leave out these endings too
		i.addPlace(strings.TrimSuffix(place, ending), name)
	}
	if folder, isPackage := strings.CutSuffix(place, "/__init__.py"); isPackage { // as index, in Python
		i.addPlace(folder, name)
	}
	if path.Base(place) == "index" { // everybody has a file with this name, so alone it says nothing
		i.addPlace(path.Dir(place), name)
		return
	}
	i.shorts[path.Base(place)] = append(i.shorts[path.Base(place)], name)
}

func (i index) addPlace(place, name string) {
	i.places[place] = append(i.places[place], name)
	i.ends[end(place)] = append(i.ends[end(place)], place)
}

func end(place string) string {
	return path.Join(path.Base(path.Dir(place)), path.Base(place))
}

// namedIn returns the scripts that the text names. A name with a path has to fit to the path
// of the script. A name alone needs its ending.
func (i index) namedIn(from text) []string {
	var found []string
	for _, word := range slices.Concat(words(from.content), joined(from.content), pythonNames(from)) {
		found = append(found, i.inPackage(from, word)...)
		if file, isThere := i.programs[afterBin(word)]; isThere {
			found = append(found, i.places[stem(file)]...)
		}
		if word == "." || strings.HasPrefix(word, "./") || strings.HasPrefix(word, "..") {
			place := path.Join(path.Dir(from.name), word)
			found = append(found, i.places[place]...)
			found = append(found, i.places[stem(place)]...)
		}
		if isRubyOrPython(from.name) && !strings.ContainsAny(word, "./") { // require_relative 'icons'
			found = append(found, i.places[path.Join(path.Dir(from.name), word)]...)
		}
		if path.Ext(from.name) == ".py" {
			found = append(found, i.inPython(from, word)...)
		}
		// It can also start at the folder where the program was started, whichever that is.
		word = strings.TrimLeft(word, "./")
		wanted := stem(word)
		switch {
		case strings.Contains(wanted, "/"):
			found = append(found, i.anywhere(wanted)...)
		case path.Ext(word) != "":
			found = append(found, i.shorts[wanted]...)
		}
	}
	return found
}

// anywhere returns the scripts with this path, whichever folder it starts in.
func (i index) anywhere(wanted string) []string {
	var found []string
	for _, place := range i.ends[end(wanted)] {
		if strings.HasSuffix("/"+place, "/"+wanted) || strings.HasSuffix("/"+wanted, "/"+place) {
			found = append(found, i.places[place]...)
		}
	}
	return found
}

// inPython returns what a name such as tools.colors loads. That is also the __init__.py of
// every folder on the way.
func (i index) inPython(from text, word string) []string {
	name := strings.TrimLeft(word, ".")
	folder := path.Dir(from.name)
	for range len(word) - len(name) - 1 { // one dot is this folder, and each other one goes up
		folder = path.Dir(folder)
	}
	var found []string
	for place := strings.ReplaceAll(name, ".", "/"); place != "" && place != "."; place = path.Dir(place) {
		if path.IsAbs(place) {
			break
		}
		found = append(found, i.places[path.Join(folder, place)]...)
		if strings.Contains(place, "/") { // it starts where the first program is
			found = append(found, i.anywhere(place)...)
		}
	}
	return found
}

// afterBin returns the name of a program without the folder where the package manager puts it.
func afterBin(word string) string {
	if _, name, isThere := strings.Cut(word, "node_modules/.bin/"); isThere {
		return name
	}
	return word
}

// inPackage returns the scripts that a name such as @acme/brand/colors leads to. When it says
// no more than the package, that is all of them, because the package.json there decides.
func (i index) inPackage(from text, word string) []string {
	_, inside, isInside := strings.Cut(word, "node_modules/")
	if isInside {
		word = inside
	}
	// Outside of JavaScript, a name such as brand is mostly just a word.
	isClear := isInside || isScript(from.name) || strings.HasPrefix(word, "@")
	for name, folder := range i.packages {
		rest, isIt := strings.CutPrefix(word+"/", name+"/")
		if !isIt {
			continue
		}
		if found := i.places[stem(path.Join(folder, rest))]; rest != "" && len(found) > 0 {
			return found
		}
		if !isClear && rest == "" {
			continue
		}
		var all []string
		for place, names := range i.places {
			if strings.HasPrefix(place, folder+"/") {
				all = append(all, names...)
			}
		}
		return all
	}
	return nil
}

// A list of names. In paths and in commands they have different characters.
var (
	pathParts    = regexp.MustCompile("(['\"`][\\w@./-]+['\"`]\\s*,\\s*)+['\"`][\\w@./-]+['\"`]")
	commandParts = regexp.MustCompile("(['\"`][\\w@.:*/-]+['\"`]\\s*,\\s*)+['\"`][\\w@.:*/-]+['\"`]")
)

// joined returns the paths that a text puts together, as in path.join(root, 'src', 'brand').
func joined(content []byte) []string {
	var found []string
	for _, one := range pathParts.FindAll(content, -1) {
		found = append(found, path.Join(words(one)...))
	}
	return found
}

var fromImport = regexp.MustCompile(`(?m)^\s*from\s+([\w.]+)\s+import\s+(\([^)]*\)|.*)`)

// pythonNames returns the names in "from tools import colors, icons" as tools.colors and so on.
func pythonNames(from text) []string {
	if path.Ext(from.name) != ".py" {
		return nil
	}
	var found []string
	for _, match := range fromImport.FindAllSubmatch(from.content, -1) {
		for _, name := range words(match[2]) {
			found = append(found, string(match[1])+"."+name)
		}
	}
	return found
}

// calledIn returns what can be a command of a package.json: the words after a program that
// runs one, as in "npm run icons", until the shell command ends. In other languages they can
// be on the next lines.
func calledIn(from text) []string {
	content := plain(from.content)
	commands := bytes.FieldsFunc(content, func(char rune) bool { return strings.ContainsRune("\n;&|", char) })
	if isCode(from.name) || isRubyOrPython(from.name) {
		lines := bytes.Split(content, []byte("\n"))
		for at := range lines {
			commands = append(commands, bytes.Join(lines[at:min(at+5, len(lines))], []byte("\n")))
		}
	}
	for _, one := range commandParts.FindAll(content, -1) { // a list can be longer, and in any language
		commands = append(commands, bytes.ReplaceAll(one, []byte("\n"), []byte(" ")))
	}
	var found []string
	for _, command := range commands {
		first, _, _ := bytes.Cut(command, []byte("\n"))
		isCaller := func(word string) bool { return slices.Contains(callers, path.Base(word)) }
		if !slices.ContainsFunc(words(first), isCaller) {
			continue
		}
		all := wordsWith(command, "*") // as in run-s icons:*
		found = append(found, all[slices.IndexFunc(all, isCaller)+1:]...)
	}
	return found
}

func isCode(name string) bool {
	return isScript(name) || slices.Contains([]string{".gradle", ".kts", ".kt", ".java", ".groovy"}, path.Ext(name))
}

func isRubyOrPython(name string) bool {
	return slices.Contains([]string{".rb", ".podspec", ".py"}, path.Ext(name)) || path.Base(name) == "Podfile"
}

var callers = []string{
	"npm", "yarn", "pnpm", "bun", "--run", "run-s", "run-p", "npm-run-all", "wsrun", "lerna", "nx", "turbo", "concurrently",
}

// words splits a text into what can be a path or a command.
func words(content []byte) []string { return wordsWith(content, "") }

func wordsWith(content []byte, others string) []string {
	var found []string
	for _, word := range bytes.FieldsFunc(plain(content), func(char rune) bool {
		return !unicode.IsLetter(char) && !unicode.IsDigit(char) && !strings.ContainsRune("_-./@:"+others, char)
	}) {
		word := strings.Trim(string(word), ":")
		if cut := strings.TrimSuffix(word, "."); cut != "" && !strings.HasSuffix(cut, ".") && !strings.HasSuffix(cut, "/") {
			word = cut // the end of a sentence, and not a name such as '..'
		}
		if word != "" {
			found = append(found, word)
		}
	}
	return found
}

// plain turns the \n and \t of a text inside of another file, such as a script in an Xcode
// project, into what they mean. A line that ends with a backslash goes on in the next one.
func plain(content []byte) []byte {
	for _, pair := range [][2]string{{`\n`, "\n"}, {`\t`, "\t"}, {"\\\n", " "}} {
		content = bytes.ReplaceAll(content, []byte(pair[0]), []byte(pair[1]))
	}
	return content
}

// stem removes the ending, and what the bundler adds to a name, as in brand.ios.js.
func stem(name string) string {
	if !isScript(name) { // it has none, or it is a program such as make.sh, which needs its ending
		return name
	}
	name = strings.TrimSuffix(name, path.Ext(name))
	for _, ending := range []string{".ios", ".android", ".native"} {
		name = strings.TrimSuffix(name, ending)
	}
	return name
}

// isScript is about JavaScript and TypeScript.
func isScript(name string) bool {
	switch path.Ext(name) {
	case ".js", ".cjs", ".mjs", ".jsx", ".ts", ".cts", ".mts", ".tsx":
		return true
	}
	return false
}
