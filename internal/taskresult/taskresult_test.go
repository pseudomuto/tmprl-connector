package taskresult_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
)

const maxBytes = taskresult.MaxBytes

func TestMaxBytes(t *testing.T) {
	t.Parallel()

	require.Equal(t, 262144, taskresult.MaxBytes)
}

func TestNormalize(t *testing.T) {
	t.Parallel()

	// bigObject returns a valid object of exactly size bytes.
	bigObject := func(size int) json.RawMessage {
		const overhead = len(`{"a":""}`)
		return json.RawMessage(`{"a":"` + strings.Repeat("x", size-overhead) + `"}`)
	}

	// nested returns an object nesting depth levels deep, the top-level
	// object included, alternating objects and arrays.
	nested := func(depth int) json.RawMessage {
		v := "1"
		for level := depth; level >= 1; level-- {
			if level%2 == 1 {
				v = `{"a":` + v + `}`
			} else {
				v = "[" + v + "]"
			}
		}

		return json.RawMessage(v)
	}

	// pair is a result holding the escaped surrogate pair for U+1F600, built
	// with a real backslash so the decoder combines the pair.
	bs := string(rune(92))
	pair := `{"a":"` + bs + `ud83d` + bs + `ude00 <&>"}`
	require.Contains(t, pair, bs+"ud83d"+bs+"ude00")

	// zeros returns n zeros.
	zeros := func(n int) string { return strings.Repeat("0", n) }

	accepted := []struct {
		name string
		raw  string
		want string
	}{
		{name: "an empty object", raw: `{}`, want: `{}`},
		{name: "an object of exactly 256 KiB", raw: string(bigObject(maxBytes)), want: string(bigObject(maxBytes))},
		{name: "nesting of exactly 64 levels", raw: string(nested(64)), want: string(nested(64))},
		{name: "the largest float64", raw: `{"a":1.7976931348623157e308}`, want: `{"a":1.7976931348623157e308}`},
		{name: "an escaped character other than NUL", raw: `{"a\u0001":"\u0001"}`, want: `{"a\u0001":"\u0001"}`},
		{name: "an escaped backslash before u0000", raw: `{"a":"\\u0000"}`, want: `{"a":"\\u0000"}`},
		{name: "a number past float64 precision keeps every digit", raw: `{"n":9007199254740993}`, want: `{"n":9007199254740993}`},
		{name: "a trailing zero in a number is kept", raw: `{"n":1.50}`, want: `{"n":1.50}`},
		{name: "zero literals", raw: `{"a":0,"b":0.0,"c":-0.0,"d":0e5,"e":0.000}`, want: `{"a":0,"b":0.0,"c":-0.0,"d":0e5,"e":0.000}`},
		{name: "a zero with a scale of 16383 from an exponent", raw: `{"n":0e-16383}`, want: `{"n":0e-16383}`},
		{name: "a zero with a scale of 16383 from a fraction", raw: `{"n":0.` + zeros(16383) + `}`, want: `{"n":0.` + zeros(16383) + `}`},
		{name: "a zero with a scale of 16383 from both", raw: `{"n":0.0e-16382}`, want: `{"n":0.0e-16382}`},
		{name: "a 16383 digit fraction", raw: `{"n":1.` + zeros(16382) + `1}`, want: `{"n":1.` + zeros(16382) + `1}`},
		{name: "a zero with the largest exponent Postgres takes", raw: `{"n":0e1073741823}`, want: `{"n":0e1073741823}`},
		{name: "the smallest subnormal", raw: `{"n":4.9e-324}`, want: `{"n":4.9e-324}`},
		{name: "a lone surrogate in a value becomes U+FFFD", raw: `{"a":"x\ud800y"}`, want: "{\"a\":\"x\ufffdy\"}"},
		{
			name: "lone surrogates in a key and an array become U+FFFD",
			raw:  `{"k\udc00":[1,"\ud83d"]}`,
			want: "{\"k\ufffd\":[1,\"\ufffd\"]}",
		},
		{name: "a valid surrogate pair is decoded and HTML isn't escaped", raw: pair, want: "{\"a\":\"\U0001F600 <&>\"}"},
		{name: "surrounding whitespace is dropped", raw: " {\"a\": 1}\n", want: `{"a":1}`},
	}

	for _, tt := range accepted {
		t.Run(tt.name+" is accepted", func(t *testing.T) {
			t.Parallel()

			got, err := taskresult.Normalize(json.RawMessage(tt.raw))
			require.NoError(t, err)
			require.Equal(t, tt.want, string(got))
		})
	}

	rejected := []struct {
		name string
		raw  string
	}{
		{name: "an empty input", raw: ``},
		{name: "an array", raw: `[1,2]`},
		{name: "a string", raw: `"x"`},
		{name: "null", raw: `null`},
		{name: "not JSON", raw: `{`},
		{name: "an object over 256 KiB", raw: string(bigObject(maxBytes + 1))},
		{name: "a NUL escape in a string", raw: `{"a":"x\u0000y"}`},
		{name: "a NUL escape in a key", raw: `{"a\u0000":1}`},
		{name: "a NUL escape in a nested key", raw: `{"a":[{"b\u0000":1}]}`},
		{name: "a number that underflows float64", raw: `{"n":1e-400}`},
		{name: "a negative number that underflows float64", raw: `{"n":-1e-400}`},
		{name: "a nested number that underflows float64", raw: `{"a":[{"n":0.5e-99999}]}`},
		{name: "a number Postgres can't store", raw: `{"n":1e-16384}`},
		{name: "a zero with an exponent one past Postgres's", raw: `{"n":0e1073741824}`},
		{name: "a zero with a negative exponent past Postgres's", raw: `{"n":0e-1073741824}`},
		{name: "a zero with the largest int exponent", raw: `{"n":0e9223372036854775807}`},
		{name: "a negative zero with the largest int exponent", raw: `{"n":-0e9223372036854775807}`},
		{name: "a zero with the smallest int exponent", raw: `{"n":0e-9223372036854775808}`},
		{name: "a zero fraction with a near smallest int exponent", raw: `{"n":0.0e-9223372036854775807}`},
		{name: "a zero with an exponent past an int", raw: `{"n":0e99999999999999999999}`},
		{name: "a zero with a scale of 16384 from an exponent", raw: `{"n":0e-16384}`},
		{name: "a zero with a scale of 16384 from a fraction", raw: `{"n":0.` + zeros(16384) + `}`},
		{name: "a zero with a scale of 16384 from both", raw: `{"n":0.0e-16383}`},
		{name: "a 16384 digit fraction", raw: `{"n":1.` + zeros(16383) + `1}`},
		{name: "a long fraction in front of a small exponent", raw: `{"n":4.9` + zeros(16400) + `e-324}`},
		{name: "a long zero fraction", raw: `{"n":0.` + zeros(16400) + `}`},
		{name: "a long fraction", raw: `{"n":1.` + zeros(16400) + `1}`},
		{name: "a number past float64's range", raw: `{"n":1e400}`},
		{name: "a negative number past float64's range", raw: `{"n":-1e400}`},
		{name: "a nested number with a huge exponent", raw: `{"a":[{"n":1e200000}]}`},
		{name: "a nested number past float64's range", raw: `{"a":{"b":[-1e309]}}`},
		{name: "nesting of 65 levels", raw: string(nested(65))},
		{name: "nesting of 66 levels", raw: string(nested(66))},
		{name: "a second object after a space", raw: `{"a":1} {"b":2}`},
		{name: "a stray character after the object", raw: `{"a":1}x`},
		{name: "a second object with no space", raw: `{"a":1}{}`},
	}

	for _, tt := range rejected {
		t.Run(tt.name+" is invalid", func(t *testing.T) {
			t.Parallel()

			got, err := taskresult.Normalize(json.RawMessage(tt.raw))
			require.ErrorIs(t, err, taskresult.ErrInvalid)
			require.Nil(t, got)
		})
	}

	t.Run("a result that grows past 256 KiB when re-encoded is invalid", func(t *testing.T) {
		t.Parallel()

		// U+2028 is 3 bytes raw but re-encodes as a 6 byte escape.
		raw := `{"a":"` + strings.Repeat("\u2028", (maxBytes-8)/3) + `"}`
		require.LessOrEqual(t, len(raw), maxBytes)

		_, err := taskresult.Normalize(json.RawMessage(raw))
		require.ErrorIs(t, err, taskresult.ErrInvalid)
	})

	t.Run("an out of range number is named in the reason", func(t *testing.T) {
		t.Parallel()

		_, err := taskresult.Normalize(json.RawMessage(`{"n":1e-400}`))
		require.ErrorContains(t, err, "number out of range")
	})

	t.Run("an invalid result explains why", func(t *testing.T) {
		t.Parallel()

		_, err := taskresult.Normalize(json.RawMessage(`[1]`))
		require.ErrorContains(t, err, "not a JSON object")
	})
}
