// Package request reads the build request described in Anefo/spec.
package request

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/anefo/runner/internal/strictjson"
)

// ErrInvalid means the request itself is wrong, so nothing should be built.
var ErrInvalid = errors.New("invalid build request")

// The platforms that a request can ask for.
const (
	Android = "android"
	IOS     = "ios"
)

// Build asks for one environment of an app to be built for one or more platforms.
type Build struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Platforms   []string `json:"platforms"`
}

// Read decodes a build request from JSON and checks it.
func Read(r io.Reader) (Build, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Build{}, fmt.Errorf("read build request: %w", err)
	}
	var build Build
	if err := strictjson.Unmarshal(data, &build); err != nil {
		return Build{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return build, build.Check()
}

// Check makes sure that the request says everything a build needs.
func (b Build) Check() error {
	switch {
	case b.Project == "":
		return fmt.Errorf("%w: project is missing", ErrInvalid)
	case b.Environment == "":
		return fmt.Errorf("%w: environment is missing", ErrInvalid)
	case len(b.Platforms) == 0:
		return fmt.Errorf("%w: platforms is missing", ErrInvalid)
	}
	for i, platform := range b.Platforms {
		if platform != Android && platform != IOS {
			return fmt.Errorf("%w: unknown platform %q, use %s or %s", ErrInvalid, platform, Android, IOS)
		}
		if slices.Contains(b.Platforms[:i], platform) {
			return fmt.Errorf("%w: %s is there twice", ErrInvalid, platform)
		}
	}
	return nil
}
