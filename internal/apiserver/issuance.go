package apiserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

type (
	// Denylist reports whether a service account is denied, directly or
	// through its account. *identity.Denylist and *identity.TrustStore both
	// satisfy it.
	Denylist interface {
		IsDenied(accountID, name string) bool
	}

	// CertificateSigner signs service account certificates for the services
	// that mint them, applying the checks every minting RPC needs: the
	// identity's account comes from the caller's tenant, never the request,
	// and denied identities are refused.
	CertificateSigner struct {
		issuer   *identity.CertificateIssuer
		denylist Denylist
		logger   logr.Logger
	}
)

// NewCertificateIssuer loads the service account issuing CA from certFile and
// keyFile. It returns nil, and no error, when neither is set, meaning the
// server doesn't issue certificates; setting only one is an error. A zero
// lifetime means DefaultServiceAccountCertLifetime.
func NewCertificateIssuer(certFile, keyFile string, lifetime time.Duration) (*identity.CertificateIssuer, error) {
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("the service account issuing CA's certificate and key files must be set together")
	}
	if certFile == "" {
		return nil, nil
	}

	if lifetime == 0 {
		lifetime = DefaultServiceAccountCertLifetime
	}

	issuer, err := identity.NewCertificateIssuer(certFile, keyFile, lifetime)
	if err != nil {
		return nil, fmt.Errorf("loading service account issuing CA: %w", err)
	}

	return issuer, nil
}

// NewCertificateSigner returns a signer that issues with issuer and refuses
// identities denylist blocks.
func NewCertificateSigner(issuer *identity.CertificateIssuer, denylist Denylist, logger logr.Logger) *CertificateSigner {
	return &CertificateSigner{issuer: issuer, denylist: denylist, logger: logger}
}

// Sign signs a certificate for the service account name in the caller's
// account, for the public key in csr. Authorization (who may get which name)
// is the caller's job; Sign refuses identities the denylist blocks, which
// also covers a caller denied after it connected.
//
// Errors are gRPC status errors: Unauthenticated without a tenant,
// PermissionDenied for a denied identity, InvalidArgument for a bad CSR, and
// Internal otherwise.
func (s *CertificateSigner) Sign(ctx context.Context, name string, csr []byte) (identity.IssuedCertificate, error) {
	t, ok := identity.TenantFromContext(ctx)
	if !ok {
		return identity.IssuedCertificate{}, status.Error(codes.Unauthenticated, "no authenticated tenant")
	}

	if s.denylist.IsDenied(t.AccountID, name) {
		return identity.IssuedCertificate{}, status.Errorf(codes.PermissionDenied,
			"service account %s/%s is denied", t.AccountID, name)
	}

	issued, err := s.issuer.Issue(csr, t.AccountID, name)
	switch {
	case errors.Is(err, identity.ErrInvalidCSR):
		return identity.IssuedCertificate{}, status.Error(codes.InvalidArgument, err.Error())
	case err != nil:
		s.logger.Error(err, "issuing service account certificate", "account", t.AccountID, "serviceAccount", name)
		return identity.IssuedCertificate{}, status.Error(codes.Internal, "issuing certificate failed")
	}

	s.logger.Info("issued service account certificate",
		"account", t.AccountID,
		"serviceAccount", name,
		"issuedByKind", string(t.Principal.Kind),
		"issuedBy", t.Principal.Name,
		"serial", issued.Serial.Text(16),
		"notAfter", issued.NotAfter,
	)

	return issued, nil
}
