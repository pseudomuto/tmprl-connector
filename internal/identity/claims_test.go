package identity_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

func TestValidateIssuerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		issuer  string
		wantErr bool
	}{
		{name: "an https URL is accepted", issuer: "https://accounts.google.com"},
		{name: "an https URL with a path is accepted", issuer: "https://idp.example.com/tenant"},
		{name: "an empty issuer is rejected", issuer: "", wantErr: true},
		{name: "a plain HTTP issuer is rejected", issuer: "http://idp.example.com", wantErr: true},
		{name: "an issuer without a host is rejected", issuer: "https:///tenant", wantErr: true},
		{name: "an issuer with a percent-escaped host is rejected", issuer: "https://%41", wantErr: true},
		{name: "an issuer with user info is rejected", issuer: "https://user@idp.example.com", wantErr: true},
		{name: "an issuer with a query is rejected", issuer: "https://idp.example.com?a=b", wantErr: true},
		{name: "an issuer with a fragment is rejected", issuer: "https://idp.example.com#a", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := identity.ValidateIssuerURL(tt.issuer)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "must be an https URL")
		})
	}
}
