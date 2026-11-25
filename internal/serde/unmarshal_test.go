package serde_test

import (
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/serde"
)

var errNoPort = errors.New("port is required")

type (
	config struct {
		Name  string   `yaml:"name"`
		Ports []int    `yaml:"ports"`
		Tags  []string `yaml:"tags"`
	}

	// server has pointer-receiver hooks, like most config types: Default fills
	// Port, and Validate requires it, so validation only passes if Default ran
	// first.
	server struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`

		calls    []string
		hostSeen string // Host as Default found it
	}

	// strictServer validates without defaulting, so a missing port fails.
	strictServer struct {
		Port int `yaml:"port"`
	}
)

func TestUnmarshalDecodesIntoT(t *testing.T) {
	t.Parallel()

	got, err := serde.Unmarshal[config](strings.NewReader("name: acme\nports: [80, 443]\ntags: [a, b]\n"))

	require.NoError(t, err)
	require.Equal(t, &config{Name: "acme", Ports: []int{80, 443}, Tags: []string{"a", "b"}}, got)
}

func TestUnmarshalParsesURLs(t *testing.T) {
	t.Parallel()

	type endpoints struct {
		Value   url.URL  `yaml:"value"`
		Pointer *url.URL `yaml:"pointer"`
	}

	got, err := serde.Unmarshal[endpoints](strings.NewReader(
		"value: https://idp.example.com/acme?x=1\npointer: postgres://db.example.com:5432/tmprl\n"))

	require.NoError(t, err)
	require.Equal(t, "https", got.Value.Scheme)
	require.Equal(t, "idp.example.com", got.Value.Host)
	require.Equal(t, "/acme", got.Value.Path)
	require.Equal(t, "x=1", got.Value.RawQuery)
	require.NotNil(t, got.Pointer)
	require.Equal(t, "postgres://db.example.com:5432/tmprl", got.Pointer.String())
}

func TestUnmarshalReportsFailures(t *testing.T) {
	t.Parallel()

	type endpoint struct {
		URL url.URL `yaml:"url"`
	}
	readErr := errors.New("disk on fire")

	tests := []struct {
		name    string
		input   io.Reader
		wantIs  error    // when set, the error must wrap it
		wantMsg []string // substrings the error must contain
	}{
		{
			name:    "an unparseable URL names the value",
			input:   strings.NewReader("url: 'http://[::1'\n"),
			wantMsg: []string{"invalid url", `"http://[::1"`},
		},
		{
			name:   "a failed read is returned",
			input:  iotest.ErrReader(readErr),
			wantIs: readErr,
		},
		{
			name:    "an empty document is rejected",
			input:   strings.NewReader(""),
			wantMsg: []string{"serde_test.endpoint", "empty"},
		},
		{
			name:    "a document with only comments is rejected",
			input:   strings.NewReader("# url: https://example.com\n"),
			wantMsg: []string{"serde_test.endpoint", "empty"},
		},
		{
			name:    "an unknown key is rejected, naming it",
			input:   strings.NewReader("url: https://example.com\nurll: typo\n"),
			wantMsg: []string{"urll"},
		},
		{
			name:    "invalid YAML names the target type",
			input:   strings.NewReader("url: [unclosed\n"),
			wantMsg: []string{"serde_test.endpoint"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := serde.Unmarshal[endpoint](tt.input)

			require.Error(t, err)
			require.Nil(t, got)
			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
			for _, msg := range tt.wantMsg {
				require.ErrorContains(t, err, msg)
			}
		})
	}
}

func TestUnmarshalDefaultsThenValidates(t *testing.T) {
	t.Parallel()

	got, err := serde.Unmarshal[server](strings.NewReader("host: example.com\n"))

	require.NoError(t, err)
	require.Equal(t, 8443, got.Port)
	require.Equal(t, []string{"Default", "Validate"}, got.calls)
}

func TestUnmarshalDefaultsAfterDecoding(t *testing.T) {
	t.Parallel()

	got, err := serde.Unmarshal[server](strings.NewReader("host: example.com\nport: 9000\n"))

	require.NoError(t, err)
	require.Equal(t, "example.com", got.hostSeen, "Default ran before the document was decoded")
	require.Equal(t, 9000, got.Port)
}

func TestUnmarshalReturnsValidationFailures(t *testing.T) {
	t.Parallel()

	// strictServer's Validate has a value receiver, which Unmarshal must find
	// too.
	got, err := serde.Unmarshal[strictServer](strings.NewReader("port: 0\n"))

	require.Nil(t, got)
	require.ErrorIs(t, err, errNoPort)
	require.ErrorContains(t, err, "serde_test.strictServer")
}

func (s *server) Default() {
	s.calls = append(s.calls, "Default")
	s.hostSeen = s.Host
	if s.Port == 0 {
		s.Port = 8443
	}
}

func (s *server) Validate() error {
	s.calls = append(s.calls, "Validate")
	if s.Port == 0 {
		return errNoPort
	}

	return nil
}

func (s strictServer) Validate() error {
	if s.Port == 0 {
		return errNoPort
	}

	return nil
}
