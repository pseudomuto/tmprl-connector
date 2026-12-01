// Package roots builds the root certificates ctl trusts, shared by the HTTP
// client that talks to the auth endpoint and Dex and the gRPC client that
// talks to the control plane, so both trust the same servers.
package roots

import (
	"crypto/x509"
	"fmt"
	"os"
)

// Pool returns the system roots plus, when caFile isn't empty, the PEM
// certificates in it. A CA file that can't be read or holds no certificates
// is an error, never silently ignored.
func Pool(caFile string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("loading the system root certificates: %w", err)
	}

	if caFile == "" {
		return pool, nil
	}

	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("reading CA file: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA file %s has no PEM certificates", caFile)
	}

	return pool, nil
}
