package identity

import (
	"fmt"
	"regexp"
)

// maxServiceAccountNameLength matches the DNS label limit that Kubernetes
// uses for ServiceAccount names.
const maxServiceAccountNameLength = 63

// serviceAccountNamePattern is a DNS label (RFC 1123): lowercase letters,
// digits, and hyphens, not starting or ending with a hyphen.
var serviceAccountNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidateServiceAccountName reports whether name is a well-formed service
// account name: a DNS label of 1 to 63 lowercase letters, digits, and
// hyphens, not starting or ending with a hyphen. That's the same rule as
// Kubernetes ServiceAccount names, so a controller can use its own.
//
// Every service account name taken from a client certificate must pass this
// check.
func ValidateServiceAccountName(name string) error {
	if len(name) > maxServiceAccountNameLength || !serviceAccountNamePattern.MatchString(name) {
		return fmt.Errorf(
			"invalid service account name %q: want a DNS label of 1 to %d lowercase letters, digits, and hyphens",
			name, maxServiceAccountNameLength,
		)
	}

	return nil
}
