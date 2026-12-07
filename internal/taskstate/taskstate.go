package taskstate

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/pseudomuto/tmprl-connector/internal/taskresult"
)

const (
	// MaxReasonChars bounds a report's reason, in characters.
	MaxReasonChars = 1024

	// The states a task moves through. Their values are the strings stored
	// in Postgres and carried across Temporal.
	Blocked   State = "BLOCKED"
	Pending   State = "PENDING"
	Accepted  State = "ACCEPTED"
	Running   State = "RUNNING"
	Succeeded State = "SUCCEEDED"
	Failed    State = "FAILED"
	Cancelled State = "CANCELLED"
	Expired   State = "EXPIRED"
)

// The phases states group into. They get their own block so Unknown is zero.
const (
	Unknown   Phase = iota // not a State this package knows
	Waiting                // BLOCKED, PENDING: the control plane's to evaluate and expire
	Delivered              // ACCEPTED, RUNNING: with the site, which must keep reporting
	Finished               // SUCCEEDED, FAILED, CANCELLED, EXPIRED: never changes again
)

var (
	// ErrInvalidReport means a Report can't be recorded whatever the task's
	// state: it isn't of a reportable state, its reason is too long or isn't
	// valid text, or its result is invalid or comes with a state that can't
	// have one.
	ErrInvalidReport = errors.New("invalid task report")

	// ErrInvalidTransition means a task isn't in a state the requested
	// change can start from, or the change isn't one the rules allow.
	ErrInvalidTransition = errors.New("invalid task state transition")
)

type (
	// State is where a task is in its life. Its values are the strings
	// stored in Postgres and carried across Temporal, so a State is
	// wire-compatible with plain strings.
	State string

	// Phase groups states by who holds the task.
	Phase int

	// Report is a site's report on a task.
	Report struct {
		State  State
		Reason string
		Result []byte
	}
)

// All returns every State, in schema order, as a fresh slice. It exists for
// tests that pin other encodings (the schema CHECK, SQL literals, proto enum
// maps).
func All() []State {
	return []State{Blocked, Pending, Accepted, Running, Succeeded, Failed, Cancelled, Expired}
}

// CapReason makes reason safe to send: valid UTF-8, no NULs, at most
// MaxReasonChars characters. Senders use it so Validate never refuses a
// reason they produced.
func CapReason(reason string) string {
	reason = strings.ReplaceAll(strings.ToValidUTF8(reason, "�"), "\x00", "")
	if runes := []rune(reason); len(runes) > MaxReasonChars {
		reason = string(runes[:MaxReasonChars])
	}

	return reason
}

// Phase returns s's phase, or Unknown for a string that isn't a State.
func (s State) Phase() Phase {
	switch s {
	case Blocked, Pending:
		return Waiting
	case Accepted, Running:
		return Delivered
	case Succeeded, Failed, Cancelled, Expired:
		return Finished
	default:
		return Unknown
	}
}

// Validate checks everything about r that doesn't depend on the task: the
// state is one a site may report, the reason is valid text of at most
// MaxReasonChars characters, and a result comes only with Succeeded or
// Failed and passes taskresult.Normalize. It returns r with its result
// normalized (nil when empty). Errors wrap ErrInvalidReport.
func (r Report) Validate() (Report, error) {
	if !r.State.reportable() {
		return Report{}, fmt.Errorf("%w: a site can't report %q", ErrInvalidReport, r.State)
	}

	if utf8.RuneCountInString(r.Reason) > MaxReasonChars {
		return Report{}, fmt.Errorf("%w: reason is over %d characters", ErrInvalidReport, MaxReasonChars)
	}

	// Postgres's text type rejects NUL and invalid UTF-8.
	if strings.ContainsRune(r.Reason, 0) || !utf8.ValidString(r.Reason) {
		return Report{}, fmt.Errorf("%w: reason isn't valid text", ErrInvalidReport)
	}

	// An empty result is no result; Postgres rejects empty bytes as JSON.
	if len(r.Result) == 0 {
		r.Result = nil
		return r, nil
	}

	if r.State != Succeeded && r.State != Failed {
		return Report{}, fmt.Errorf("%w: a %s report can't have a result", ErrInvalidReport, r.State)
	}

	result, err := taskresult.Normalize(r.Result)
	if err != nil {
		return Report{}, fmt.Errorf("%w: %w", ErrInvalidReport, err)
	}

	r.Result = result

	return r, nil
}

// Allowed reports whether a task in from may move to r.State: repeating the
// current state, Accepted from Waiting, Running from Accepted, Succeeded or
// Failed from Delivered, Cancelled from Delivered only once cancelRequested.
// A state a site may not report is refused even when it's the current one.
// Errors wrap ErrInvalidTransition and name both states.
func (r Report) Allowed(from State, cancelRequested bool) error {
	if !r.State.reportable() || !r.allowedFrom(from, cancelRequested) {
		return fmt.Errorf("%w: %s to %s", ErrInvalidTransition, from, r.State)
	}

	return nil
}

func (r Report) allowedFrom(from State, cancelRequested bool) bool {
	switch to := r.State; {
	case from == to:
		return true
	case to == Accepted:
		return from.Phase() == Waiting
	case to == Running:
		return from == Accepted
	case to == Succeeded || to == Failed:
		return from.Phase() == Delivered
	case to == Cancelled:
		return from.Phase() == Delivered && cancelRequested
	default:
		return false
	}
}

// reportable reports whether a site may report s.
func (s State) reportable() bool {
	return s.Phase() == Delivered || s == Succeeded || s == Failed || s == Cancelled
}
