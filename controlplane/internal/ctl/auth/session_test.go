package auth_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

type (
	// fakeLoginer records Login calls and returns a fixed token. During,
	// when set, runs inside Login, as if the user were still in the browser,
	// and its error is Login's.
	fakeLoginer struct {
		token  config.Token
		during func() error

		mu     sync.Mutex
		calls  int
		params auth.LoginParams
	}

	// sessionSetup is a config file holding one context against a fake Dex.
	sessionSetup struct {
		dex  *fakeDex
		path string
		ctx  config.Context
	}
)

func TestSession(t *testing.T) {
	t.Parallel()

	t.Run("a fresh token is used without calling Dex", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{
			IDToken:      "fresh",
			RefreshToken: "r0",
			Expiry:       time.Now().Add(time.Hour),
		})

		tok, err := s.session(nil, false).IDToken(t.Context())
		require.NoError(t, err)
		require.Equal(t, "fresh", tok)
		require.Zero(t, s.dex.TokenCalls("refresh_token"))
	})

	t.Run("CredentialsErr holds the last credentials error and clears on success", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Hour)})
		sess := s.session(nil, false)
		require.NoError(t, sess.CredentialsErr())

		_, err := sess.Credentials().GetRequestMetadata(t.Context())
		var loginErr *auth.LoginRequiredError
		require.ErrorAs(t, err, &loginErr)
		require.ErrorAs(t, sess.CredentialsErr(), &loginErr)

		require.NoError(t, config.Update(s.path, func(f *config.File) error {
			c, err := f.Get(account)
			c.Token = config.Token{IDToken: "fresh", Expiry: time.Now().Add(time.Hour)}
			return err
		}))
		_, err = sess.Credentials().GetRequestMetadata(t.Context())
		require.NoError(t, err)
		require.NoError(t, sess.CredentialsErr())
	})

	t.Run("the reuse window is measured from Now", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(time.Hour)})
		s.setRefresh(t, s.dex.GrantRefresh())

		sess := s.session(nil, false)
		sess.Now = func() time.Time { return time.Now().Add(time.Hour - 29*time.Second) }

		tok, err := sess.IDToken(t.Context())
		require.NoError(t, err)
		require.NotEqual(t, "old", tok)
		require.Equal(t, 1, s.dex.TokenCalls("refresh_token"))
	})

	t.Run("an expiring token is refreshed and saved", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(10 * time.Second)})
		s.setRefresh(t, s.dex.GrantRefresh())

		tok, err := s.session(nil, false).IDToken(t.Context())
		require.NoError(t, err)
		require.NotEqual(t, "old", tok)
		require.Equal(t, 1, s.dex.TokenCalls("refresh_token"))

		saved := s.saved(t)
		require.Equal(t, tok, saved.IDToken)
		require.Equal(t, "r2", saved.RefreshToken)
		require.WithinDuration(t, s.dex.LastExpiry(), saved.Expiry, 0)
	})

	t.Run("a refresh without a new refresh token keeps the old one", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshOmitsToken}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())

		tok, err := s.session(nil, false).IDToken(t.Context())
		require.NoError(t, err)

		saved := s.saved(t)
		require.Equal(t, tok, saved.IDToken)
		require.Equal(t, "r1", saved.RefreshToken)
	})

	t.Run("no refresh token on a terminal logs in again", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Minute)})
		login := &fakeLoginer{token: config.Token{
			IDToken:      "logged-in",
			RefreshToken: "rl",
			Expiry:       time.Now().Add(time.Hour).Truncate(time.Second),
		}}

		tok, err := s.session(login, true).IDToken(t.Context())
		require.NoError(t, err)
		require.Equal(t, "logged-in", tok)

		require.Equal(t, 1, login.calls)
		require.Equal(t, s.ctx.Issuer, login.params.Issuer)
		require.Equal(t, account, login.params.Account)
		require.NotNil(t, login.params.HTTPClient)
		require.Zero(t, s.dex.TokenCalls("refresh_token"))

		saved := s.saved(t)
		require.Equal(t, "logged-in", saved.IDToken)
		require.Equal(t, "rl", saved.RefreshToken)
		require.True(t, login.token.Expiry.Equal(saved.Expiry))
	})

	t.Run("a rejected refresh on a terminal logs in again", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshInvalidGrant}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{token: config.Token{IDToken: "logged-in", Expiry: time.Now().Add(time.Hour)}}

		tok, err := s.session(login, true).IDToken(t.Context())
		require.NoError(t, err)
		require.Equal(t, "logged-in", tok)
		require.Equal(t, 1, login.calls)
		require.Equal(t, 1, s.dex.TokenCalls("refresh_token"))
	})

	t.Run("a rejected refresh without a terminal asks for login", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshInvalidGrant}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{}

		_, err := s.session(login, false).IDToken(t.Context())
		var lre *auth.LoginRequiredError
		require.ErrorAs(t, err, &lre)
		require.Equal(t, `login for context "k3x9q" expired; run: ctl login --account k3x9q --ca-file `+s.ctx.CAFile, err.Error())
		require.Zero(t, login.calls)
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("an interactive session without a Loginer is a wiring error", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Minute)})

		_, err := s.session(nil, true).IDToken(t.Context())
		require.ErrorContains(t, err, "Session.Login is required when Interactive is set")
		var lre *auth.LoginRequiredError
		require.False(t, errors.As(err, &lre))
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("the config file isn't locked while the user logs in", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Minute)})
		login := &fakeLoginer{token: config.Token{IDToken: "logged-in", Expiry: time.Now().Add(time.Hour)}}
		// Another ctl process changing the file while the browser is open.
		login.during = func() error {
			return updateUnlocked(s.path, func(f *config.File) error {
				f.Put(config.Context{Name: "other", URL: auth.DefaultURL, Account: "other"})
				return nil
			})
		}

		tok, err := s.session(login, true).IDToken(t.Context())
		require.NoError(t, err)
		require.Equal(t, "logged-in", tok)
		require.Equal(t, "logged-in", s.saved(t).IDToken)

		file, err := config.Load(s.path)
		require.NoError(t, err)
		_, err = file.Get("other")
		require.NoError(t, err, "the other process's change was kept")
	})

	t.Run("a context that changed account during login isn't overwritten", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Minute)})
		login := &fakeLoginer{token: config.Token{IDToken: "logged-in", Expiry: time.Now().Add(time.Hour)}}
		login.during = func() error {
			return updateUnlocked(s.path, func(f *config.File) error {
				c, err := f.Get(account)
				if err != nil {
					return err
				}
				c.Account = "z9z9z"
				c.Token = config.Token{IDToken: "theirs", Expiry: time.Now().Add(time.Hour)}
				return nil
			})
		}

		_, err := s.session(login, true).IDToken(t.Context())
		require.ErrorContains(t, err, `context "k3x9q" changed while logging in`)
		require.Equal(t, "theirs", s.saved(t).IDToken)
	})

	t.Run("a failed login saves nothing", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(-time.Minute)})
		login := &fakeLoginer{during: func() error { return errors.New("access_denied: no role claim") }}

		_, err := s.session(login, true).IDToken(t.Context())
		require.ErrorContains(t, err, `logging in again for context "k3x9q": access_denied: no role claim`)
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("an upstream refresh failure on a terminal logs in again", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshUpstreamFailed}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{token: config.Token{IDToken: "logged-in", Expiry: time.Now().Add(time.Hour)}}

		tok, err := s.session(login, true).IDToken(t.Context())
		require.NoError(t, err)
		require.Equal(t, "logged-in", tok)
		require.Equal(t, 1, login.calls)
		require.Equal(t, 1, s.dex.TokenCalls("refresh_token"))
	})

	t.Run("an upstream refresh failure without a terminal asks for login", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshUpstreamFailed}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{}

		_, err := s.session(login, false).IDToken(t.Context())
		var lre *auth.LoginRequiredError
		require.ErrorAs(t, err, &lre)
		require.Zero(t, login.calls)
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("a proxy error without an OAuth error is an error, not a login", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{Refresh: refreshBadGateway}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{}

		_, err := s.session(login, true).IDToken(t.Context())
		require.ErrorContains(t, err, "502")
		var lre *auth.LoginRequiredError
		require.False(t, errors.As(err, &lre))
		require.Zero(t, login.calls)
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("an unreachable issuer is an error, not a login", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(10 * time.Second)})
		s.setRefresh(t, s.dex.GrantRefresh())
		s.dex.server.Close()
		login := &fakeLoginer{}

		_, err := s.session(login, true).IDToken(t.Context())
		require.Error(t, err)
		var lre *auth.LoginRequiredError
		require.False(t, errors.As(err, &lre))
		require.Zero(t, login.calls)
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("a stored issuer that isn't a plain https URL is an error, not a refresh", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(10 * time.Second)})
		s.setRefresh(t, s.dex.GrantRefresh())
		require.NoError(t, config.Update(s.path, func(file *config.File) error {
			c, err := file.Get(account)
			if err != nil {
				return err
			}
			c.Issuer += "?tenant=x" // hand-edited
			return nil
		}))
		login := &fakeLoginer{}

		_, err := s.session(login, true).IDToken(t.Context())
		require.ErrorContains(t, err, "must be an https URL without user info, query, or fragment")
		var lre *auth.LoginRequiredError
		require.False(t, errors.As(err, &lre))
		require.Zero(t, login.calls)
		require.Zero(t, s.dex.TokenCalls("refresh_token"))
		require.Equal(t, "old", s.saved(t).IDToken)
	})

	t.Run("a token endpoint that isn't https is an error, not a refresh", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{HTTPEndpoint: "token_endpoint"}, config.Token{
			IDToken: "old",
			Expiry:  time.Now().Add(10 * time.Second),
		})
		s.setRefresh(t, s.dex.GrantRefresh())
		login := &fakeLoginer{}

		_, err := s.session(login, true).IDToken(t.Context())
		require.ErrorContains(t, err, "token endpoint")
		require.ErrorContains(t, err, "must be https")
		var lre *auth.LoginRequiredError
		require.False(t, errors.As(err, &lre))
		require.Zero(t, login.calls)
		require.Equal(t, "old", s.saved(t).IDToken)
		require.Equal(t, "r1", s.saved(t).RefreshToken)
	})

	t.Run("an unknown context is an error", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "fresh", Expiry: time.Now().Add(time.Hour)})
		sess := s.session(nil, false)
		sess.Context = "nope"

		_, err := sess.IDToken(t.Context())
		require.ErrorIs(t, err, config.ErrNoContext)
	})

	t.Run("concurrent sessions refresh once", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "old", Expiry: time.Now().Add(10 * time.Second)})
		s.setRefresh(t, s.dex.GrantRefresh())

		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			tokens [2]string
			errs   [2]error
		)
		for i := range 2 {
			wg.Go(func() {
				<-start
				tokens[i], errs[i] = s.session(nil, false).IDToken(t.Context())
			})
		}
		close(start)
		wg.Wait()

		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		require.NotEqual(t, "old", tokens[0])
		require.Equal(t, tokens[0], tokens[1])
		require.Equal(t, 1, s.dex.TokenCalls("refresh_token"))
		require.Equal(t, "r2", s.saved(t).RefreshToken)
	})

	t.Run("credentials send the bearer token", func(t *testing.T) {
		t.Parallel()
		s := newSessionSetup(t, fakeDexOptions{}, config.Token{IDToken: "fresh", Expiry: time.Now().Add(time.Hour)})
		creds := s.session(nil, false).Credentials()

		md, err := creds.GetRequestMetadata(t.Context(), "https://cp.example.com")
		require.NoError(t, err)
		require.Equal(t, map[string]string{"authorization": "Bearer fresh"}, md)
		require.True(t, creds.RequireTransportSecurity())
	})
}

func TestLoginRequiredError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  auth.LoginRequiredError
		want string
	}{
		{
			name: "the default URL and a context named for its account need no flags",
			err:  auth.LoginRequiredError{Context: account, Account: account, URL: auth.DefaultURL},
			want: `login for context "k3x9q" expired; run: ctl login --account k3x9q`,
		},
		{
			name: "the login hint includes a non-default URL and name",
			err:  auth.LoginRequiredError{Context: "prod", Account: account, URL: "https://cp.example.com"},
			want: `login for context "prod" expired; run: ctl login --account k3x9q --url https://cp.example.com --name prod`,
		},
		{
			name: "the login hint includes the context's CA file",
			err:  auth.LoginRequiredError{Context: account, Account: account, URL: auth.DefaultURL, CAFile: "/etc/tmprl/ca.pem"},
			want: `login for context "k3x9q" expired; run: ctl login --account k3x9q --ca-file /etc/tmprl/ca.pem`,
		},
		{
			name: "a CA file path with spaces is quoted for the shell",
			err:  auth.LoginRequiredError{Context: account, Account: account, URL: auth.DefaultURL, CAFile: "/Users/me/My CAs/it's.pem"},
			want: `login for context "k3x9q" expired; run: ctl login --account k3x9q --ca-file '/Users/me/My CAs/it'\''s.pem'`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, tt.err.Error())
		})
	}
}

func (l *fakeLoginer) Login(_ context.Context, p auth.LoginParams) (config.Token, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.calls++
	l.params = p

	if l.during != nil {
		if err := l.during(); err != nil {
			return config.Token{}, err
		}
	}
	return l.token, nil
}

// newSessionSetup writes a config file whose context k3x9q (on the default
// URL) targets a fake Dex and holds tok.
func newSessionSetup(t *testing.T, opts fakeDexOptions, tok config.Token) *sessionSetup {
	t.Helper()

	f := newFakeDex(t, opts)
	s := &sessionSetup{
		dex:  f,
		path: filepath.Join(t.TempDir(), "ctl.yaml"),
		ctx: config.Context{
			Name:        account,
			URL:         auth.DefaultURL,
			Account:     account,
			GRPCAddress: "localhost:18443",
			Issuer:      f.URL,
			CAFile:      f.CAFile(t),
			Token:       tok,
		},
	}

	require.NoError(t, config.Update(s.path, func(file *config.File) error {
		file.Put(s.ctx)
		file.CurrentContext = account
		return nil
	}))

	return s
}

func (s *sessionSetup) session(login auth.Loginer, interactive bool) *auth.Session {
	return &auth.Session{ConfigPath: s.path, Context: account, Login: login, Interactive: interactive}
}

// setRefresh stores rt as the context's refresh token.
func (s *sessionSetup) setRefresh(t *testing.T, rt string) {
	t.Helper()

	require.NoError(t, config.Update(s.path, func(file *config.File) error {
		c, err := file.Get(account)
		if err != nil {
			return err
		}
		c.Token.RefreshToken = rt
		return nil
	}))
}

// saved returns the context's token as stored in the file.
func (s *sessionSetup) saved(t *testing.T) config.Token {
	t.Helper()

	file, err := config.Load(s.path)
	require.NoError(t, err)
	c, err := file.Get(account)
	require.NoError(t, err)

	return c.Token
}

// updateUnlocked runs config.Update from another goroutine, standing in for
// another ctl process, and fails instead of hanging if the file's lock stays
// held.
func updateUnlocked(path string, fn func(*config.File) error) error {
	done := make(chan error, 1)
	go func() { done <- config.Update(path, fn) }()

	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		return errors.New("config.Update blocked: the lock is held during login")
	}
}
