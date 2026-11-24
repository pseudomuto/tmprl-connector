package identity_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestValidateServiceAccountName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sa      string
		wantErr bool
	}{
		{name: "letters only", sa: "controller"},
		{name: "letters, digits, and hyphens", sa: "tmprl-controller-2"},
		{name: "single char", sa: "a"},
		{name: "starts with a digit", sa: "1controller"},
		{name: "63 chars", sa: strings.Repeat("a", 63)},
		{name: "empty", sa: "", wantErr: true},
		{name: "64 chars", sa: strings.Repeat("a", 64), wantErr: true},
		{name: "starts with a hyphen", sa: "-controller", wantErr: true},
		{name: "ends with a hyphen", sa: "controller-", wantErr: true},
		{name: "uppercase", sa: "Controller", wantErr: true},
		{name: "dot", sa: "tmprl.controller", wantErr: true},
		{name: "underscore", sa: "tmprl_controller", wantErr: true},
		{name: "slash", sa: "ns/controller", wantErr: true},
		{name: "trailing newline", sa: "controller\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := identity.ValidateServiceAccountName(tt.sa)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
