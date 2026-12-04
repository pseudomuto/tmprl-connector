// Package sitecreds reads a Site's credentials Secret, which both the Site
// and Task reconcilers need: the Site's to send heartbeats and renew its
// certificate, the Task's to report the Site's tasks.
package sitecreds

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pseudomuto/tmprl-connector/operator/api/v1alpha1"
	"github.com/pseudomuto/tmprl-connector/operator/internal/dataplane"
)

// InvalidError marks a missing or unusable credentials Secret, which is the
// user's to fix rather than an error to retry.
type InvalidError struct{ error }

// Load reads and parses site's credentials Secret from namespace (the
// operator's). An error wrapping an InvalidError means the Secret is missing
// or unusable; any other error is the API server's. It doesn't check the
// credentials are for site: callers compare Credentials.SiteID themselves.
func Load(ctx context.Context, c client.Reader, namespace string,
	site *v1alpha1.Site) (*corev1.Secret, *dataplane.Credentials, error) {
	key := types.NamespacedName{Namespace: namespace, Name: site.Spec.CredentialsSecretName}

	var secret corev1.Secret
	if err := c.Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, InvalidError{fmt.Errorf("secret %s not found", key)}
		}
		return nil, nil, fmt.Errorf("reading Secret %s: %w", key, err)
	}

	creds, err := dataplane.ParseCredentials(
		secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey], secret.ResourceVersion)
	if err != nil {
		return nil, nil, InvalidError{fmt.Errorf("secret %s: %w", key, err)}
	}

	return &secret, creds, nil
}

// IsInvalid reports whether err means the credentials Secret is missing or
// unusable.
func IsInvalid(err error) bool {
	_, ok := errors.AsType[InvalidError](err)
	return ok
}

// Unwrap returns the underlying error.
func (e InvalidError) Unwrap() error { return e.error }
