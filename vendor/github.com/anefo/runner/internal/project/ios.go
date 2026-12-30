package project

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Errors returned by IOSSchemes and IOSScheme.
var (
	ErrNoSharedScheme     = errors.New("no shared iOS scheme found, in Xcode open Product > Scheme > Manage Schemes and tick Shared")
	ErrIncompleteScheme   = errors.New("iOS scheme has no configuration")
	ErrNoIOSFolder        = errors.New("the app has no ios folder")
	ErrUnknownScheme      = errors.New("there is no shared iOS scheme")
	ErrNotAnApp           = errors.New("the iOS scheme does not build an app")
	ErrConflictingSchemes = errors.New("two iOS schemes have the same name but different configurations")
)

// Scheme is an iOS app scheme and the configurations it builds with.
type Scheme struct {
	Name    string
	Debug   string // used by Run
	Release string // used by Archive
}

// schemeFile is the part of Xcode's .xcscheme format that we need.
type schemeFile struct {
	ForExtension string `xml:"wasCreatedForAppExtension,attr"`
	Entries      []struct {
		Archived string `xml:"buildForArchiving,attr"`
		Product  struct {
			Name string `xml:"BuildableName,attr"`
		} `xml:"BuildableReference"`
	} `xml:"BuildAction>BuildActionEntries>BuildActionEntry"`
	Launch  schemeAction `xml:"LaunchAction"`
	Archive schemeAction `xml:"ArchiveAction"`
}

type schemeAction struct {
	Configuration string `xml:"buildConfiguration,attr"`
}

// IOSSchemes returns the shared schemes that build an app. Schemes that are not
// shared are left out, because they are not in git and no other machine has them.
// The list is empty when the app has no ios folder.
func IOSSchemes(app string) ([]Scheme, error) {
	files, names, err := schemeFiles(app)
	if errors.Is(err, ErrNoIOSFolder) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	schemes, err := readSchemes(files, names)
	if err != nil {
		return nil, err
	}
	if len(schemes) == 0 {
		return nil, ErrNoSharedScheme
	}
	return schemes, nil
}

// IOSScheme returns the shared scheme with this name. Problems in other schemes do
// not matter to it.
func IOSScheme(app, name string) (Scheme, error) {
	files, all, err := schemeFiles(app)
	if err != nil {
		return Scheme{}, err
	}
	if len(all) == 0 {
		return Scheme{}, ErrNoSharedScheme
	}
	var wanted, others []string
	for _, file := range all {
		if schemeName(file) == name {
			wanted = append(wanted, file)
		} else if other := schemeName(file); !slices.Contains(others, other) {
			others = append(others, other)
		}
	}
	if len(wanted) == 0 {
		return Scheme{}, fmt.Errorf("%w %q, the app has %s", ErrUnknownScheme, name, strings.Join(others, ", "))
	}
	schemes, err := readSchemes(files, wanted)
	if err != nil {
		return Scheme{}, err
	}
	if len(schemes) == 0 {
		return Scheme{}, fmt.Errorf("%w: %s", ErrNotAnApp, name)
	}
	return schemes[0], nil
}

// schemeFiles returns the paths of all shared schemes, inside the returned folder.
func schemeFiles(app string) (folder fs.FS, names []string, err error) {
	path := filepath.Join(app, "ios")
	if found, err := exists(path); err != nil {
		return nil, nil, err
	} else if !found {
		return nil, nil, ErrNoIOSFolder
	}
	folder = os.DirFS(path)
	for _, container := range []string{"*.xcodeproj", "*.xcworkspace"} {
		found, err := fs.Glob(folder, container+"/xcshareddata/xcschemes/*.xcscheme")
		if err != nil {
			return nil, nil, fmt.Errorf("find iOS schemes: %w", err)
		}
		names = append(names, found...)
	}
	return folder, names, nil
}

func schemeName(file string) string { return strings.TrimSuffix(path.Base(file), ".xcscheme") }

// readSchemes leaves out the schemes that do not build an app.
func readSchemes(files fs.FS, names []string) ([]Scheme, error) {
	var schemes []Scheme
	foundIn := map[string]string{} // scheme name to the file it came from
	for _, name := range names {
		scheme, isApp, err := readScheme(files, name)
		if err != nil {
			return nil, err
		}
		if !isApp || slices.Contains(schemes, scheme) {
			continue
		}
		if other, found := foundIn[scheme.Name]; found {
			return nil, fmt.Errorf("%w: %s and %s", ErrConflictingSchemes, other, name)
		}
		foundIn[scheme.Name] = name
		schemes = append(schemes, scheme)
	}
	return schemes, nil
}

// readScheme also says whether the scheme builds an app.
func readScheme(files fs.FS, name string) (Scheme, bool, error) {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return Scheme{}, false, fmt.Errorf("read iOS scheme: %w", err)
	}
	var file schemeFile
	if err := xml.Unmarshal(data, &file); err != nil {
		return Scheme{}, false, fmt.Errorf("read iOS scheme %s: %w", name, err)
	}
	if !file.buildsApp() {
		return Scheme{}, false, nil
	}
	if file.Launch.Configuration == "" {
		return Scheme{}, false, fmt.Errorf("%w for Run: %s", ErrIncompleteScheme, name)
	}
	if file.Archive.Configuration == "" {
		return Scheme{}, false, fmt.Errorf("%w for Archive: %s", ErrIncompleteScheme, name)
	}
	return Scheme{
		Name:    schemeName(name),
		Debug:   file.Launch.Configuration,
		Release: file.Archive.Configuration,
	}, true, nil
}

// buildsApp is false for schemes of frameworks and app extensions.
func (f schemeFile) buildsApp() bool {
	if f.ForExtension == "YES" {
		return false
	}
	for _, entry := range f.Entries {
		if entry.Archived == "YES" && strings.HasSuffix(entry.Product.Name, ".app") {
			return true
		}
	}
	return false
}
