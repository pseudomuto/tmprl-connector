package temporalconn

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Credentials returns the contents of the credential named name (one of
// taskruntime's File keys) and whether it's set. A credential that isn't set
// isn't an error; one that can't be read is. A nil Credentials has nothing
// set.
type Credentials func(name string) ([]byte, bool, error)

// DirCredentials reads credentials from files named for their keys in dir,
// as the operator mounts them into a task. An empty dir has nothing set.
func DirCredentials(dir string) Credentials {
	return func(name string) ([]byte, bool, error) {
		if dir == "" {
			return nil, false, nil
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, false, nil
		case err != nil:
			return nil, false, fmt.Errorf("reading %s: %w", name, err)
		}
		return b, true, nil
	}
}

// MapCredentials reads credentials from m, such as a Secret's data. A key
// that's present is set even when its value is empty, exactly like an empty
// file, so an empty token fails the same way from either source.
func MapCredentials(m map[string][]byte) Credentials {
	return func(name string) ([]byte, bool, error) {
		b, ok := m[name]
		return b, ok, nil
	}
}

// read returns the credential name from c, treating a nil c as empty.
func (c Credentials) read(name string) ([]byte, bool, error) {
	if c == nil {
		return nil, false, nil
	}
	return c(name)
}

// token returns the trimmed bearer token in name and whether it's set. One
// with no token in it is an error, since sending an empty bearer would fail
// every call in a way that hides the cause.
func (c Credentials) token(name string) (string, bool, error) {
	b, ok, err := c.read(name)
	if err != nil || !ok {
		return "", false, err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", false, fmt.Errorf("%s is empty", name)
	}
	return tok, true, nil
}
