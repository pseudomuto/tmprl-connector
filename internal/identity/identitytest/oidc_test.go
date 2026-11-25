package identitytest_test

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

func TestCAFileTrustsTheIssuers(t *testing.T) {
	t.Parallel()

	a, b := identitytest.NewIssuer(t), identitytest.NewIssuer(t)
	pem, err := os.ReadFile(identitytest.CAFile(t, a, b))
	require.NoError(t, err)

	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(pem), "no PEM certificates in the CA file")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}

	for _, iss := range []*identitytest.Issuer{a, b} {
		resp, err := client.Get(iss.URL + "/.well-known/openid-configuration")
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
}
