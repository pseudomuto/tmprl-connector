// Command devoidc is a throwaway OpenID Connect issuer for the control plane
// in the local kind cluster (hack/cluster/app/devoidc.yaml). Never use it
// outside local dev.
//
// It serves two issuers from one HTTPS server, since every issuer the control
// plane trusts must have its own URL:
//
//   - https://devoidc.tmprl-system.svc:8444/platform, the platform issuer,
//     whose users are global admins. The chart's bootstrap Job registers it
//     (controlplane.bootstrap.platform in hack/cluster/api-values.yaml).
//   - https://devoidc.tmprl-system.svc:8444/devacct, the issuer for the
//     "Dev account" dev account. `dev seed` creates the account and registers
//     this issuer for it through the API, since account IDs are assigned by
//     the server.
//
// Both sign with the same ES256 key (oidc-key.pem, from the
// devoidc-signing-key Secret `dev up` creates) and serve TLS with devoidc's
// cert-manager certificate (server.pem, server-key.pem).
//
// Usage, inside the pod (the defaults match it):
//
//	devoidc serve [--dir /etc/devoidc] [--addr :8444] [--base-url URL]
//	devoidc mint --issuer platform|devacct [--sub dev-user] [--groups a,b]
//
// `dev token` runs mint in the pod, so the signing key never leaves the
// cluster. mint prints a token valid for an hour. Platform tokens get the
// tmprl-platform-admins group by default, which the platform provider's
// admin claim requires; pass --groups tmprl-owners for a devacct account admin.
//
// --base-url sets the URL the issuers are reachable at. serve and mint must
// agree on it, and it must match the providers registered with the control
// plane.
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
	// defaultBaseURL must match the issuer URLs the control plane registers
	// (controlplane.bootstrap.platform in hack/cluster/api-values.yaml, and the
	// providers `dev seed` registers).
	defaultBaseURL = "https://devoidc.tmprl-system.svc:8444"
	defaultAddr    = ":8444"

	// defaultDir is where the pod mounts the signing key and TLS certificate.
	defaultDir = "/etc/devoidc"

	// audience must match the audience the control plane's providers register.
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
	dir := fs.String("dir", defaultDir, "Directory with oidc-key.pem, server.pem, and server-key.pem.")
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
	dir := fs.String("dir", defaultDir, "Directory with oidc-key.pem.")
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

// loadKey reads the EC signing key, oidc-key.pem.
func loadKey(dir string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(dir, "oidc-key.pem")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading dev OIDC key (`dev up` creates it in the cluster): %w", err)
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
