package identity_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestValidateAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{name: "letters only", id: "acmeco"},
		{name: "letters and digits", id: "acme123"},
		{name: "5 chars", id: "abcde"},
		{name: "20 chars", id: strings.Repeat("a", 20)},
		{name: "empty", id: "", wantErr: true},
		{name: "4 chars", id: "abcd", wantErr: true},
		{name: "21 chars", id: strings.Repeat("a", 21), wantErr: true},
		{name: "starts with a digit", id: "1abcd", wantErr: true},
		{name: "uppercase", id: "Acmeco", wantErr: true},
		{name: "hyphen", id: "acme-co", wantErr: true},
		{name: "underscore", id: "acme_co", wantErr: true},
		{name: "non-ASCII letter", id: "acmé12", wantErr: true},
		{name: "trailing newline", id: "acmeco\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := identity.ValidateAccountID(tt.id)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestNewAccountID(t *testing.T) {
	t.Parallel()

	const (
		samples = 2000
		letters = "abcdefghijklmnopqrstuvwxyz"
		digits  = "0123456789"
	)

	t.Run("generates valid 5 char IDs", func(t *testing.T) {
		t.Parallel()

		for range samples {
			id := identity.NewAccountID()
			require.Len(t, id, 5)
			require.NoError(t, identity.ValidateAccountID(id))
		}
	})

	t.Run("uses every allowed character", func(t *testing.T) {
		t.Parallel()

		first := make(map[rune]bool)
		rest := make(map[rune]bool)
		for range samples {
			id := identity.NewAccountID()
			for i, c := range id {
				if i == 0 {
					first[c] = true
					continue
				}
				rest[c] = true
			}
		}

		for _, c := range letters {
			require.True(t, first[c], "%q never appeared as the first character", c)
		}
		for _, c := range letters + digits {
			require.True(t, rest[c], "%q never appeared after the first character", c)
		}
	})
}
