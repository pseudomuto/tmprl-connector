package authhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/go-logr/logr"
)

const (
	// DiscoveryPath is where the handler serves the Discovery document.
	DiscoveryPath = "/.well-known/tmprl-configuration"

	issuerPath   = "/auth"
	maxBodyBytes = 64 << 10
)

var (
	// exactPaths are the proxied paths matched in full, relative to the
	// issuer path.
	exactPaths = []string{
		"/.well-known/openid-configuration",
		"/keys",
		"/auth",
		"/token",
		"/callback",
	}

	// prefixPaths are the proxied path prefixes, relative to the issuer path.
	prefixPaths = []string{"/auth/", "/callback/", "/static/", "/theme/"}
)

type (
	// Discovery is the document served at DiscoveryPath. The CLI needs only
	// this and the control plane's URL to log in and make calls.
	Discovery struct {
		// Issuer is the public Dex issuer URL to log in with.
		Issuer string `json:"issuer"`
		// GRPCAddress is the control plane's gRPC address, as host:port.
		GRPCAddress string `json:"grpcAddress"`
	}

	// Config configures NewHandler.
	Config struct {
		// DexURL is Dex's in-cluster web endpoint including the issuer
		// path, such as https://dex.tmprl-system.svc:5554/auth. It must be
		// https, and its path must equal the public issuer's path (/auth).
		DexURL *url.URL
		// Transport carries requests to Dex. Nil means
		// http.DefaultTransport.
		Transport http.RoundTripper
		// Discovery is the document served at DiscoveryPath.
		Discovery Discovery
		// Logger receives proxy errors.
		Logger logr.Logger
	}

	handler struct {
		discovery []byte
		proxy     *httputil.ReverseProxy
	}
)

// NewHandler returns a handler that serves the discovery document and proxies
// the Dex login paths described in the package documentation. It fails if
// cfg.DexURL isn't https or its path isn't the issuer path.
func NewHandler(cfg Config) (http.Handler, error) {
	if cfg.DexURL == nil {
		return nil, errors.New("building the auth handler: the Dex URL is required")
	}
	if cfg.DexURL.Scheme != "https" || cfg.DexURL.Host == "" {
		return nil, fmt.Errorf("building the auth handler: the Dex URL %q must be an https URL with a host", cfg.DexURL)
	}
	if cfg.DexURL.Path != issuerPath {
		return nil, fmt.Errorf(
			"building the auth handler: the Dex URL path is %q, want %q to match the public issuer",
			cfg.DexURL.Path, issuerPath,
		)
	}

	doc, err := json.Marshal(cfg.Discovery)
	if err != nil {
		return nil, fmt.Errorf("encoding the discovery document: %w", err)
	}

	// Only Dex's scheme and host are used; the request's path is already
	// under the issuer path and passes through unchanged.
	target := &url.URL{Scheme: cfg.DexURL.Scheme, Host: cfg.DexURL.Host}
	logger := cfg.Logger

	return &handler{
		discovery: doc,
		proxy: &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(target)
				r.SetXForwarded()
			},
			Transport: cfg.Transport,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				var tooBig *http.MaxBytesError

				switch {
				case errors.As(err, &tooBig):
					// The caller's doing, not an outage.
					logger.V(1).Info("request body over the limit", "path", r.URL.Path)
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				case errors.Is(err, context.Canceled):
					// The client went away; there's nobody to answer.
					logger.V(1).Info("client went away while proxying to Dex", "path", r.URL.Path)
				default:
					logger.Error(err, "proxying to Dex", "path", r.URL.Path)
					http.Error(w, "bad gateway", http.StatusBadGateway)
				}
			},
		},
	}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Refuse anything with an encoded form or that cleaning would change,
	// so a path can't pass the allowlist here and mean something else to Dex.
	if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path {
		http.NotFound(w, r)
		return
	}

	if r.URL.Path == DiscoveryPath {
		h.serveDiscovery(w, r)
		return
	}

	if !proxied(r.URL.Path) {
		http.NotFound(w, r)
		return
	}

	if !slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodPost}, r.Method) {
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// A declared length over the cap is refused before Dex sees anything.
	// MaxBytesReader catches a body that lies about it or is chunked.
	if r.ContentLength > maxBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	h.proxy.ServeHTTP(w, r)
}

func (h *handler) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(h.discovery)
}

// proxied reports whether p, a request path, is one of the Dex paths login
// needs.
func proxied(p string) bool {
	rel, ok := strings.CutPrefix(p, issuerPath)
	if !ok {
		return false
	}

	return slices.Contains(exactPaths, rel) ||
		slices.ContainsFunc(prefixPaths, func(prefix string) bool {
			return strings.HasPrefix(rel, prefix) && len(rel) > len(prefix)
		})
}
