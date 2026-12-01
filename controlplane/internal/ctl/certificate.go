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

// stagedFile is a file to write: its destination, content, and permissions.
type stagedFile struct {
	path string
	data []byte
	mode os.FileMode
}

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

	files := []stagedFile{{path: certPath, data: chain, mode: 0o644}}
	if key != nil {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return fmt.Errorf("encoding the private key: %w", err)
		}
		files = append(files, stagedFile{
			path: keyPath,
			data: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
			mode: 0o600,
		})
	}
	if err := writeAll(files); err != nil {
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

// writeAll writes every file, replacing each path only after all of them are
// fully written to temp files beside them, so a failure while writing leaves
// the old files as they were and never a new key beside an old certificate.
// Temp files are removed on failure.
//
// A failure of the renames themselves can still leave some files replaced. And
// the check that a file doesn't exist (without --force) runs before the RPC, so
// a file created while it runs is replaced by the rename. Both are accepted:
// the window is small and the next run fixes either.
func writeAll(files []stagedFile) (err error) {
	var temps []string
	defer func() {
		if err != nil {
			for _, t := range temps {
				_ = os.Remove(t)
			}
		}
	}()

	for _, f := range files {
		tmp, err := stage(f)
		if err != nil {
			return err
		}
		temps = append(temps, tmp)
	}

	for i, f := range files {
		if err := os.Rename(temps[i], f.path); err != nil {
			return fmt.Errorf("writing %s: %w", f.path, err)
		}
		// Renamed: nothing left to clean up for it.
		temps[i] = ""
	}

	return nil
}

// stage writes f's data to a new temp file beside f.path and returns its
// name. The file is created with f.mode (not subject to the umask, and never
// wider mid-write), so a private key is never readable by others, even when
// an older file had looser permissions.
func stage(f stagedFile) (name string, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(f.path), "."+filepath.Base(f.path)+".*")
	if err != nil {
		return "", fmt.Errorf("creating %s: %w", f.path, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()

	if err = tmp.Chmod(f.mode); err == nil {
		_, err = tmp.Write(f.data)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", f.path, err)
	}

	return tmp.Name(), nil
}
