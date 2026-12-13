package sitehealth

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxChecks bounds how many checks one health report may carry.
	MaxChecks = 32

	// MaxReasonChars bounds a check's reason, in characters.
	MaxReasonChars = 256

	// MonitorCheck is the reserved check the operator sends, alone and
	// Unknown, when the monitor is stale or hasn't reported. The monitor
	// never sends it.
	MonitorCheck = "monitor"

	// The states a check, and so a site, can be in. Their values are the
	// strings stored in Postgres and carried across Temporal.
	Unknown   State = "UNKNOWN"
	Healthy   State = "HEALTHY"
	Degraded  State = "DEGRADED"
	Unhealthy State = "UNHEALTHY"
)

var (
	// ErrInvalid means a health report breaks one of the report rules; the
	// wrapping error says which.
	ErrInvalid = errors.New("invalid site health")

	checkName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
)

type (
	// State is a check's or a site's health.
	State string

	// Check is one check's result. Reason is a fixed string per outcome,
	// never an address, hostname, or raw error.
	Check struct {
		Name   string `json:"name"`
		State  State  `json:"state"`
		Reason string `json:"reason"`
	}
)

// States returns every state, Unknown first, then from best to worst. Each
// call returns a new slice.
func States() []State {
	return []State{Unknown, Healthy, Degraded, Unhealthy}
}

// Overall is a site's state given its checks: the worst of the checks that
// aren't Unknown, or Unknown when every check is (or there are none). Unknown
// means a check couldn't be evaluated, such as one needing a Prometheus the
// site doesn't have, so it doesn't hide what the other checks saw.
func Overall(checks []Check) State {
	worst := Unknown
	for _, c := range checks {
		if severity(c.State) > severity(worst) {
			worst = c.State
		}
	}
	return worst
}

// Validate checks a health report: from 1 to MaxChecks checks, each with a
// valid, unique name, a known state, and a reason of at most MaxReasonChars
// characters of valid UTF-8 with no NUL, which Postgres can't store.
// MonitorCheck may only appear alone and Unknown.
// Every error wraps ErrInvalid.
func Validate(checks []Check) error {
	if len(checks) == 0 {
		return fmt.Errorf("%w: no checks", ErrInvalid)
	}
	if len(checks) > MaxChecks {
		return fmt.Errorf("%w: %d checks, at most %d allowed", ErrInvalid, len(checks), MaxChecks)
	}

	seen := make(map[string]bool, len(checks))
	for _, c := range checks {
		if !checkName.MatchString(c.Name) {
			return fmt.Errorf("%w: check name %q must match %s", ErrInvalid, c.Name, checkName)
		}
		if seen[c.Name] {
			return fmt.Errorf("%w: check %q appears more than once", ErrInvalid, c.Name)
		}
		seen[c.Name] = true

		if !c.State.Valid() {
			return fmt.Errorf("%w: check %q has an invalid state %q", ErrInvalid, c.Name, c.State)
		}
		// Postgres's text type rejects NUL and invalid UTF-8.
		if strings.ContainsRune(c.Reason, 0) || !utf8.ValidString(c.Reason) {
			return fmt.Errorf("%w: check %q has a reason that isn't valid text", ErrInvalid, c.Name)
		}
		if n := utf8.RuneCountInString(c.Reason); n > MaxReasonChars {
			return fmt.Errorf("%w: check %q has a reason of %d characters, at most %d allowed",
				ErrInvalid, c.Name, n, MaxReasonChars)
		}
	}

	if seen[MonitorCheck] {
		if len(checks) > 1 {
			return fmt.Errorf("%w: the %q check must be sent alone", ErrInvalid, MonitorCheck)
		}
		if checks[0].State != Unknown {
			return fmt.Errorf("%w: the %q check must be unknown", ErrInvalid, MonitorCheck)
		}
	}
	return nil
}

// SameStates reports whether a and b hold the same checks in the same
// states, whatever their order and reasons: whether a change between them is
// one to record. nil means monitoring is off, so it's the same only as nil.
func SameStates(a, b []Check) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	states := make(map[string]State, len(a))
	for _, c := range a {
		states[c.Name] = c.State
	}
	for _, c := range b {
		if s, ok := states[c.Name]; !ok || s != c.State {
			return false
		}
	}
	return true
}

// Valid reports whether s is one of States.
func (s State) Valid() bool {
	return severity(s) >= 0
}

// severity orders states for Overall: Unknown lowest, so any evaluated
// check outranks it, then from best to worst. It's -1 for anything else.
func severity(s State) int {
	switch s {
	case Unknown:
		return 0
	case Healthy:
		return 1
	case Degraded:
		return 2
	case Unhealthy:
		return 3
	default:
		return -1
	}
}
