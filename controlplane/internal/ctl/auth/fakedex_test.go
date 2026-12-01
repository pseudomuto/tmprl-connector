package auth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"github.com/stretchr/testify/require"
)

// Refresh behaviors for the fake's refresh_token grant.
const (
	// refreshRotates answers with a new ID token and a new refresh token,
	// and invalidates the one presented, like Dex.
	refreshRotates refreshBehavior = iota
	// refreshOmitsToken answers with a new ID token but no refresh token.
	refreshOmitsToken
	// refreshInvalidGrant answers invalid_grant.
	refreshInvalidGrant
	// refreshUpstreamFailed answers 500 invalid_request, as Dex does when
	// the upstream connector can't refresh (for example, it never issued an
	// upstream refresh token).
	refreshUpstreamFailed
	// refreshBadGateway answers a plain-text 502 with no OAuth error, like a
	// proxy in front of Dex.
	refreshBadGateway
)

const fakeKeyID = "fake-dex-key"

type (
	refreshBehavior int

	// fakeDexOptions configures newFakeDex. The zero value is a Dex that
	// grants every login.
	fakeDexOptions struct {
		// AuthError, when set, makes /auth redirect back with this error
		// and AuthErrorDescription instead of a code.
		AuthError            string
		AuthErrorDescription string
		// Audience overrides ID tokens' aud, which is otherwise the
		// requesting client_id.
		Audience string
		// Nonce overrides the nonce in ID tokens from the
		// authorization_code grant, which is otherwise the one /auth got.
		Nonce string
		// Refresh is how the refresh_token grant answers.
		Refresh refreshBehavior
		// HTTPEndpoint, when set, names a discovery document field
		// (authorization_endpoint or token_endpoint) to advertise with
		// http instead of https.
		HTTPEndpoint string
	}

	// fakeDex is a TLS OpenID provider standing in for Dex: discovery and
	// /keys from oidctest, plus /auth and /token for the authorization code
	// (with PKCE) and refresh token grants.
	fakeDex struct {
		URL string

		server *httptest.Server
		key    *ecdsa.PrivateKey

		mu         sync.Mutex
		opts       fakeDexOptions
		authParams url.Values
		codes      map[string]authRequest
		refresh    map[string]bool // refresh tokens that are still valid
		nCodes     int
		nRefresh   int
		tokenCalls map[string]int // by grant_type
		lastExpiry time.Time
	}

	// authRequest is what /auth remembers about a code for /token.
	authRequest struct {
		clientID    string
		redirectURI string
		challenge   string
		nonce       string
	}
)

// newFakeDex starts a fake Dex, shut down when the test ends.
func newFakeDex(t *testing.T, opts fakeDexOptions) *fakeDex {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	f := &fakeDex{
		key:        key,
		opts:       opts,
		codes:      map[string]authRequest{},
		refresh:    map[string]bool{},
		tokenCalls: map[string]int{},
	}

	provider := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: &key.PublicKey, KeyID: fakeKeyID, Algorithm: "ES256"}},
		Algorithms: []string{"ES256"},
	}
	mux := http.NewServeMux()
	mux.Handle("/", provider)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.serveDiscovery(w, r, provider)
	})
	mux.HandleFunc("GET /auth", f.serveAuth)
	mux.HandleFunc("POST /token", f.serveToken)

	f.server = httptest.NewTLSServer(mux)
	t.Cleanup(f.server.Close)
	provider.SetIssuer(f.server.URL)
	f.URL = f.server.URL

	return f
}

// Client returns an HTTP client that trusts the fake's certificate.
func (f *fakeDex) Client() *http.Client {
	return f.server.Client()
}

// CAFile writes the fake's certificate to a PEM file and returns its path,
// for code that builds its own client with auth.HTTPClient.
func (f *fakeDex) CAFile(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dex-ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})
	require.NoError(t, os.WriteFile(path, block, 0o600))

	return path
}

// GrantRefresh mints a refresh token the fake will accept once, as if a
// login had returned it. The first one minted is "r1".
func (f *fakeDex) GrantRefresh() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.nRefresh++
	rt := "r" + strconv.Itoa(f.nRefresh)
	f.refresh[rt] = true

	return rt
}

// AuthParams returns the query of the last /auth request.
func (f *fakeDex) AuthParams() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.authParams
}

// LastExpiry returns the exp of the last ID token minted.
func (f *fakeDex) LastExpiry() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastExpiry
}

// SetRefresh changes how the refresh_token grant answers.
func (f *fakeDex) SetRefresh(b refreshBehavior) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opts.Refresh = b
}

// TokenCalls returns how many /token requests had the grant type.
func (f *fakeDex) TokenCalls(grantType string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenCalls[grantType]
}

// serveDiscovery serves provider's discovery document, with HTTPEndpoint's
// field rewritten to http.
func (f *fakeDex) serveDiscovery(w http.ResponseWriter, r *http.Request, provider http.Handler) {
	rec := httptest.NewRecorder()
	provider.ServeHTTP(rec, r)

	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	f.mu.Lock()
	field := f.opts.HTTPEndpoint
	f.mu.Unlock()
	if field != "" {
		doc[field] = strings.Replace(doc[field].(string), "https://", "http://", 1)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// serveAuth stands in for the user logging in: it redirects straight back to
// redirect_uri with a code, or with the configured error.
func (f *fakeDex) serveAuth(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	q := r.URL.Query()
	f.authParams = q

	back := url.Values{"state": {q.Get("state")}}
	if f.opts.AuthError != "" {
		back.Set("error", f.opts.AuthError)
		back.Set("error_description", f.opts.AuthErrorDescription)
	} else {
		f.nCodes++
		code := "c" + strconv.Itoa(f.nCodes)
		f.codes[code] = authRequest{
			clientID:    q.Get("client_id"),
			redirectURI: q.Get("redirect_uri"),
			challenge:   q.Get("code_challenge"),
			nonce:       q.Get("nonce"),
		}
		back.Set("code", code)
	}

	http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
}

func (f *fakeDex) serveToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := r.ParseForm(); err != nil {
		tokenError(w, "invalid_request")
		return
	}
	grant := r.PostForm.Get("grant_type")
	f.tokenCalls[grant]++

	switch grant {
	case "authorization_code":
		req, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		if !ok || req.redirectURI != r.PostForm.Get("redirect_uri") ||
			req.challenge != s256(r.PostForm.Get("code_verifier")) {
			tokenError(w, "invalid_grant")
			return
		}
		nonce := req.nonce
		if f.opts.Nonce != "" {
			nonce = f.opts.Nonce
		}
		f.issue(w, req.clientID, nonce, true)

	case "refresh_token":
		presented := r.PostForm.Get("refresh_token")
		// Like Dex, a refresh token works once: a second use is
		// invalid_grant.
		if !f.refresh[presented] {
			tokenError(w, "invalid_grant")
			return
		}

		switch f.opts.Refresh {
		case refreshRotates:
			delete(f.refresh, presented)
			f.issue(w, r.PostForm.Get("client_id"), "", true)
		case refreshOmitsToken:
			delete(f.refresh, presented)
			f.issue(w, r.PostForm.Get("client_id"), "", false)
		case refreshInvalidGrant:
			tokenError(w, "invalid_grant")
		case refreshUpstreamFailed:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
		case refreshBadGateway:
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		}

	default:
		tokenError(w, "unsupported_grant_type")
	}
}

// issue answers a token request with a freshly minted ID token and, if
// withRefresh, a new refresh token. f.mu must be held.
func (f *fakeDex) issue(w http.ResponseWriter, clientID, nonce string, withRefresh bool) {
	now := time.Now().Truncate(time.Second)
	exp := now.Add(time.Hour)
	aud := clientID
	if f.opts.Audience != "" {
		aud = f.opts.Audience
	}

	claims := map[string]any{
		"iss": f.URL,
		"sub": "user-1",
		"aud": aud,
		"iat": now.Unix(),
		"exp": exp.Unix(),
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	payload, _ := json.Marshal(claims)
	f.lastExpiry = exp

	resp := map[string]any{
		"access_token": "access",
		"token_type":   "bearer",
		"expires_in":   3600,
		"id_token":     oidctest.SignIDToken(f.key, fakeKeyID, "ES256", string(payload)),
	}
	if withRefresh {
		f.nRefresh++
		rt := "r" + strconv.Itoa(f.nRefresh)
		f.refresh[rt] = true
		resp["refresh_token"] = rt
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func tokenError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
