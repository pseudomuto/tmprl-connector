package identity

import (
	"crypto/rand"
	"fmt"
	"regexp"
)

const (
	// PlatformAccountID is the account that owns the control plane itself.
	// Admins of it, and only they, are global admins (RoleGlobalAdmin). It's
	// reserved: NewAccountID makes accountIDLength-character IDs, so it can
	// never generate this one.
	PlatformAccountID = "platform"

	// accountIDLength is the length of IDs from NewAccountID. Validation
	// accepts the wider min..max range, so it can grow without invalidating
	// existing IDs.
	accountIDLength    = 5
	minAccountIDLength = 5
	maxAccountIDLength = 20

	accountIDLetters      = "abcdefghijklmnopqrstuvwxyz"
	accountIDAlphanumeric = accountIDLetters + "0123456789"
)

// accountIDPattern is the one account ID format. The accounts.v1 account_id
// proto rule must accept the same IDs, which
// FuzzAccountIDRuleMatchesIdentity checks.
var accountIDPattern = regexp.MustCompile(
	fmt.Sprintf(`^[a-z][a-z0-9]{%d,%d}$`, minAccountIDLength-1, maxAccountIDLength-1),
)

// NewAccountID returns a random account ID: a lowercase letter followed by
// lowercase letters and digits, drawn uniformly from crypto/rand. IDs are short
// enough that collisions are possible, so callers must check for an existing
// account with the same ID and retry.
func NewAccountID() string {
	id := make([]byte, accountIDLength)
	id[0] = randomChar(accountIDLetters)
	for i := 1; i < len(id); i++ {
		id[i] = randomChar(accountIDAlphanumeric)
	}

	return string(id)
}

// ValidateAccountID reports whether id is a well-formed account ID: 5 to 20
// lowercase ASCII letters and digits, starting with a letter. Every account ID
// the control plane accepts, whether from a request or a certificate, must
// pass this check.
func ValidateAccountID(id string) error {
	if !accountIDPattern.MatchString(id) {
		return fmt.Errorf(
			"invalid account ID %q: want %d to %d lowercase letters and digits, starting with a letter",
			id, minAccountIDLength, maxAccountIDLength,
		)
	}

	return nil
}

// randomChar returns a uniformly random byte from alphabet, which must have at
// most 256 entries. Bytes at or above the largest multiple of len(alphabet)
// are rejected so the modulo doesn't favor the start of the alphabet.
func randomChar(alphabet string) byte {
	limit := 256 - 256%len(alphabet)
	var b [1]byte
	for {
		// crypto/rand.Read never returns an error; it crashes the program
		// if the system's randomness source fails.
		_, _ = rand.Read(b[:])
		if int(b[0]) < limit {
			return alphabet[int(b[0])%len(alphabet)]
		}
	}
}
