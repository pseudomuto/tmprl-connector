package auth_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
)

const account = "k3x9q"

func TestBrowserLogin(t *testing.T) {
	t.Parallel()

	params := func(f *fakeDex) auth.LoginParams {
		return auth.LoginParams{Issuer: f.URL, Account: account, HTTPClient: f.Client()}
	}

	t.Run("login returns verified tokens", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{})
		var out strings.Builder

		tok, err := auth.BrowserLogin{Out: &out, Open: browse(t, f)}.Login(t.Context(), params(f))
		require.NoError(t, err)

		require.NotEmpty(t, tok.IDToken)
		require.Equal(t, "r1", tok.RefreshToken)
		require.WithinDuration(t, f.LastExpiry(), tok.Expiry, 0)

		q := f.AuthParams()
		require.Equal(t, "acct-k3x9q", q.Get("client_id"))
		require.Equal(t, strings.Join(auth.Scopes, " "), q.Get("scope"))
		require.Equal(t, "S256", q.Get("code_challenge_method"))
		redirect, err := url.Parse(q.Get("redirect_uri"))
		require.NoError(t, err)
		require.Equal(t, "localhost", redirect.Hostname())
		require.Equal(t, "/callback", redirect.Path)

		require.Contains(t, out.String(), "Opening "+f.URL+"/auth?")
		require.Contains(t, out.String(), "If the browser doesn't open, visit the URL above.")
		require.NotContains(t, out.String(), tok.IDToken)
		requireClosed(t, redirect)
	})

	t.Run("a login without Out fails before discovery or binding", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{})
		opened := false
		open := func(string) error { opened = true; return nil }

		_, err := auth.BrowserLogin{Open: open}.Login(t.Context(), params(f))
		require.ErrorContains(t, err, "BrowserLogin.Out is required")
		require.False(t, opened)
		require.Nil(t, f.AuthParams())
	})

	t.Run("an issuer that isn't a plain https URL fails before discovery or the browser", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{})
		opened := false
		open := func(string) error { opened = true; return nil }
		p := params(f)
		p.Issuer += "?tenant=x"

		_, err := auth.BrowserLogin{Out: io.Discard, Open: open}.Login(t.Context(), p)
		require.ErrorContains(t, err, "must be an https URL without user info, query, or fragment")
		require.False(t, opened)
		require.Nil(t, f.AuthParams())
	})

	t.Run("a callback with the wrong state fails the login", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{})
		var redirect *url.URL

		open := func(authURL string) error {
			redirect = redirectURI(t, authURL)
			cb := *redirect
			cb.RawQuery = url.Values{"state": {"forged"}, "code": {"c1"}}.Encode()
			resp := get(t, http.DefaultClient, cb.String())
			require.Equal(t, http.StatusBadRequest, resp.StatusCode)
			return nil
		}

		_, err := auth.BrowserLogin{Out: io.Discard, Open: open}.Login(t.Context(), params(f))
		require.ErrorContains(t, err, "state")
		require.Zero(t, f.TokenCalls("authorization_code"))
		requireClosed(t, redirect)
	})

	t.Run("Dex's error is reported", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{AuthError: "access_denied", AuthErrorDescription: "missing role claim"})

		_, err := auth.BrowserLogin{Out: io.Discard, Open: browse(t, f)}.Login(t.Context(), params(f))
		require.ErrorContains(t, err, "missing role claim")
		require.Zero(t, f.TokenCalls("authorization_code"))
		redirect, err := url.Parse(f.AuthParams().Get("redirect_uri"))
		require.NoError(t, err)
		requireClosed(t, redirect)
	})

	t.Run("an ID token for another account is rejected", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{Audience: "acct-other"})

		_, err := auth.BrowserLogin{Out: io.Discard, Open: browse(t, f)}.Login(t.Context(), params(f))
		require.ErrorContains(t, err, "audience")
	})

	t.Run("an endpoint that isn't https fails the login before the browser opens", func(t *testing.T) {
		t.Parallel()

		tests := []struct{ field, want string }{
			{field: "authorization_endpoint", want: "authorization endpoint"},
			{field: "token_endpoint", want: "token endpoint"},
		}
		for _, tt := range tests {
			f := newFakeDex(t, fakeDexOptions{HTTPEndpoint: tt.field})
			opened := false
			open := func(string) error { opened = true; return nil }

			login := auth.BrowserLogin{Out: io.Discard, Open: open, Timeout: 5 * time.Second}
			_, err := login.Login(t.Context(), params(f))
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, err, "must be https")
			require.False(t, opened)
		}
	})

	t.Run("an ID token with another login's nonce is rejected", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{Nonce: "someone-elses-nonce"})

		_, err := auth.BrowserLogin{Out: io.Discard, Open: browse(t, f)}.Login(t.Context(), params(f))
		require.ErrorContains(t, err, "nonce doesn't match this login's")
		require.Equal(t, 1, f.TokenCalls("authorization_code"))
	})

	t.Run("the callback is reachable on ::1", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		require.NoError(t, ln.Close())

		f := newFakeDex(t, fakeDexOptions{})
		noFollow := f.Client()
		noFollow = &http.Client{
			Transport:     noFollow.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}

		open := func(authURL string) error {
			resp := get(t, noFollow, authURL)
			require.Equal(t, http.StatusFound, resp.StatusCode)

			cb, err := url.Parse(resp.Header.Get("Location"))
			require.NoError(t, err)
			require.Equal(t, "localhost", cb.Hostname())
			cb.Host = net.JoinHostPort("::1", cb.Port())

			resp = get(t, http.DefaultClient, cb.String())
			require.Equal(t, http.StatusOK, resp.StatusCode)
			return nil
		}

		tok, err := auth.BrowserLogin{Out: io.Discard, Open: open}.Login(t.Context(), params(f))
		require.NoError(t, err)
		require.NotEmpty(t, tok.IDToken)
	})

	t.Run("a login the browser never finishes times out and closes the listeners", func(t *testing.T) {
		t.Parallel()
		f := newFakeDex(t, fakeDexOptions{})
		// The timeout covers discovery too, which against the local fake
		// takes milliseconds, so a second leaves the rest for the wait.
		// Open captures the callback, which proves discovery finished.
		var redirect *url.URL
		open := func(authURL string) error {
			redirect = redirectURI(t, authURL)
			return nil
		}

		_, err := auth.BrowserLogin{Out: io.Discard, Open: open, Timeout: time.Second}.Login(t.Context(), params(f))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "waiting for the browser login")
		require.NotNil(t, redirect)
		requireClosed(t, redirect)
	})
}

// browse returns an Open func that acts as the browser: it follows the
// authorization URL through the fake Dex's redirect to the loopback
// callback.
func browse(t *testing.T, f *fakeDex) func(string) error {
	return func(authURL string) error {
		resp := get(t, f.Client(), authURL)
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
}

func get(t *testing.T, client *http.Client, u string) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	return resp
}

// redirectURI returns the redirect_uri parameter of an authorization URL.
func redirectURI(t *testing.T, authURL string) *url.URL {
	t.Helper()

	u, err := url.Parse(authURL)
	require.NoError(t, err)
	redirect, err := url.Parse(u.Query().Get("redirect_uri"))
	require.NoError(t, err)

	return redirect
}

// requireClosed checks nothing listens on the callback's port anymore, on
// either loopback address.
func requireClosed(t *testing.T, redirect *url.URL) {
	t.Helper()

	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, redirect.Port()), time.Second)
		if err == nil {
			_ = conn.Close()
		}
		require.Error(t, err, "callback still listening on %s", host)
	}
}
