// Package dextest runs tests against a real Dex in a throwaway container.
//
// A package that needs Dex calls Run from its TestMain, which starts one
// container for the whole test binary. Tests share it, so each should use its
// own account (NewAccountID) to stay out of the others' way. Dex runs with
// memory storage, mTLS on its gRPC API (with a CA made just for the run), and
// the same placeholder connector as production. Needs Docker.
package dextest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dexapi "github.com/dexidp/dex/api/v2"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/dex"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/identity/identitytest"
)

const (
	// Image is the Dex the tests run against. Keep it in sync with
	// hack/cluster/dex-values.yaml's image.tag.
	Image = "ghcr.io/dexidp/dex:v2.46.1-distroless"

	// issuer is the running Dex's issuer. Nothing fetches it; connectors
	// only derive their redirectURI from it.
	issuer = "http://127.0.0.1:5556"

	// config is the container's Dex config. The certificates are the ones
	// Run writes into /etc/dex.
	config = `issuer: ` + issuer + `
storage:
  type: memory
web:
  http: 0.0.0.0:5556
telemetry:
  http: 0.0.0.0:5558
grpc:
  addr: 0.0.0.0:5557
  tlsCert: /etc/dex/server.pem
  tlsKey: /etc/dex/server-key.pem
  tlsClientCA: /etc/dex/ca.pem
  tlsMinVersion: "1.3"
# The same placeholder production uses: v2.46.1 won't start without a
# connector.
enablePasswordDB: true
logger:
  format: json
`
)

var (
	// addr is the host:port of the running Dex's gRPC API, and certDir holds
	// ca.pem, client.pem, and client-key.pem. Set by Run.
	addr    string
	certDir string

	// publicAddr is what every issuer host resolves to in Config's
	// resolver: a documentation address, which counts as public.
	publicAddr = netip.MustParseAddr("203.0.113.10")
)

type (
	// publicResolver resolves every host to publicAddr, so tests can use
	// made-up issuer hosts that pass the issuer check.
	publicResolver struct{}

	// hungDex is the fake Dex Hung serves.
	hungDex struct {
		dexapi.UnimplementedDexServer
	}
)

// Run starts Dex, runs the tests, and removes the container. The return value
// is the process exit code, meant for os.Exit in TestMain.
func Run(m *testing.M) int {
	return RunWith(m.Run)
}

// RunWith is Run for a TestMain that needs more than Dex: it starts Dex,
// calls run while it's up, and removes the container. run returns the exit
// code, which RunWith passes on. For example, with storetest's Postgres too:
//
//	os.Exit(dextest.RunWith(func() int { return storetest.Run(m) }))
func RunWith(run func() int) int {
	code, err := runDex(run)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return code
}

// Config returns a dex.Config for the running Dex, with the client
// certificate Dex trusts, its placeholder connector ignored, and a resolver
// that resolves every host to a public address.
func Config(t testing.TB) dex.Config {
	t.Helper()
	require.NotEmpty(t, addr, "dextest.Run must be called from TestMain")

	return configFor(addr, certDir)
}

// Isolated starts a Dex of t's own, removed when t finishes, and returns a
// Config for it like Config's. It's for tests that need Dex to hold nothing
// but what they put there, such as loading every registration, which the
// shared Dex can't promise while other tests run. Each one costs a container
// start.
func Isolated(t testing.TB) dex.Config {
	t.Helper()

	dir := t.TempDir()
	a, terminate, err := startDex(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, terminate()) })

	return configFor(a, dir)
}

// NewClient dials the running Dex with Config. The client is closed when t
// finishes.
func NewClient(t testing.TB) *dex.Client {
	t.Helper()

	c, err := dex.Dial(t.Context(), Config(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	return c
}

// NewAccountID returns a fresh, valid account ID, so parallel tests never
// share an account's client or connectors.
func NewAccountID(t testing.TB) string {
	t.Helper()

	return "t" + strings.ToLower(rand.Text()[:15])
}

// RawClient returns Dex's API client itself, for setting up states the dex
// package would never create. The connection is closed when t finishes.
func RawClient(t testing.TB) dexapi.DexClient {
	t.Helper()

	cfg := Config(t)
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	require.NoError(t, err)
	caPEM, err := os.ReadFile(cfg.CAFile)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(caPEM))

	creds := credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      roots,
		MinVersion:   tls.VersionTLS13,
	})
	conn, err := grpc.NewClient(cfg.Addr, grpc.WithTransportCredentials(creds))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return dexapi.NewDexClient(conn)
}

// Hung starts an in-process fake of Dex's API, stopped when t finishes, and
// returns a Config for it like Config's. It reports MinVersion, so Dial
// succeeds, and lists one client: the platform account's, allowing its
// bootstrap connector, so a control plane server starts against it. Every
// connector RPC (list, create, update, delete) blocks until its context
// ends, like a Dex that accepts connections but never answers. It's for
// testing that callers bound their calls.
func Hung(t testing.TB) dex.Config {
	t.Helper()

	dir := t.TempDir()
	root := identitytest.NewRoot(t, "dextest hung CA")
	serverCert, serverKey := identitytest.WriteKeyPair(t, dir, "server", root.IssueServer(t))
	identitytest.WriteKeyPair(t, dir, "client", root.IssueClient(t, "tmprl-connector-api-controlplane"))
	identitytest.WriteCAs(t, filepath.Join(dir, "ca.pem"), root)

	cert, err := tls.LoadX509KeyPair(serverCert, serverKey)
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    identitytest.Pool(root),
		MinVersion:   tls.VersionTLS13,
	})))
	dexapi.RegisterDexServer(srv, hungDex{})

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(lis) }()
	// Stop, not GracefulStop: the blocked RPCs would never drain.
	t.Cleanup(srv.Stop)

	return configFor(lis.Addr().String(), dir)
}

func (publicResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{publicAddr}, nil
}

func (hungDex) GetVersion(context.Context, *dexapi.VersionReq) (*dexapi.VersionResp, error) {
	return &dexapi.VersionResp{Server: dex.MinVersion}, nil
}

func (hungDex) ListClients(context.Context, *dexapi.ListClientReq) (*dexapi.ListClientResp, error) {
	return &dexapi.ListClientResp{Clients: []*dexapi.ClientInfo{{
		Id:                dex.ClientID(identity.PlatformAccountID),
		AllowedConnectors: []string{identity.PlatformAccountID + ".bootstrap"},
	}}}, nil
}

func (hungDex) ListConnectors(ctx context.Context, _ *dexapi.ListConnectorReq) (*dexapi.ListConnectorResp, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (hungDex) CreateConnector(ctx context.Context, _ *dexapi.CreateConnectorReq) (*dexapi.CreateConnectorResp, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (hungDex) UpdateConnector(ctx context.Context, _ *dexapi.UpdateConnectorReq) (*dexapi.UpdateConnectorResp, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (hungDex) DeleteConnector(ctx context.Context, _ *dexapi.DeleteConnectorReq) (*dexapi.DeleteConnectorResp, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func runDex(run func() int) (code int, err error) {
	dir, err := os.MkdirTemp("", "dextest-")
	if err != nil {
		return 0, fmt.Errorf("creating Dex cert dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	a, terminate, err := startDex(context.Background(), dir)
	if err != nil {
		return 0, err
	}
	defer func() {
		if termErr := terminate(); termErr != nil && err == nil {
			err = termErr
		}
	}()

	addr = a
	certDir = dir

	return run(), nil
}

// startDex writes a throwaway PKI into dir and starts a Dex that uses it. It
// returns the address of Dex's gRPC API and a function that removes the
// container.
func startDex(ctx context.Context, dir string) (string, func() error, error) {
	if err := writePKI(dir); err != nil {
		return "", nil, err
	}

	files := []testcontainers.ContainerFile{
		{Reader: strings.NewReader(config), ContainerFilePath: "/etc/dex/config.yaml", FileMode: 0o644},
	}
	for _, name := range []string{"ca.pem", "server.pem", "server-key.pem"} {
		files = append(files, testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(dir, name),
			ContainerFilePath: "/etc/dex/" + name,
			FileMode:          0o644,
		})
	}

	ctr, err := testcontainers.Run(ctx, Image,
		// Run dex directly: the image's entrypoint renders the config
		// through gomplate first, which these tests don't need.
		testcontainers.WithEntrypoint("/usr/local/bin/dex"),
		testcontainers.WithCmd("serve", "/etc/dex/config.yaml"),
		testcontainers.WithEnv(map[string]string{"DEX_API_CONNECTORS_CRUD": "true"}),
		testcontainers.WithExposedPorts("5557/tcp", "5558/tcp"),
		testcontainers.WithFiles(files...),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/healthz/ready").WithPort("5558/tcp")),
	)
	terminate := func() error {
		if ctr == nil {
			return nil
		}
		if err := testcontainers.TerminateContainer(ctr); err != nil {
			return fmt.Errorf("removing Dex container: %w", err)
		}
		return nil
	}
	if err != nil {
		_ = terminate()
		return "", nil, fmt.Errorf("starting Dex container: %w", err)
	}

	host, err := ctr.Host(ctx)
	if err != nil {
		_ = terminate()
		return "", nil, fmt.Errorf("getting Dex container host: %w", err)
	}
	port, err := ctr.MappedPort(ctx, "5557/tcp")
	if err != nil {
		_ = terminate()
		return "", nil, fmt.Errorf("getting Dex API port: %w", err)
	}

	return net.JoinHostPort(host, port.Port()), terminate, nil
}

// writePKI writes a throwaway CA (ca.pem), Dex's API serving certificate for
// localhost and 127.0.0.1 (server.pem, server-key.pem), and a client
// certificate (client.pem, client-key.pem) into dir. It builds them directly
// because identitytest needs a testing.TB, which TestMain doesn't have.
func writePKI(dir string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generating CA key: %w", err)
	}
	caTmpl := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "dextest CA"},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caCert, err := sign(caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}

	leaves := []struct {
		name string
		tmpl *x509.Certificate
	}{
		{name: "server", tmpl: &x509.Certificate{
			Subject:     pkix.Name{CommonName: "localhost"},
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames:    []string{"localhost"},
			IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		}},
		{name: "client", tmpl: &x509.Certificate{
			Subject:     pkix.Name{CommonName: "tmprl-connector-api-controlplane"},
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		}},
	}
	for _, l := range leaves {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return fmt.Errorf("generating %s key: %w", l.name, err)
		}
		l.tmpl.KeyUsage = x509.KeyUsageDigitalSignature
		cert, err := sign(l.tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			return err
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return fmt.Errorf("encoding %s key: %w", l.name, err)
		}
		if err := writePEM(filepath.Join(dir, l.name+".pem"), "CERTIFICATE", cert.Raw); err != nil {
			return err
		}
		if err := writePEM(filepath.Join(dir, l.name+"-key.pem"), "EC PRIVATE KEY", keyDER); err != nil {
			return err
		}
	}

	return writePEM(filepath.Join(dir, "ca.pem"), "CERTIFICATE", caCert.Raw)
}

// sign issues tmpl, signed by parent's key signer, valid for a day.
func sign(tmpl, parent *x509.Certificate, pub *ecdsa.PublicKey, signer *ecdsa.PrivateKey) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, fmt.Errorf("generating serial: %w", err)
	}
	tmpl.SerialNumber = serial
	tmpl.NotBefore = time.Now().Add(-time.Hour)
	tmpl.NotAfter = time.Now().Add(24 * time.Hour)

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		return nil, fmt.Errorf("signing %s: %w", tmpl.Subject.CommonName, err)
	}

	return x509.ParseCertificate(der)
}

// writePEM writes one PEM block to path.
func writePEM(path, blockType string, der []byte) error {
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	return nil
}

// configFor is the dex.Config for the Dex at addr whose certificates are in
// dir.
func configFor(addr, dir string) dex.Config {
	return dex.Config{
		Addr:   addr,
		Issuer: issuer,
		// The test Dex serves its web endpoint at its issuer.
		WebURL:   issuer,
		CAFile:   filepath.Join(dir, "ca.pem"),
		CertFile: filepath.Join(dir, "client.pem"),
		KeyFile:  filepath.Join(dir, "client-key.pem"),
		Resolver: publicResolver{},
		// The config above enables Dex's placeholder connector.
		IgnoredConnectors: []string{"local"},
	}
}
