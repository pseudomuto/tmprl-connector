package dataplane_test

import (
	"encoding/pem"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

func TestParseCredentials(t *testing.T) {
	t.Parallel()

	root := identitytest.NewRoot(t, "root")
	issuing := root.NewIssuingCA(t, "issuing")
	siteCert, siteKey := identitytest.KeyPairPEM(t, issuing.IssueSite(t, "acmeco", "edge-1"))
	_, otherKey := identitytest.KeyPairPEM(t, issuing.IssueSite(t, "acmeco", "edge-2"))
	expiredCert, expiredKey := identitytest.KeyPairPEM(t, issuing.IssueExpiredSite(t, "acmeco", "edge-1"))
	noSiteCert, noSiteKey := identitytest.KeyPairPEM(t,
		issuing.IssueClient(t, "edge-1", identitytest.AccountURI("acmeco")))
	leafOnly, _ := pem.Decode(siteCert)

	creds, err := dataplane.ParseCredentials(siteCert, siteKey, "42")
	require.NoError(t, err)
	require.Equal(t, "acmeco", creds.AccountID)
	require.Equal(t, "edge-1", creds.SiteID)
	require.Equal(t, "42", creds.Version)
	require.NotNil(t, creds.Certificate.Leaf)
	require.Len(t, creds.Certificate.Certificate, 2)
	require.Equal(t, siteCert, creds.CertPEM)
	require.Equal(t, siteKey, creds.KeyPEM)

	tests := []struct {
		name    string
		cert    []byte
		key     []byte
		wantErr string
	}{
		{name: "no certificate", key: siteKey, wantErr: "tls.crt"},
		{name: "no key", cert: siteCert, wantErr: "tls.key"},
		{name: "a key that doesn't match the leaf", cert: siteCert, key: otherKey, wantErr: "doesn't match"},
		{
			name:    "a chain without the issuing CA",
			cert:    pem.EncodeToMemory(leafOnly),
			key:     siteKey,
			wantErr: "want the leaf, then the issuing CA",
		},
		{name: "an expired leaf", cert: expiredCert, key: expiredKey, wantErr: "expired"},
		{name: "a leaf without a site", cert: noSiteCert, key: noSiteKey, wantErr: "tmprl://sites/<id>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := dataplane.ParseCredentials(tt.cert, tt.key, "1")
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestRenewDue(t *testing.T) {
	t.Parallel()

	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	issuing := identitytest.NewRoot(t, "root").NewIssuingCA(t, "issuing")
	certPEM, keyPEM := identitytest.KeyPairPEM(t,
		issuing.IssueSiteValidFor(t, "acmeco", "edge-1", start, start.Add(3*time.Hour)))

	creds, err := dataplane.ParseCredentials(certPEM, keyPEM, "1")
	require.NoError(t, err)
	require.True(t, creds.RenewDue().Equal(start.Add(2*time.Hour)), "due at %v", creds.RenewDue())
}
