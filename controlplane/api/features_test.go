package api_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/caller/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/siteadmin/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/taskkinds/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
)

// strictVisibility matches the option on a line of its own, so a commented
// out copy doesn't count.
var strictVisibility = regexp.MustCompile(`(?m)^option features\.default_symbol_visibility = STRICT;$`)

// TestProtoFilesDeclareFeatures enforces the edition features from AGENTS.md.
// buf can't set feature defaults for a module, so a file that leaves out
// STRICT silently gets the edition's default instead.
//
// Symbol visibility is a source-retention feature, stripped before code
// generation, so it's checked in the .proto source. Field presence is checked
// on the descriptors compiled into the Go code, since that's what ships.
func TestProtoFilesDeclareFeatures(t *testing.T) {
	t.Parallel()

	var paths []string
	err := fs.WalkDir(os.DirFS("."), ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(path) == ".proto" {
			paths = append(paths, path)
		}
		return err
	})
	require.NoError(t, err)
	require.NotEmpty(t, paths)

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			src, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Regexp(t, strictVisibility, string(src),
				"declare option features.default_symbol_visibility = STRICT;",
			)

			fd, err := protoregistry.GlobalFiles.FindFileByPath(path)
			require.NoError(t, err, "add a blank import of %s's Go package to this test", path)

			requireExplicitPresence(t, fd.Messages())
		})
	}
}

// requireExplicitPresence fails if any singular field in msgs, or in messages
// nested in them, has implicit presence. The protos' required rules are
// written for explicit presence, the edition default; an IMPLICIT override,
// at any level, would change what they accept.
func requireExplicitPresence(t *testing.T, msgs protoreflect.MessageDescriptors) {
	t.Helper()

	for i := range msgs.Len() {
		md := msgs.Get(i)
		fields := md.Fields()
		for j := range fields.Len() {
			f := fields.Get(j)
			if f.Cardinality() == protoreflect.Repeated {
				continue
			}
			require.True(t, f.HasPresence(),
				"%s has implicit presence; don't override features.field_presence", f.FullName(),
			)
		}
		requireExplicitPresence(t, md.Messages())
	}
}
