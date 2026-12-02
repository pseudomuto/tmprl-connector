package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/goccy/go-yaml"
)

// ErrNoContext is returned (wrapped) when a named context doesn't exist.
var ErrNoContext = errors.New("no such context")

type (
	// File is the contents of the contexts file.
	File struct {
		CurrentContext string    `yaml:"currentContext"`
		Contexts       []Context `yaml:"contexts"`
	}

	// Context is one login: the control plane it targets and the tokens
	// for it.
	Context struct {
		Name        string `yaml:"name"`
		URL         string `yaml:"url"`
		Account     string `yaml:"account"`
		GRPCAddress string `yaml:"grpcAddress"`
		Issuer      string `yaml:"issuer"`
		CAFile      string `yaml:"caFile"`
		Token       Token  `yaml:"token"`
		// Roles are the role names (such as ROLE_ADMIN) the control plane
		// reported for this login. They only decide what ctl shows; the
		// server decides what the caller may do.
		Roles []string `yaml:"roles,omitempty"`
	}

	// Token holds a context's OIDC tokens.
	Token struct {
		IDToken      string    `yaml:"idToken"`
		RefreshToken string    `yaml:"refreshToken,omitempty"`
		Expiry       time.Time `yaml:"expiry"`
	}
)

// DefaultPath returns the contexts file's location: $TMPRL_CTL_CONFIG, else
// $XDG_CONFIG_HOME/tmprl/ctl.yaml, else ~/.config/tmprl/ctl.yaml.
func DefaultPath() (string, error) {
	if p := os.Getenv("TMPRL_CTL_CONFIG"); p != "" {
		return p, nil
	}

	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "tmprl", "ctl.yaml"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory for the ctl config path: %w", err)
	}

	return filepath.Join(home, ".config", "tmprl", "ctl.yaml"), nil
}

// HasRole reports whether the context was logged in with role.
func (c Context) HasRole(role string) bool {
	return slices.Contains(c.Roles, role)
}

// Load reads the contexts file. A missing file, or one that's empty or only
// whitespace, is an empty File: neither holds a context, so nothing is lost by
// starting over. It fails, naming the file, if others can read it or it
// doesn't parse.
func Load(path string) (*File, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checking config file %s: %w", path, err)
	}

	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf(
			"config file %s is readable by others (mode %04o); run: chmod 600 %s",
			path, info.Mode().Perm(), path,
		)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file %s: %w", path, err)
	}

	f := &File{}
	if len(bytes.TrimSpace(data)) == 0 {
		return f, nil
	}

	if err := yaml.UnmarshalWithOptions(data, f, yaml.DisallowUnknownField()); err != nil {
		return nil, fmt.Errorf("parsing config file %s (fix or remove it): %w", path, err)
	}

	return f, nil
}

// Update loads the file under an exclusive lock, runs fn, and saves the result
// atomically. If fn or the load fails, nothing is written. Anything that
// refreshes a token should do so inside fn so concurrent ctl processes
// serialize.
func Update(path string, fn func(*File) error) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config directory %s: %w", dir, err)
	}

	unlock, err := lock(path + ".lock")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()

	f, err := Load(path)
	if err != nil {
		return err
	}

	if err := fn(f); err != nil {
		return err
	}

	return save(path, f)
}

// Get returns the named context, wrapping ErrNoContext if there is none.
func (f *File) Get(name string) (*Context, error) {
	for i := range f.Contexts {
		if f.Contexts[i].Name == name {
			return &f.Contexts[i], nil
		}
	}

	return nil, fmt.Errorf("context %q: %w", name, ErrNoContext)
}

// Current returns the current context.
func (f *File) Current() (*Context, error) {
	if f.CurrentContext == "" {
		return nil, errors.New("no current context; run: ctl login --account <account-id>")
	}

	return f.Get(f.CurrentContext)
}

// Put replaces the context with c's name, or appends c.
func (f *File) Put(c Context) {
	for i := range f.Contexts {
		if f.Contexts[i].Name == c.Name {
			f.Contexts[i] = c
			return
		}
	}

	f.Contexts = append(f.Contexts, c)
}

// Remove deletes the named context, clearing CurrentContext if it was that
// one. It wraps ErrNoContext if there is no such context.
func (f *File) Remove(name string) error {
	i := slices.IndexFunc(f.Contexts, func(c Context) bool { return c.Name == name })
	if i < 0 {
		return fmt.Errorf("context %q: %w", name, ErrNoContext)
	}

	f.Contexts = slices.Delete(f.Contexts, i, i+1)
	if f.CurrentContext == name {
		f.CurrentContext = ""
	}

	return nil
}

// save writes f to path through a 0600 temp file in the same directory and a
// rename, so readers never see a partial file. It then syncs the directory so
// the rename itself survives a crash: otherwise a crash right after a token
// refresh could bring back the old file, whose refresh token Dex has already
// rotated away. A failed directory sync is reported after the rename, so the
// new file is already in place when save returns that error: the next read
// sees it, it just isn't known to be durable.
func save(path string, f *File) error {
	data, err := yaml.Marshal(f)
	if err != nil {
		return fmt.Errorf("encoding config file %s: %w", path, err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating temporary config file for %s: %w", path, err)
	}

	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}

	if err := tmp.Chmod(0o600); err != nil {
		return cleanup(fmt.Errorf("setting mode of %s: %w", tmp.Name(), err))
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(fmt.Errorf("writing %s: %w", tmp.Name(), err))
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(fmt.Errorf("syncing %s: %w", tmp.Name(), err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("closing %s: %w", tmp.Name(), err))
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return cleanup(fmt.Errorf("replacing config file %s: %w", path, err))
	}

	return syncDir(filepath.Dir(path))
}

// syncDir fsyncs dir, making a rename into it durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("opening config directory %s to sync it: %w", dir, err)
	}

	if err := d.Sync(); err != nil {
		_ = d.Close()
		return fmt.Errorf("syncing config directory %s: %w", dir, err)
	}

	return d.Close()
}
