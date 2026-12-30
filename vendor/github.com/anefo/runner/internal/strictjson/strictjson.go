// Package strictjson reads JSON that people write by hand. It refuses everything that
// Go would silently accept: unknown and repeated names, null, and empty values.
package strictjson

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Unmarshal reads data into out, which must be a pointer. Its errors say where in the
// JSON the problem is.
func Unmarshal(data []byte, out any) error {
	var content any
	if err := json.Unmarshal(data, &content); err != nil {
		return describe(err)
	}
	if err := findEmpty("", content); err != nil {
		return err
	}
	return describe(json.Unmarshal(data, out, json.RejectUnknownMembers(true)))
}

func findEmpty(at jsontext.Pointer, value any) error {
	switch value := value.(type) {
	case nil:
		return fmt.Errorf("%s must not be null", place(at))
	case string:
		if value == "" {
			return fmt.Errorf("%s must not be empty", place(at))
		}
	case []any:
		for i, item := range value {
			if err := findEmpty(at.AppendToken(fmt.Sprint(i)), item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			if err := findEmpty(at.AppendToken(name), value[name]); err != nil {
				return err
			}
		}
	}
	return nil
}

// describe replaces Go's message, which talks about Go types.
func describe(err error) error {
	var semantic *json.SemanticError
	switch {
	case !errors.As(err, &semantic):
		return err // nil, or broken JSON
	case errors.Is(err, json.ErrUnknownName):
		return fmt.Errorf("%s is not a known name", place(semantic.JSONPointer))
	}
	return fmt.Errorf("%s must not be a JSON %s", place(semantic.JSONPointer), kindName(semantic.JSONKind))
}

func place(at jsontext.Pointer) string {
	if at == "" {
		return "the file"
	}
	return string(at)
}

func kindName(kind jsontext.Kind) string {
	switch kind {
	case jsontext.KindBeginObject:
		return "object"
	case jsontext.KindBeginArray:
		return "list"
	}
	return kind.String()
}
