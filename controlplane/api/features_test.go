package api_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/accounts/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/identity/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/identityadmin/v1"
	_ "github.com/pseudomuto/tmprl-connector/controlplane/api/serviceaccounts/v1"
)

// strictVisibility matches the option on a line of its own, so a commented
// out copy doesn't count.
var strictVisibility = regexp.MustCompile(`(?m)^option features\.default_symbol_visibility = STRICT;$`)

// TestProtoFilesDeclareFeatures enforces the per-file edition features from
// AGENTS.md. buf can't set feature defaults for a module, so a file that
// leaves one out silently gets the edition's default instead.
//
// Field presence is checked on the descriptor compiled into the Go code,
// since that's what ships. Symbol visibility is a source-retention feature,
// stripped before code generation, so it's checked in the .proto source.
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

			// Files that only declare extensions (validate.proto) have no
			// fields of their own, so presence doesn't apply to them.
			if fd.Messages().Len()+fd.Enums().Len()+fd.Services().Len() == 0 {
				return
			}
			features := fd.Options().(*descriptorpb.FileOptions).GetFeatures()
			require.Equal(t,
				descriptorpb.FeatureSet_IMPLICIT,
				features.GetFieldPresence(),
				"declare option features.field_presence = IMPLICIT;",
			)
		})
	}
}
