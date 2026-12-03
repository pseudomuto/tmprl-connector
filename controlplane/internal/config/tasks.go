package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/pseudomuto/go/validate"
)

// digestPattern is the rule every task image must pass: pinned by digest,
// as tasks.NewRegistry also requires. It's repeated here because tasks
// can't be imported (it imports store, which imports config).
var digestPattern = regexp.MustCompile(`^.+@sha256:[0-9a-f]{64}$`)

// Tasks configures the task kinds the control plane can create (key tasks).
// It's optional: without it, no kind is available, so global admins can't
// create tasks.
type Tasks struct {
	// Images maps a task kind's name to the image its Jobs run, pinned by
	// digest (key images, e.g. noop: registry.example.com/noop@sha256:...).
	// A kind without an image isn't available. A name that isn't a known
	// kind fails startup, when the server builds its registry.
	Images map[string]string `yaml:"images"`
}

// Validate checks t and reports every problem at once, as a validate.Errors
// whose paths are the YAML keys (images.<kind>): every image must be pinned
// by digest.
func (t *Tasks) Validate() error {
	rules := make([]validate.Rule, 0, len(t.Images))
	for _, name := range slices.Sorted(maps.Keys(t.Images)) {
		rules = append(rules, validate.Field(name, t.Images[name], pinnedByDigest()))
	}

	return validate.Validate("", validate.Group("images", rules...))
}

// pinnedByDigest checks that an image is pinned by digest.
func pinnedByDigest() validate.Check[string] {
	return func(image string) error {
		if !digestPattern.MatchString(image) {
			return fmt.Errorf("%q must be pinned by digest (repo@sha256:<64 lowercase hex>)", image)
		}

		return nil
	}
}
