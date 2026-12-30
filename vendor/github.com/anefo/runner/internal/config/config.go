// Package config reads and writes anefo.json, which says how to build each environment of an
// app. Its format is anefo.schema.json in the Anefo/spec repo.
package config

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anefo/runner/internal/atomicfile"
	"github.com/anefo/runner/internal/project"
	"github.com/anefo/runner/internal/strictjson"
)

// FileName is the name of the config in the app folder.
const FileName = "anefo.json"

// Config is the content of anefo.json.
type Config struct {
	PackageManager string       `json:"packageManager"`
	Environments   Environments `json:"environments"`
}

// Environments keeps its order, so the file reads like the project.
type Environments []Environment

// Environment is one way to build the app, like staging.
type Environment struct {
	Name    string   `json:"-"` // it is the key in the file
	EnvFile string   `json:"envFile,omitempty"`
	Android *Android `json:"android,omitempty"`
	IOS     *IOS     `json:"ios,omitempty"`
}

// Android says which Android variant to build.
type Android struct {
	Flavor    string `json:"flavor,omitempty"`
	BuildType string `json:"buildType"`
}

// IOS says what Xcode has to build.
type IOS struct {
	Scheme        string `json:"scheme"`
	Configuration string `json:"configuration"`
}

// MarshalJSON writes an object with the names as keys. A Go map would sort them.
func (all Environments) MarshalJSON() ([]byte, error) {
	var object bytes.Buffer
	object.WriteByte('{')
	for i, environment := range all {
		if i > 0 {
			object.WriteByte(',')
		}
		name, err := encode(environment.Name)
		if err != nil {
			return nil, err
		}
		content, err := encode(environment)
		if err != nil {
			return nil, err
		}
		object.Write(name)
		object.WriteByte(':')
		object.Write(content)
	}
	object.WriteByte('}')
	return object.Bytes(), nil
}

// encode keeps characters like & readable. Go replaces them for use in web pages.
func encode(value any) ([]byte, error) {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return nil, fmt.Errorf("write JSON: %w", err)
	}
	return text.Bytes(), nil
}

// UnmarshalJSONFrom reads the object that MarshalJSON writes, and keeps its order.
func (all *Environments) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	*all = nil
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return &jsonv2.SemanticError{JSONPointer: decoder.StackPointer(), JSONKind: decoder.PeekKind()}
	}
	if _, err := decoder.ReadToken(); err != nil { // the opening brace
		return fmt.Errorf("read environments: %w", err)
	}
	for decoder.PeekKind() != jsontext.KindEndObject {
		name, err := decoder.ReadToken()
		if err != nil {
			return fmt.Errorf("read environments: %w", err)
		}
		environment := Environment{Name: name.String()}
		if err := jsonv2.UnmarshalDecode(decoder, &environment); err != nil {
			return err //nolint:wrapcheck // strictjson needs it as it is, to say where the problem is
		}
		*all = append(*all, environment)
	}
	if _, err := decoder.ReadToken(); err != nil { // the closing brace
		return fmt.Errorf("read environments: %w", err)
	}
	return nil
}

// Errors returned by Read.
var (
	ErrMissing = errors.New("no " + FileName + " found, create it with the command 'init'")
	ErrInvalid = errors.New(FileName + " is not valid")
)

// Read returns the config in the app folder. It accepts only what the schema allows.
func Read(app string) (Config, error) {
	content, err := os.ReadFile(filepath.Join(app, FileName)) //nolint:gosec // the person chose the folder
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, ErrMissing
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var config Config
	if err := strictjson.Unmarshal(content, &config); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := config.check(); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return config, nil
}

var (
	errMissing        = errors.New("is missing")
	errUnknownManager = errors.New("/packageManager must be one of " + strings.Join(project.Managers(), ", "))
)

// check looks for what the schema requires. Reading has refused everything else.
func (c Config) check() error {
	if c.PackageManager == "" {
		return fmt.Errorf("/packageManager %w", errMissing)
	}
	if !slices.Contains(project.Managers(), c.PackageManager) {
		return errUnknownManager
	}
	if len(c.Environments) == 0 {
		return fmt.Errorf("/environments %w", errMissing)
	}
	for _, environment := range c.Environments {
		missing := ""
		switch android, ios := environment.Android, environment.IOS; {
		case android != nil && android.BuildType == "":
			missing = "android/buildType"
		case ios != nil && ios.Scheme == "":
			missing = "ios/scheme"
		case ios != nil && ios.Configuration == "":
			missing = "ios/configuration"
		}
		if missing != "" {
			return fmt.Errorf("/environments/%s/%s %w", environment.Name, missing, errMissing)
		}
	}
	return nil
}

// Find returns the environment with this name.
func (all Environments) Find(name string) (Environment, bool) {
	index := slices.IndexFunc(all, func(one Environment) bool { return one.Name == name })
	if index < 0 {
		return Environment{}, false
	}
	return all[index], true
}

// Exists reports whether the app folder has a config.
func Exists(app string) (bool, error) {
	_, err := os.Lstat(filepath.Join(app, FileName))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for the config: %w", err)
	}
	return true, nil
}

// Save writes the config to the app folder and replaces the one that is there. Everyone
// may read it, because it belongs to the team.
func Save(app string, config Config) error {
	content, err := encode(config)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(app, FileName), content, 0o644); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	return nil
}
