// Package serde decodes configuration from YAML.
//
// Decoding is strict so mistakes in a config file fail loudly instead of
// quietly leaving a setting at its zero value: unknown keys, empty documents,
// and malformed values are all errors. Values whose Go type is url.URL (or
// *url.URL) are written as URL strings and parsed with url.Parse.
package serde

import (
	"fmt"
	"io"
	"net/url"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
)

// unmarshalOpts are the decode options every Unmarshal call uses.
var unmarshalOpts = []yaml.DecodeOption{
	yaml.CustomUnmarshaler(unmarshalURL),
	yaml.DisallowUnknownField(),
}

type (
	// Defaulter is implemented by types that fill in their own defaults.
	// Unmarshal calls Default after decoding and before Validate, so it sees
	// the decoded values and should only set fields still at their zero
	// value.
	Defaulter interface {
		Default()
	}

	// Validator is implemented by types that check themselves. Unmarshal
	// calls Validate after Default and returns its error, so a T that
	// implements it is never returned invalid.
	Validator interface {
		Validate() error
	}
)

// Unmarshal reads all of r as a YAML document and decodes it into a new T.
// Then, if T (or *T) is a Defaulter, it calls Default, and if it's a
// Validator, it calls Validate. Only T itself is checked, not the types of
// its fields; a T that needs its fields defaulted or validated does that in
// its own methods.
//
// It fails if r can't be read, the document is empty (nothing but whitespace
// and comments), it isn't valid YAML, it has a key T has no field for (fields
// tagged `yaml:"-"` included), a URL in it doesn't parse, or Validate fails.
// Errors name T, wrap the cause, and for decoding give the line and column.
func Unmarshal[T any](r io.Reader) (*T, error) {
	var thing T
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to read %T: %w", thing, err)
	}

	if isEmpty(data) {
		return nil, fmt.Errorf("failed to unmarshal %T: the document is empty", thing)
	}

	if err := yaml.UnmarshalWithOptions([]byte(data), &thing, unmarshalOpts...); err != nil {
		return nil, fmt.Errorf("failed to unmarshal %T: %w", thing, err)
	}

	if d, ok := any(&thing).(Defaulter); ok {
		d.Default()
	}

	if v, ok := any(&thing).(Validator); ok {
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("failed to validate %T: %w", thing, err)
		}
	}

	return &thing, nil
}

// unmarshalURL decodes a YAML string into u with url.Parse.
func unmarshalURL(u *url.URL, b []byte) error {
	var s string
	if err := yaml.Unmarshal(b, &s); err != nil {
		return err
	}

	parsed, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", s, err)
	}

	*u = *parsed
	return nil
}

// isEmpty reports whether data holds no YAML content at all: nothing, or only
// whitespace and comments. Data that doesn't parse isn't empty; decoding it
// reports the syntax error.
func isEmpty(data []byte) bool {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return false
	}

	for _, doc := range f.Docs {
		if doc.Body != nil {
			return false
		}
	}

	return true
}
