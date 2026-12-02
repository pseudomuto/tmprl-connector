package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	callbackPath        = "/callback"
	defaultLoginTimeout = 5 * time.Minute
	shutdownTimeout     = 5 * time.Second
	// loopbackAttempts is how many ports listenLoopback tries before
	// giving up on finding one free on both loopback addresses.
	loopbackAttempts = 5
)

// Scopes are the scopes ctl logs in with. federated:id makes Dex set the
// federated_claims the control plane needs to find the connector, groups and
// email carry role claims, and offline_access gets a refresh token.
var Scopes = []string{"openid", "federated:id", "groups", "email", "offline_access"}

type (
	// LoginParams says who to log in as and where.
	LoginParams struct {
		// Issuer is the Dex issuer URL, from Discover.
		Issuer string
		// Account is the account to log in to; its Dex client is
		// dex.ClientID(Account).
		Account string
		// HTTPClient talks to the issuer. Required.
		HTTPClient *http.Client
	}

	// Loginer gets a verified ID token (and a refresh token, when Dex
	// grants one) for an account.
	Loginer interface {
		Login(ctx context.Context, p LoginParams) (config.Token, error)
	}

	// BrowserLogin logs in with the user's browser: an authorization code
	// flow with PKCE, redirected to a loopback listener.
	BrowserLogin struct {
		// Out receives the authorization URL to visit. Never tokens.
		// Required: without it the user couldn't see where to log in.
		Out io.Writer
		// Open opens a URL in a browser. When nil, the URL is only
		// printed.
		Open func(url string) error
		// Timeout bounds the whole login. Zero means 5 minutes.
		Timeout time.Duration
	}

	// callback handles the browser's redirect back from Dex. Only the first
	// request to reach it counts.
	callback struct {
		ctx      context.Context
		cfg      *oauth2.Config
		provider *oidc.Provider
		account  string
		state    string
		nonce    string
		verifier string
		handled  atomic.Bool
		results  chan<- loginResult
	}

	loginResult struct {
		token config.Token
		err   error
	}
)

// OpenBrowser opens url in the user's browser with open on darwin and
// xdg-open on linux. It doesn't wait for the browser.
func OpenBrowser(url string) error {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		name = "xdg-open"
	default:
		return fmt.Errorf("opening a browser isn't supported on %s", runtime.GOOS)
	}

	cmd := exec.Command(name, url)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("running %s: %w", name, err)
	}
	go func() { _ = cmd.Wait() }()

	return nil
}

// Login prints the authorization URL to Out, opens it with Open, and waits
// for Dex to redirect the browser back to a loopback listener. It fails if
// the issuer isn't one identity.ValidateIssuerURL accepts (checked before
// anything is fetched), the callback's state doesn't match, Dex reports an
// error, the token response has no ID token, or the ID token doesn't verify
// for the account with this login's nonce. The listener is closed when it
// returns.
func (b BrowserLogin) Login(ctx context.Context, p LoginParams) (config.Token, error) {
	if b.Out == nil {
		return config.Token{}, errors.New("logging in: BrowserLogin.Out is required")
	}
	if p.HTTPClient == nil {
		return config.Token{}, errors.New("logging in: LoginParams.HTTPClient is required")
	}
	// The issuer usually comes from Discover, which checked it, but a
	// re-login takes it from the config file, which may have been edited.
	if err := identity.ValidateIssuerURL(p.Issuer); err != nil {
		return config.Token{}, fmt.Errorf("logging in: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, cmp.Or(b.Timeout, defaultLoginTimeout))
	defer cancel()
	ctx = oidc.ClientContext(ctx, p.HTTPClient)

	provider, err := oidc.NewProvider(ctx, p.Issuer)
	if err != nil {
		return config.Token{}, fmt.Errorf("discovering issuer %s: %w", p.Issuer, err)
	}

	endpoint, err := httpsEndpoint(provider, p.Issuer)
	if err != nil {
		return config.Token{}, err
	}

	listeners, port, err := listenLoopback(net.Listen)
	if err != nil {
		return config.Token{}, err
	}
	defer func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}()

	results := make(chan loginResult, 1)
	cb := &callback{
		ctx:      ctx,
		provider: provider,
		account:  p.Account,
		state:    rand.Text(),
		nonce:    rand.Text(),
		verifier: oauth2.GenerateVerifier(),
		results:  results,
		cfg: &oauth2.Config{
			ClientID:    dex.ClientID(p.Account),
			Endpoint:    endpoint,
			RedirectURL: "http://localhost:" + strconv.Itoa(port) + callbackPath,
			Scopes:      Scopes,
		},
	}

	mux := http.NewServeMux()
	mux.Handle("GET "+callbackPath, cb)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, ln := range listeners {
		go func() { _ = srv.Serve(ln) }()
	}
	defer func() {
		// Shutdown lets an in-flight callback finish answering the browser.
		sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer scancel()
		_ = srv.Shutdown(sctx)
	}()

	authURL := cb.cfg.AuthCodeURL(cb.state, oidc.Nonce(cb.nonce), oauth2.S256ChallengeOption(cb.verifier))
	_, _ = fmt.Fprintf(b.Out, "Opening %s\nIf the browser doesn't open, visit the URL above.\n", authURL)
	if b.Open != nil {
		if err := b.Open(authURL); err != nil {
			_, _ = fmt.Fprintf(b.Out, "Couldn't open a browser: %v\n", err)
		}
	}

	select {
	case <-ctx.Done():
		return config.Token{}, fmt.Errorf("waiting for the browser login: %w", ctx.Err())
	case r := <-results:
		return r.token, r.err
	}
}

func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !c.handled.CompareAndSwap(false, true) {
		http.Error(w, "This login has already finished.", http.StatusConflict)
		return
	}

	tok, err := c.handle(r)
	if err != nil {
		http.Error(w, "Login failed: "+err.Error(), http.StatusBadRequest)
	} else {
		_, _ = io.WriteString(w, "Logged in. You can close this window.\n")
	}
	c.results <- loginResult{token: tok, err: err}
}

func (c *callback) handle(r *http.Request) (config.Token, error) {
	q := r.URL.Query()
	if q.Get("state") != c.state {
		return config.Token{}, errors.New("login callback has the wrong state; start the login again")
	}
	if e := q.Get("error"); e != "" {
		return config.Token{}, fmt.Errorf("login refused: %s: %s", e, q.Get("error_description"))
	}
	code := q.Get("code")
	if code == "" {
		return config.Token{}, errors.New("login callback has no code")
	}

	// The login's context, not the request's: the browser going away
	// shouldn't cut the exchange short.
	tok, err := c.cfg.Exchange(c.ctx, code, oauth2.VerifierOption(c.verifier))
	if err != nil {
		return config.Token{}, fmt.Errorf("exchanging the authorization code: %w", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return config.Token{}, errors.New("token response has no id_token")
	}

	expiry, err := verifyIDToken(c.ctx, c.provider, c.account, raw, c.nonce)
	if err != nil {
		return config.Token{}, err
	}

	return config.Token{IDToken: raw, RefreshToken: tok.RefreshToken, Expiry: expiry}, nil
}

// httpsEndpoint returns provider's OAuth endpoint for a public client, after
// checking that its discovery document's authorization and token endpoints
// are https: the token endpoint gets authorization codes and refresh tokens,
// and the authorization endpoint the user's login.
func httpsEndpoint(provider *oidc.Provider, issuer string) (oauth2.Endpoint, error) {
	endpoint := provider.Endpoint()
	for _, e := range []struct{ name, url string }{
		{"authorization endpoint", endpoint.AuthURL},
		{"token endpoint", endpoint.TokenURL},
	} {
		u, err := url.Parse(e.url)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return oauth2.Endpoint{}, fmt.Errorf("issuer %s's %s %q must be https", issuer, e.name, e.url)
		}
	}

	endpoint.AuthStyle = oauth2.AuthStyleInParams // a public client has no secret
	return endpoint, nil
}

// listenLoopback listens with listen on 127.0.0.1 on a free port, then on
// [::1] on the same port unless the host has no IPv6 loopback. The port is
// only known to be free on 127.0.0.1, so when something already has it on
// [::1] it starts over with a fresh port, up to loopbackAttempts times.
func listenLoopback(listen func(network, address string) (net.Listener, error)) ([]net.Listener, int, error) {
	for attempt := 1; ; attempt++ {
		v4, err := listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, 0, fmt.Errorf("listening for the login callback: %w", err)
		}
		port := v4.Addr().(*net.TCPAddr).Port

		v6, err := listen("tcp", net.JoinHostPort("::1", strconv.Itoa(port)))
		switch {
		case err == nil:
			return []net.Listener{v4, v6}, port, nil
		case ipv6Unavailable(err):
			return []net.Listener{v4}, port, nil
		}

		_ = v4.Close()
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, 0, fmt.Errorf("listening for the login callback on [::1]:%d: %w", port, err)
		}
		if attempt == loopbackAttempts {
			return nil, 0, fmt.Errorf(
				"listening for the login callback on [::1]: port in use on all %d attempts: %w", loopbackAttempts, err,
			)
		}
	}
}

func ipv6Unavailable(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) ||
		errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EPROTONOSUPPORT)
}

func verifyIDToken(ctx context.Context, provider *oidc.Provider, account, raw, nonce string) (time.Time, error) {
	tok, err := provider.Verifier(&oidc.Config{ClientID: dex.ClientID(account)}).Verify(ctx, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("verifying ID token: %w", err)
	}
	if nonce != "" && tok.Nonce != nonce {
		return time.Time{}, errors.New("verifying ID token: nonce doesn't match this login's")
	}
	return tok.Expiry, nil
}
