package ctl

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/urfave/cli/v3"

	sitesv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/sites/v1"
)

const (
	certFileName = "site.pem"
	keyFileName  = "site-key.pem"
)

// issueCertificateCommand is sites issue-certificate. By default it makes a
// key on this machine, so only a CSR ever leaves it; with --csr the caller
// brings their own CSR and keeps the key.
func (e Env) issueCertificateCommand() *cli.Command {
	return &cli.Command{
		Name:      "issue-certificate",
		Usage:     "Issue a site's client certificate.",
		ArgsUsage: "<id>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "out-dir", Value: ".", Usage: "Where to write " + certFileName + " and " + keyFileName + "."},
			&cli.StringFlag{Name: "csr", Usage: "Sign this PEM CSR instead of generating a key (writes only " + certFileName + ")."},
			&cli.BoolFlag{Name: "force", Usage: "Replace existing files."},
		},
		Action: e.issueCertificate,
	}
}

func (e Env) issueCertificate(ctx context.Context, cmd *cli.Command) error {
	id, err := siteArg(cmd)
	if err != nil {
		return err
	}

	var (
		dir      = cmd.String("out-dir")
		csrFile  = cmd.String("csr")
		certPath = filepath.Join(dir, certFileName)
		keyPath  = filepath.Join(dir, keyFileName)
		targets  = []string{certPath}
	)
	if csrFile == "" {
		targets = append(targets, keyPath)
	}

	if !cmd.Bool("force") {
		for _, p := range targets {
			if _, err := os.Lstat(p); err == nil {
				return fmt.Errorf("%s already exists: use --force to replace it", p)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("checking for %s: %w", p, err)
			}
		}
	}

	var (
		csrPEM []byte
		key    *ecdsa.PrivateKey
	)
	if csrFile != "" {
		if csrPEM, err = readCSR(csrFile); err != nil {
			return err
		}
	} else if key, csrPEM, err = newKeyAndCSR(); err != nil {
		return err
	}

	conn, _, err := e.conn(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	resp, err := sitesv1.NewSitesServiceClient(conn).IssueCertificate(ctx, sitesv1.IssueCertificateRequest_builder{
		SiteId: &id,
		Csr:    csrPEM,
	}.Build())
	if err != nil {
		return fmt.Errorf("issuing a certificate for site %q: %w", id, err)
	}

	chain := resp.GetCertificate().GetChain()
	leaf, err := parseLeaf(chain)
	if err != nil {
		return err
	}
	if key != nil && !key.PublicKey.Equal(leaf.PublicKey) {
		return errors.New("the issued certificate isn't for the generated key: nothing was written")
	}

	if key != nil {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return fmt.Errorf("encoding the private key: %w", err)
		}
		if err := writeFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
			return err
		}
	}
	if err := writeFile(certPath, chain, 0o644); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(e.Stdout, "Certificate expires %s\n", leaf.NotAfter.UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(e.Stdout, "Certificate chain: %s\n", certPath)
	if key != nil {
		_, _ = fmt.Fprintf(e.Stdout, "Private key: %s\n", keyPath)
	}

	return nil
}

// readCSR reads a PEM CERTIFICATE REQUEST and returns it unchanged.
func readCSR(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the CSR: %w", err)
	}

	if block, _ := pem.Decode(data); block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, fmt.Errorf("%s doesn't hold a PEM CERTIFICATE REQUEST", path)
	}

	return data, nil
}

// newKeyAndCSR makes an ECDSA P-256 key and a PEM CSR for it. The CSR has no
// subject or SANs: the control plane sets the identity and only uses the key.
func newKeyAndCSR() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generating a private key: %w", err)
	}

	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return nil, nil, fmt.Errorf("creating a CSR: %w", err)
	}

	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// parseLeaf returns the first certificate of a PEM chain.
func parseLeaf(chain []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(chain)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("the response's certificate chain isn't PEM: nothing was written")
	}

	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing the issued certificate: %w", err)
	}

	return leaf, nil
}

// writeFile atomically replaces path with data. The file is created with mode
// (not subject to the umask, and never wider mid-write), so a private key is
// never readable by others, even when an older file had looser permissions.
func writeFile(path string, data []byte, mode os.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("creating %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()

	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(data)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	return nil
}
