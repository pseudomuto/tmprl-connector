package identitytest

import (
	"context"
	"slices"
	"sync"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// StaticBrokerSource is an identity.BrokerSource that serves registrations
// held in memory, so a test can change them, or make loading them fail,
// while a BrokerVerifier polls it. It's safe for concurrent use.
type StaticBrokerSource struct {
	mu   sync.Mutex
	regs identity.BrokerRegistrations
	err  error
}

// NewStaticBrokerSource returns a source that serves regs.
func NewStaticBrokerSource(regs identity.BrokerRegistrations) *StaticBrokerSource {
	return &StaticBrokerSource{regs: regs}
}

// Set replaces the registrations the source serves.
func (s *StaticBrokerSource) Set(regs identity.BrokerRegistrations) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs = regs
}

// SetErr makes BrokerRegistrations fail with err until it's called again
// with nil.
func (s *StaticBrokerSource) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// BrokerRegistrations returns a deep copy of the current registrations, or
// the error set by SetErr.
func (s *StaticBrokerSource) BrokerRegistrations(context.Context) (identity.BrokerRegistrations, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return identity.BrokerRegistrations{}, s.err
	}

	out := identity.BrokerRegistrations{
		Clients:    slices.Clone(s.regs.Clients),
		Connectors: slices.Clone(s.regs.Connectors),
	}
	for i := range out.Clients {
		out.Clients[i].AllowedConnectors = slices.Clone(out.Clients[i].AllowedConnectors)
	}
	for i := range out.Connectors {
		out.Connectors[i].RoleClaims = slices.Clone(out.Connectors[i].RoleClaims)
	}

	return out, nil
}
