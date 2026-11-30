package identity

import (
	"fmt"
	"regexp"
)

// maxSiteIDLength is the DNS label limit, so a site ID fits anywhere
// Kubernetes takes a label-shaped name.
const maxSiteIDLength = 63

// siteIDPattern is a DNS label (RFC 1123): lowercase letters, digits, and
// hyphens, not starting or ending with a hyphen.
var siteIDPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidateSiteID reports whether id is a well-formed site ID: a DNS label of
// 1 to 63 lowercase letters, digits, and hyphens, not starting or ending with
// a hyphen.
//
// Every site ID taken from a client certificate must pass this check.
func ValidateSiteID(id string) error {
	if len(id) > maxSiteIDLength || !siteIDPattern.MatchString(id) {
		return fmt.Errorf(
			"invalid service account name %q: want a DNS label of 1 to %d lowercase letters, digits, and hyphens",
			id, maxSiteIDLength,
		)
	}

	return nil
}
