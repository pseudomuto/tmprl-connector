package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

// reuseWindow is how long a stored ID token must still be valid for to be
// used as is. It covers clock skew and the time a request spends in flight.
const reuseWindow = 30 * time.Second

// errLoginNeeded says the token can't be refreshed, so the user has to log
// in again. It never leaves IDToken.
var errLoginNeeded = errors.New("login needed")

type (
	// Session gets ID tokens for one context in the config file, refreshing
	// them, or logging in again, when they're about to expire.
	Session struct {
		// ConfigPath is the config file holding the context.
		ConfigPath string
		// Context is the name of the context to use.
		Context string
		// Login logs in again when the token can't be refreshed and
		// Interactive is set. Required when Interactive is.
		Login Loginer
		// Interactive says a user is there to log in. Without one, a token
		// that can't be refreshed is a *LoginRequiredError.
		Interactive bool
		// Now returns the current time. Nil means time.Now.
		Now func() time.Time

		mu       sync.Mutex
		credsErr error
	}

	// LoginRequiredError says a context's token expired and can't be
	// refreshed, so the user has to run ctl login.
	LoginRequiredError struct {
		Context, Account, URL string
		// CAFile is the context's extra root certificates (an absolute
		// path), or empty when it has none.
		CAFile string
	}

	// perRPC is the gRPC credentials a Session hands out.
	perRPC struct {
		session *Session
	}
)

// Error tells the user how to log in again, with the flags that recreate
// this context: --url unless it's the default, --name unless the context is
// named for its account, and --ca-file when it has one (quoted for the shell
// if it needs to be).
func (e *LoginRequiredError) Error() string {
	msg := fmt.Sprintf("login for context %q expired; run: ctl login --account %s", e.Context, e.Account)
	if e.URL != DefaultURL {
		msg += " --url " + e.URL
	}
	if e.Context != e.Account {
		msg += " --name " + e.Context
	}
	if e.CAFile != "" {
		msg += " --ca-file " + shellQuote(e.CAFile)
	}
	return msg
}

// IDToken returns an ID token for the context that's valid for at least 30
// more seconds. A stored token that is gets returned as is. Otherwise, under
// the config file's lock (so concurrent ctl processes refresh once and the
// rest see the result), it uses the refresh token and saves what Dex
// returns. When there's no refresh token or Dex refuses it, it logs in again
// if Interactive, and otherwise returns a *LoginRequiredError. Any other
// failure, such as Dex being unreachable, is returned as an error and
// nothing is saved.
//
// The browser login runs without the lock, since it can take minutes and
// every other ctl process would wait on it. Afterward the new token is saved
// under the lock, replacing whatever the context holds by then, unless the
// context now names another account or issuer (someone ran ctl login for it
// meanwhile), which is an error.
func (s *Session) IDToken(ctx context.Context) (string, error) {
	// Most calls find a valid token, so check without the lock (and the
	// write Update always makes) first. Saves are atomic renames, so this
	// never reads a partial file.
	f, err := config.Load(s.ConfigPath)
	if err != nil {
		return "", err
	}
	c, err := f.Get(s.Context)
	if err != nil {
		return "", err
	}
	if s.usable(c.Token) {
		return c.Token.IDToken, nil
	}

	var (
		raw   string
		stale config.Context // the context as it was when login was needed
	)
	err = config.Update(s.ConfigPath, func(f *config.File) error {
		c, err := f.Get(s.Context)
		if err != nil {
			return err
		}

		// Another process may have refreshed while this one waited for
		// the lock.
		if !s.usable(c.Token) {
			// Dex rotates the refresh token on every refresh and the old
			// one is spent. If the refresh succeeds but its ID token
			// doesn't verify, or saving fails after this returns, the
			// rotated token is lost: the file keeps the spent one, so
			// the next refresh is refused and falls back to a login.
			// That's recoverable, unlike saving an unverified token.
			tok, err := s.tryRefresh(ctx, c)
			if errors.Is(err, errLoginNeeded) {
				stale = *c
			}
			if err != nil {
				return err
			}
			c.Token = tok
		}

		raw = c.Token.IDToken
		return nil
	})
	if !errors.Is(err, errLoginNeeded) {
		return raw, err
	}

	tok, err := s.login(ctx, stale)
	if err != nil {
		return "", err
	}

	err = config.Update(s.ConfigPath, func(f *config.File) error {
		c, err := f.Get(s.Context)
		if err != nil {
			return err
		}
		if c.Account != stale.Account || c.Issuer != stale.Issuer {
			return fmt.Errorf("context %q changed while logging in; run the command again", s.Context)
		}

		c.Token = tok
		return nil
	})
	if err != nil {
		return "", err
	}

	return tok.IDToken, nil
}

// Credentials returns gRPC per-RPC credentials that send the session's ID
// token as a bearer token, only over TLS.
func (s *Session) Credentials() credentials.PerRPCCredentials {
	return perRPC{session: s}
}

// CredentialsErr returns the error the session's credentials returned for the
// most recent RPC, or nil if that call succeeded (or there was none). gRPC
// replaces a credentials error with an UNAUTHENTICATED status that doesn't
// wrap it, so callers use this to recover the cause, such as a
// *LoginRequiredError.
//
// The error is per session and reflects only the most recent RPC, so it's
// meaningful only when one RPC runs at a time (ctl makes one per command).
// With concurrent RPCs, another call's result can replace it.
func (s *Session) CredentialsErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.credsErr
}

// login logs in again for c, or returns a *LoginRequiredError when no one
// is there to. An interactive session without a Loginer is a wiring bug, not
// an expired login, so it's an error of its own.
func (s *Session) login(ctx context.Context, c config.Context) (config.Token, error) {
	if s.Interactive && s.Login == nil {
		return config.Token{}, errors.New("logging in again: Session.Login is required when Interactive is set")
	}
	if !s.Interactive {
		return config.Token{}, &LoginRequiredError{
			Context: c.Name,
			Account: c.Account,
			URL:     c.URL,
			CAFile:  c.CAFile,
		}
	}

	client, err := HTTPClient(c.CAFile)
	if err != nil {
		return config.Token{}, fmt.Errorf("logging in again for context %q: %w", c.Name, err)
	}

	tok, err := s.Login.Login(ctx, LoginParams{Issuer: c.Issuer, Account: c.Account, HTTPClient: client})
	if err != nil {
		return config.Token{}, fmt.Errorf("logging in again for context %q: %w", c.Name, err)
	}
	return tok, nil
}

// tryRefresh refreshes c's token, or returns errLoginNeeded when there's no
// refresh token or Dex refuses it.
func (s *Session) tryRefresh(ctx context.Context, c *config.Context) (config.Token, error) {
	if c.Token.RefreshToken == "" {
		return config.Token{}, errLoginNeeded
	}

	client, err := HTTPClient(c.CAFile)
	if err != nil {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: %w", c.Name, err)
	}

	tok, err := refresh(ctx, client, c)
	if isOAuthError(err) {
		return config.Token{}, errLoginNeeded
	}
	return tok, err
}

func (s *Session) usable(tok config.Token) bool {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return tok.IDToken != "" && tok.Expiry.After(now().Add(reuseWindow))
}

// GetRequestMetadata implements credentials.PerRPCCredentials.
func (p perRPC) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	tok, err := p.session.IDToken(ctx)

	p.session.mu.Lock()
	p.session.credsErr = err
	p.session.mu.Unlock()

	if err != nil {
		return nil, err
	}
	return map[string]string{"authorization": "Bearer " + tok}, nil
}

// RequireTransportSecurity implements credentials.PerRPCCredentials: the
// token is a credential, so it never goes over plaintext.
func (perRPC) RequireTransportSecurity() bool {
	return true
}

// refresh uses c's refresh token at the issuer's token endpoint and verifies
// the ID token that comes back. It keeps the old refresh token when Dex
// doesn't rotate it. Errors from the token endpoint wrap
// *oauth2.RetrieveError.
func refresh(ctx context.Context, client *http.Client, c *config.Context) (config.Token, error) {
	// The issuer comes from the config file, which may have been edited
	// since ctl login checked it.
	if err := identity.ValidateIssuerURL(c.Issuer); err != nil {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: %w", c.Name, err)
	}

	ctx = oidc.ClientContext(ctx, client)

	provider, err := oidc.NewProvider(ctx, c.Issuer)
	if err != nil {
		return config.Token{}, fmt.Errorf("discovering issuer %s: %w", c.Issuer, err)
	}

	endpoint, err := httpsEndpoint(provider, c.Issuer)
	if err != nil {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: %w", c.Name, err)
	}
	cfg := &oauth2.Config{ClientID: dex.ClientID(c.Account), Endpoint: endpoint}

	tok, err := cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: c.Token.RefreshToken}).Token()
	if err != nil {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: %w", c.Name, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: response has no id_token", c.Name)
	}

	expiry, err := verifyIDToken(ctx, provider, c.Account, raw, "")
	if err != nil {
		return config.Token{}, fmt.Errorf("refreshing the token for context %q: %w", c.Name, err)
	}

	return config.Token{
		IDToken:      raw,
		RefreshToken: cmp.Or(tok.RefreshToken, c.Token.RefreshToken),
		Expiry:       expiry,
	}, nil
}

// isOAuthError reports whether err is the token endpoint refusing the
// request with an RFC 6749 error (an error field in the response), which
// another login can fix. The status doesn't matter: Dex answers 500
// invalid_request when the upstream connector can't refresh, for example
// because it never issued an upstream refresh token. Network failures and
// responses with no OAuth error (such as a proxy's plain-text 502) aren't:
// logging in again wouldn't help.
func isOAuthError(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode != ""
}

// shellQuote returns s as is when a POSIX shell would read it as one word,
// and single-quoted otherwise.
func shellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("/._-+:@,=", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safe(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
