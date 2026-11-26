package identitytest

import (
	"context"
	"slices"
	"sync"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// StaticIssuerSource is an identity.IssuerSource that serves registrations
// held in memory, so a test can change them, or make loading them fail,
// while an IssuerStore polls it. It's safe for concurrent use.
type StaticIssuerSource struct {
	mu   sync.Mutex
	regs []identity.IssuerRegistration
	err  error
}

// NewStaticIssuerSource returns a source that serves regs.
func NewStaticIssuerSource(regs ...identity.IssuerRegistration) *StaticIssuerSource {
	return &StaticIssuerSource{regs: regs}
}

// Set replaces the registrations the source serves.
func (s *StaticIssuerSource) Set(regs ...identity.IssuerRegistration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs = regs
}

// SetErr makes IssuerRegistrations fail with err until it's called again
// with nil.
func (s *StaticIssuerSource) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// IssuerRegistrations returns a copy of the current registrations, or the
// error set by SetErr.
func (s *StaticIssuerSource) IssuerRegistrations(context.Context) ([]identity.IssuerRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	regs := slices.Clone(s.regs)
	for i := range regs {
		regs[i].RoleClaims = slices.Clone(regs[i].RoleClaims)
	}
	return regs, nil
}
