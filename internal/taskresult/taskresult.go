package taskresult

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// maxBytes bounds a result, raw and after re-encoding.
	maxBytes = 256 * 1024

	// maxDepth bounds how deeply a result's objects and arrays nest, the
	// top-level object counting as one, far below what protobuf clients
	// decoding the result as a Struct allow.
	maxDepth = 64
)

// ErrInvalid means a result breaks the rules. The error wrapping it says
// which one.
var ErrInvalid = errors.New("invalid task result")

// Normalize checks raw against the result rules and returns the form to
// store: the decoded result encoded again, with HTML escaping off and
// numbers kept verbatim. Go turns a lone UTF-16 surrogate escape into U+FFFD,
// which jsonb accepts; the raw escape it rejects. A result that breaks a
// rule gets an error wrapping ErrInvalid.
func Normalize(raw []byte) (json.RawMessage, error) {
	if len(raw) > maxBytes {
		return nil, fmt.Errorf("%w: result is over %d bytes", ErrInvalid, maxBytes)
	}

	// UseNumber keeps numbers as their text, so re-encoding never rounds
	// one. check still rejects any past float64's range.
	var object map[string]any

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: result isn't a JSON object", ErrInvalid)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: result has data after the object", ErrInvalid)
	}

	if err := check(object, 1); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(object); err != nil {
		return nil, fmt.Errorf("%w: encoding result: %w", ErrInvalid, err)
	}

	// Some characters are escaped, so the result can be longer than what
	// the task wrote.
	encoded := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(encoded) > maxBytes {
		return nil, fmt.Errorf("%w: result is over %d bytes", ErrInvalid, maxBytes)
	}

	return encoded, nil
}

// check checks a decoded result value at depth (the top-level object is 1)
// for what the store or the API can't hold. jsonb can't hold a NUL (JSON's
// \u0000 escape) in a string or key, which would otherwise come back from the
// database as a retryable internal error. The API returns results as
// Structs, whose numbers are float64s, so a number past float64's range
// would make the task unreadable; protobuf clients limit nesting too.
func check(v any, depth int) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) {
			return errors.New("result contains a NUL character")
		}
	case json.Number:
		if _, err := v.Float64(); err != nil {
			return errors.New("result has a number out of range")
		}
	case []any:
		if depth > maxDepth {
			return fmt.Errorf("result nests over %d levels", maxDepth)
		}

		for _, e := range v {
			if err := check(e, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		if depth > maxDepth {
			return fmt.Errorf("result nests over %d levels", maxDepth)
		}

		for k, e := range v {
			if strings.ContainsRune(k, 0) {
				return errors.New("result contains a NUL character")
			}

			if err := check(e, depth+1); err != nil {
				return err
			}
		}
	}

	return nil
}
