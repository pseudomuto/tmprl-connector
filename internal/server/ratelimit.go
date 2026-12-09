package server

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// DefaultRateLimitPerSecond is the sustained request rate each site is
	// allowed when a plane enables rate limiting.
	DefaultRateLimitPerSecond = 2

	// DefaultRateLimitBurst is how many requests a site may make at once
	// before the sustained rate applies.
	DefaultRateLimitBurst = 20

	// rateLimitIdle is how long a site's limiter can go unused before it's
	// dropped. A dropped limiter is rebuilt full, which matches what an idle
	// one would have refilled to whenever burst divided by rate is at most
	// this long (true for the defaults, which give 10s). At lower rates a
	// returning site gets its burst back early.
	rateLimitIdle = 10 * time.Minute

	// rateLimitSweepEvery is how often (at most) an access looks for idle
	// limiters to drop.
	rateLimitSweepEvery = time.Minute

	// rateLimitMessage is what a limited caller is told. It's fixed so it
	// can't reveal anything about other callers.
	rateLimitMessage = "too many requests, slow down"
)

type (
	// RateLimit is a per-site request limit. Each authenticated site gets its
	// own token bucket, in memory on each replica.
	RateLimit struct {
		// PerSecond is the sustained requests per second each site may make,
		// a finite number. Zero disables limiting; a plane's RateLimit is
		// better left nil for that.
		PerSecond float64

		// Burst is how many requests a site may make at once. It must be at
		// least 1 when PerSecond is above zero.
		Burst int
	}

	// siteLimiter holds a token bucket for each site that has called
	// recently.
	siteLimiter struct {
		limit RateLimit
		now   func() time.Time

		mu        sync.Mutex
		sites     map[siteKey]*siteBucket
		lastSweep time.Time
	}

	siteKey struct {
		account string
		site    string
	}

	siteBucket struct {
		limiter  *rate.Limiter
		lastSeen time.Time
	}
)

// validate rejects limits that can't work, so a bad flag fails at startup.
func (l RateLimit) validate() error {
	switch {
	case math.IsNaN(l.PerSecond) || math.IsInf(l.PerSecond, 0):
		return fmt.Errorf("rate limit per second must be a finite number, got %v", l.PerSecond)
	case l.PerSecond < 0:
		return fmt.Errorf("rate limit per second must not be negative, got %v", l.PerSecond)
	case l.PerSecond > 0 && l.Burst < 1:
		return fmt.Errorf("rate limit burst must be at least 1 when the rate is set, got %d", l.Burst)
	}
	return nil
}

func newSiteLimiter(l RateLimit, now func() time.Time) *siteLimiter {
	return &siteLimiter{
		limit:     l,
		now:       now,
		sites:     make(map[siteKey]*siteBucket),
		lastSweep: now(),
	}
}

func (s *siteLimiter) unaryInterceptor(
	ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
) (any, error) {
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

func (s *siteLimiter) streamInterceptor(
	srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
) error {
	if err := s.check(ss.Context()); err != nil {
		return err
	}
	return handler(srv, ss)
}

// check takes a token from the calling site's bucket. A caller with no site
// identity passes: the policy interceptor already decided who may call, and
// this isn't an authorization layer.
func (s *siteLimiter) check(ctx context.Context) error {
	t, ok := identity.TenantFromContext(ctx)
	if !ok || t.Principal.Kind != identity.PrincipalSite || t.AccountID == "" || t.Principal.Name == "" {
		return nil
	}

	if !s.allow(siteKey{account: t.AccountID, site: t.Principal.Name}) {
		return status.Error(codes.ResourceExhausted, rateLimitMessage)
	}
	return nil
}

func (s *siteLimiter) allow(k siteKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.sweep(now)

	b, ok := s.sites[k]
	if !ok {
		b = &siteBucket{limiter: rate.NewLimiter(rate.Limit(s.limit.PerSecond), s.limit.Burst)}
		s.sites[k] = b
	}
	b.lastSeen = now
	return b.limiter.AllowN(now, 1)
}

// sweep drops limiters idle for rateLimitIdle. It runs lazily from allow, at
// most once per rateLimitSweepEvery, so the map only holds sites seen
// recently and no goroutine is needed. The caller holds s.mu.
func (s *siteLimiter) sweep(now time.Time) {
	if now.Sub(s.lastSweep) < rateLimitSweepEvery {
		return
	}
	s.lastSweep = now
	for k, b := range s.sites {
		if now.Sub(b.lastSeen) >= rateLimitIdle {
			delete(s.sites, k)
		}
	}
}

func (s *siteLimiter) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sites)
}
