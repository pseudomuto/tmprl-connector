package taskresult

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

const (
	// MaxBytes bounds a result, raw and after re-encoding.
	MaxBytes = 256 * 1024

	// maxDepth bounds how deeply a result's objects and arrays nest, the
	// top-level object counting as one, far below what protobuf clients
	// decoding the result as a Struct allow.
	maxDepth = 64

	// maxScale is the most digits Postgres's numeric keeps after the decimal
	// point.
	maxScale = 16383

	// maxExponent is the largest exponent magnitude Postgres's numeric
	// takes, even for a zero.
	maxExponent = 1073741823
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
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrInvalid, MaxBytes)
	}

	// UseNumber keeps numbers as their text, so re-encoding never rounds
	// one. check still rejects any past float64's range.
	var object map[string]any

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: not a JSON object", ErrInvalid)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: data after the object", ErrInvalid)
	}

	if err := check(object, 1); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(object); err != nil {
		return nil, fmt.Errorf("%w: encoding: %w", ErrInvalid, err)
	}

	// Some characters are escaped, so the result can be longer than what
	// the task wrote.
	encoded := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(encoded) > MaxBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrInvalid, MaxBytes)
	}

	return encoded, nil
}

// check checks a decoded result value at depth (the top-level object is 1)
// for what the store or the API can't hold. jsonb can't hold a NUL (JSON's
// \u0000 escape) in a string or key, which would otherwise come back from the
// database as a retryable internal error. The API returns results as
// Structs, whose numbers are float64s, so a number past float64's range
// would make the task unreadable, and so would one that underflows to 0,
// which Postgres rejects as "value overflows numeric format". Postgres also
// rejects a number whose scale (see scale) is past maxScale or whose
// exponent is past maxExponent in either direction, even a zero's; scale
// counts such an exponent as past maxScale. Protobuf clients limit nesting
// too, hence maxDepth.
func check(v any, depth int) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) {
			return errors.New("NUL character in a string or key")
		}
	case json.Number:
		f, err := v.Float64()
		if err != nil || (f == 0 && !isZero(v)) || scale(v) > maxScale {
			return errors.New("number out of range")
		}
	case []any:
		if depth > maxDepth {
			return fmt.Errorf("nested over %d levels", maxDepth)
		}

		for _, e := range v {
			if err := check(e, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		if depth > maxDepth {
			return fmt.Errorf("nested over %d levels", maxDepth)
		}

		for k, e := range v {
			if strings.ContainsRune(k, 0) {
				return errors.New("NUL character in a string or key")
			}

			if err := check(e, depth+1); err != nil {
				return err
			}
		}
	}

	return nil
}

// isZero reports whether n's literal is zero: no non-zero digit in its
// mantissa, whatever its exponent.
func isZero(n json.Number) bool {
	mantissa, _, _ := strings.Cut(strings.ToLower(n.String()), "e")

	return strings.Trim(mantissa, "-0.") == ""
}

// exponentTooBig reports whether n's exponent is past what Postgres's
// numeric takes in either direction, or too large to read as an int.
func exponentTooBig(n json.Number) bool {
	_, exp, _ := strings.Cut(strings.ToLower(n.String()), "e")
	if exp == "" {
		return false
	}

	e, err := strconv.Atoi(exp)

	return err != nil || e > maxExponent || e < -maxExponent
}

// scale returns the digits n has after the decimal point once its exponent
// is applied, floored at 0. Postgres's numeric keeps the written scale,
// trailing zeros included. An exponent too large to read, or past
// maxExponent (so the arithmetic can't overflow), counts as the largest
// scale.
func scale(n json.Number) int {
	if exponentTooBig(n) {
		return math.MaxInt
	}

	mantissa, exp, _ := strings.Cut(strings.ToLower(n.String()), "e")

	digits := 0
	if _, frac, ok := strings.Cut(mantissa, "."); ok {
		digits = len(frac)
	}

	e := 0
	if exp != "" {
		e, _ = strconv.Atoi(exp) // checked by exponentTooBig
	}

	return max(digits-e, 0)
}
