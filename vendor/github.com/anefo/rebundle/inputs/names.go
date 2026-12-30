package inputs

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// React Native makes native code from the types in these files. The names are from its own
// code generator, see filterJSFile in @react-native/codegen.
var nativeSpec = regexp.MustCompile(`^(Native.+|.+NativeComponent)`)

// isScript is about files of the project itself. In doubt it says no.
func isScript(name string) bool {
	folders := strings.Split(path.Dir(name), "/")
	base := path.Base(name)
	switch path.Ext(name) {
	case ".js", ".jsx", ".ts", ".tsx":
	default:
		return false
	}
	switch {
	case slices.Contains(folders, modules): // a library can bring native code
		return false
	case slices.Contains(folders, "ios"), slices.Contains(folders, "android"):
		return false
	case nativeSpec.MatchString(base):
		return false
	}
	return base != "react-native.config.js" && base != "react-native.config.ts" // says which libraries are linked
}

// isOutput reports whether a build tool or a package manager makes this, so that it is
// not an input. The siblings are the names of all entries in the same folder.
func isOutput(folder, name string, siblings []string) bool {
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(siblings, name) })
	}
	switch name {
	case ".git", ".anefo", ".DS_Store", "xcuserdata":
		return true
	case ".gradle", ".cxx", ".kotlin":
		return has(gradle...)
	case "build": // many libraries have their JavaScript in a folder with this name
		return has(gradle...) || has("Podfile")
	case "Pods", "DerivedData": // made from Podfile.lock and node_modules
		return has("Podfile")
	}
	switch path.Base(folder) {
	case "vendor":
		return name == "bundle" // Bundler puts the gems of Gemfile.lock here
	case ".yarn":
		return name == "install-state.gz"
	case modules:
	default:
		return false
	}
	// Notes of the package managers, some with the time of the install. We read the packages.
	switch name {
	case ".cache", ".package-lock.json", ".yarn-integrity", ".yarn-state.yml", ".modules.yaml":
		return true
	}
	return strings.HasPrefix(name, ".pnpm-workspace-state")
}

const modules = "node_modules"

// gradle has the files that make a folder a Gradle project.
var gradle = []string{"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"}

// library returns the installed library that a file belongs to, or nothing. A library can
// have its own node_modules, and those are other libraries.
func library(name string) string {
	parts := strings.Split(name, "/")
	last := -1
	for i, part := range parts {
		if part == modules {
			last = i
		}
	}
	if last < 0 {
		return ""
	}
	end := last + 2
	if end <= len(parts) && strings.HasPrefix(parts[last+1], "@") {
		end++
	}
	if end > len(parts) {
		return ""
	}
	return strings.Join(parts[:end], "/")
}
