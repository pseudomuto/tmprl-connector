// Command devoidc is a throwaway OpenID Connect issuer for running the control
// plane locally with bearer tokens. Never use it outside local dev.
//
// It serves two issuers from one HTTPS server, since every issuer the control
// plane trusts must have its own URL:
//
//   - https://localhost:8444/platform, the platform issuer, whose users are
//     global admins.
//   - https://localhost:8444/devacct, the issuer for the "devacct" dev
//     account.
//
// Both sign with the same ES256 key from the dev certificate directory
// (oidc-key.pem, made by scripts/dev-certs.sh), and serve TLS with the dev
// server certificate. scripts/dev-certs.sh also writes the issuers.yaml that
// registers them with the server.
//
// Usage:
//
//	devoidc serve [--dir hack/.certs] [--addr localhost:8444] [--base-url URL]
//	devoidc mint --issuer platform|devacct [--sub dev-user] [--groups a,b] [--dir hack/.certs]
//
// mint prints a token valid for an hour. Platform tokens get the
// tmprl-platform-admins group by default, which the dev issuers.yaml
// requires; pass --groups tmprl-owners for a devacct account admin.
//
// --base-url sets the URL the issuers are reachable at, such as the in-cluster
// service URL in the kind environment (hack/cluster/app/devoidc.yaml). serve
// and mint must agree on it, and it must match the issuers.yaml the server
// loads.
package main

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

const (
	// defaultBaseURL must match the issuer URLs scripts/dev-certs.sh writes to
	// issuers.yaml.
	defaultBaseURL = "https://localhost:8444"
	defaultAddr    = "localhost:8444"

	// audience must match the audience in issuers.yaml.
	audience = "tmprl-connector"

	platformIssuer = "platform"
	accountIssuer  = "devacct"

	platformAdminGroup = "tmprl-platform-admins"
	tokenLifetime      = time.Hour
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}

	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "mint":
		err = mint(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: devoidc serve [flags] | devoidc mint --issuer platform|devacct [flags]")
	os.Exit(2)
}

// serve runs both issuers until the process is stopped.
func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dir := fs.String("dir", "hack/.certs", "Dev certificate directory (scripts/dev-certs.sh output).")
	addr := fs.String("addr", defaultAddr, "Address to listen on.")
	baseURL := fs.String("base-url", defaultBaseURL, "URL the issuers are reachable at. Issuer URLs are <base-url>/<name>.")
	_ = fs.Parse(args)

	key, err := loadKey(*dir)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	for _, name := range []string{platformIssuer, accountIssuer} {
		issuer := &oidctest.Server{
			PublicKeys: []oidctest.PublicKey{{PublicKey: &key.PublicKey, KeyID: keyID(key), Algorithm: "ES256"}},
			Algorithms: []string{"ES256"},
		}
		issuer.SetIssuer(*baseURL + "/" + name)
		// oidctest.Server serves /.well-known/openid-configuration and /keys
		// at its root, so strip the issuer's path prefix.
		mux.Handle("/"+name+"/", http.StripPrefix("/"+name, issuer))
	}

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("dev OIDC issuers listening on %s: %s/%s and %s/%s", *addr, *baseURL, platformIssuer, *baseURL, accountIssuer)
	return srv.ListenAndServeTLS(filepath.Join(*dir, "server.pem"), filepath.Join(*dir, "server-key.pem"))
}

// mint prints a signed token from one of the dev issuers.
func mint(args []string) error {
	fs := flag.NewFlagSet("mint", flag.ExitOnError)
	dir := fs.String("dir", "hack/.certs", "Dev certificate directory (scripts/dev-certs.sh output).")
	issuer := fs.String("issuer", "", "Issuer to mint from: platform or devacct. Required.")
	sub := fs.String("sub", "dev-user", "Token subject (the user's ID).")
	email := fs.String("email", "", "Optional email claim.")
	groups := fs.String("groups", "", "Comma-separated groups claim. Defaults to "+platformAdminGroup+" for platform tokens.")
	baseURL := fs.String("base-url", defaultBaseURL, "URL the issuers are reachable at. Must match serve's --base-url.")
	_ = fs.Parse(args)

	if *issuer != platformIssuer && *issuer != accountIssuer {
		return fmt.Errorf("--issuer must be %q or %q, got %q", platformIssuer, accountIssuer, *issuer)
	}
	if *groups == "" && *issuer == platformIssuer {
		*groups = platformAdminGroup
	}

	key, err := loadKey(*dir)
	if err != nil {
		return err
	}

	now := time.Now()
	claims := map[string]any{
		"iss": *baseURL + "/" + *issuer,
		"aud": audience,
		"sub": *sub,
		"iat": now.Unix(),
		"exp": now.Add(tokenLifetime).Unix(),
	}
	if *email != "" {
		claims["email"] = *email
	}
	if *groups != "" {
		claims["groups"] = strings.Split(*groups, ",")
	}

	payload, err := json.Marshal(claims)
	if err != nil {
		return fmt.Errorf("encoding claims: %w", err)
	}
	fmt.Println(oidctest.SignIDToken(key, keyID(key), "ES256", string(payload)))
	return nil
}

// loadKey reads the EC private key scripts/dev-certs.sh writes as
// oidc-key.pem.
func loadKey(dir string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(dir, "oidc-key.pem")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading dev OIDC key (run `dev certs` to create it): %w", err)
	}

	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("no PEM block in %s", path)
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing dev OIDC key %s: %w", path, err)
	}
	if key.Curve.Params().Name != "P-256" {
		return nil, errors.New("dev OIDC key must be a P-256 key for ES256")
	}

	return key, nil
}

// keyID derives a stable key ID from the public key, so serve and mint agree
// without sharing state.
func keyID(key *ecdsa.PrivateKey) string {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		// Only fails for unsupported key types, and loadKey only returns P-256
		// keys.
		panic(fmt.Sprintf("marshaling dev OIDC public key: %v", err))
	}

	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8])
}
