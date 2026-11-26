package server_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/testr"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
	"github.com/pseudomuto/tmprl-connector/internal/server"
	"github.com/pseudomuto/tmprl-connector/internal/server/servertest"
)

func TestNewCertificateIssuer(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	certFile, keyFile := env.IssuingCAFiles(t)

	tests := []struct {
		name              string
		certFile, keyFile string
		wantIssuer        bool
		wantErr           string
	}{
		{name: "neither file disables issuance"},
		{name: "both files enable issuance", certFile: certFile, keyFile: keyFile, wantIssuer: true},
		{name: "a certificate without a key is an error", certFile: certFile, wantErr: "must be set together"},
		{name: "a key without a certificate is an error", keyFile: keyFile, wantErr: "must be set together"},
		{
			name:     "a missing file is an error",
			certFile: filepath.Join(t.TempDir(), "missing.pem"),
			keyFile:  keyFile,
			wantErr:  "loading service account issuing CA",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issuer, err := server.NewCertificateIssuer(tt.certFile, tt.keyFile, 0)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantIssuer, issuer != nil)
		})
	}
}

func TestCertificateSigner(t *testing.T) {
	t.Parallel()

	env := servertest.NewEnv(t)
	caCert, caKey := env.IssuingCAFiles(t)
	issuer, err := server.NewCertificateIssuer(caCert, caKey, 0)
	require.NoError(t, err)

	denylist, err := identity.NewDenylist(
		writeFile(t, "denied.txt", "service-account acmeco/revoked\naccount globex\n"), testr.New(t))
	require.NoError(t, err)
	signer := server.NewCertificateSigner(issuer, denylist, testr.New(t))

	// callerContext is an RPC context authenticated as accountID/svc.
	callerContext := func(t *testing.T, accountID string) context.Context {
		leaf := env.Issuing.IssueServiceAccount(t, accountID, "svc").Leaf
		ctx := peer.NewContext(t.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
			VerifiedChains: [][]*x509.Certificate{{leaf, env.Issuing.Cert, env.Root.Cert}},
		}}})
		ctx, err := identity.NewServiceAccountAuthenticator(nil, logr.Discard()).Authenticate(ctx)
		require.NoError(t, err)
		return ctx
	}
	csr, _ := identitytest.NewCSR(t)

	tests := []struct {
		name     string
		ctx      func(*testing.T) context.Context
		sa       string
		csr      []byte
		wantCode codes.Code
		wantURIs []string
	}{
		{
			name:     "signs for the caller's account",
			ctx:      func(t *testing.T) context.Context { return callerContext(t, "acmeco") },
			sa:       "ci",
			csr:      csr,
			wantURIs: []string{"tmprl://accounts/acmeco", "tmprl://service-accounts/ci"},
		},
		{
			name:     "refuses a denied service account",
			ctx:      func(t *testing.T) context.Context { return callerContext(t, "acmeco") },
			sa:       "revoked",
			csr:      csr,
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "refuses a service account in a denied account",
			ctx:      func(t *testing.T) context.Context { return callerContext(t, "globex") },
			sa:       "ci",
			csr:      csr,
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "an invalid CSR is an invalid argument",
			ctx:      func(t *testing.T) context.Context { return callerContext(t, "acmeco") },
			sa:       "ci",
			csr:      []byte("not a csr"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "no tenant is unauthenticated",
			ctx:      func(t *testing.T) context.Context { return t.Context() },
			sa:       "ci",
			csr:      csr,
			wantCode: codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issued, err := signer.Sign(tt.ctx(t), tt.sa, tt.csr)
			if tt.wantCode != codes.OK {
				require.Equal(t, tt.wantCode, status.Code(err), "error: %v", err)
				return
			}
			require.NoError(t, err)

			block, _ := pem.Decode(issued.ChainPEM)
			require.NotNil(t, block, "chain has no PEM certificate")
			leaf, err := x509.ParseCertificate(block.Bytes)
			require.NoError(t, err)

			uris := make([]string, 0, len(leaf.URIs))
			for _, u := range leaf.URIs {
				uris = append(uris, u.String())
			}
			require.Equal(t, tt.wantURIs, uris)
			require.Equal(t, leaf.NotAfter, issued.NotAfter)
		})
	}
}
