package server

import (
	"time"

	"google.golang.org/grpc"
)

// Test-only access to internals that have no public seam. Tests live in
// server_test and use these instead.

// RecoveryHandler exposes the panic recovery handler. The server only hosts
// real services, so there's no public way to make a handler panic.
var RecoveryHandler = recoveryHandler

// StreamInterceptor exposes p's streaming authorization check, since no
// service streams yet and there's no public way to reach it.
func StreamInterceptor(p Policy) grpc.StreamServerInterceptor {
	return p.streamInterceptor
}

// NewWithConnectionAge is New with MaxConnectionAge and its grace period
// overridden, so tests can watch connections age out quickly. The limits
// aren't configurable outside tests yet.
func NewWithConnectionAge(cfg Config, p Plane, age, grace time.Duration) (*Server, error) {
	tr := defaultTransport()
	tr.keepalive.MaxConnectionAge = age
	tr.keepalive.MaxConnectionAgeGrace = grace
	return newServer(cfg, p, tr)
}

// SiteLimiter is a per-site limiter with an injectable clock, for testing
// idle eviction without waiting.
type SiteLimiter struct{ l *siteLimiter }

// NewSiteLimiter returns a limiter for l that reads time from now.
func NewSiteLimiter(l RateLimit, now func() time.Time) *SiteLimiter {
	return &SiteLimiter{l: newSiteLimiter(l, now)}
}

// Allow takes a token for the site, reporting whether one was available.
func (s *SiteLimiter) Allow(account, site string) bool {
	return s.l.allow(siteKey{account: account, site: site})
}

// Len is how many sites have a limiter.
func (s *SiteLimiter) Len() int { return s.l.size() }
