package auth_test

import (
	"errors"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/auth"
)

// fakeListen wraps net.Listen, failing the first v6Fails binds of [::1] with
// v6Err, and records every listener it hands out.
type fakeListen struct {
	v6Err   error
	v6Fails int

	mu        sync.Mutex
	v6Tries   int
	listeners []net.Listener
}

func TestListenLoopback(t *testing.T) {
	t.Parallel()

	inUse := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}
	noIPv6 := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EADDRNOTAVAIL)}
	denied := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EACCES)}

	t.Run("a port taken on [::1] is retried with a fresh port", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		require.NoError(t, ln.Close())
		f := &fakeListen{v6Err: inUse, v6Fails: 2}

		lns, port, err := auth.ListenLoopbackForTest(f.listen)
		require.NoError(t, err)
		t.Cleanup(func() { closeAll(lns) })

		require.Len(t, lns, 2)
		require.Equal(t, 3, f.v6Tries)
		for _, ln := range lns {
			require.Equal(t, port, ln.Addr().(*net.TCPAddr).Port)
		}
		requireOnlyOpen(t, f.listeners, lns)
	})

	t.Run("a port taken on [::1] every time gives up after 5 attempts", func(t *testing.T) {
		t.Parallel()
		f := &fakeListen{v6Err: inUse, v6Fails: 100}

		_, _, err := auth.ListenLoopbackForTest(f.listen)
		require.ErrorIs(t, err, syscall.EADDRINUSE)
		require.ErrorContains(t, err, "5 attempts")
		require.Equal(t, 5, f.v6Tries)
		requireOnlyOpen(t, f.listeners, nil)
	})

	t.Run("no IPv6 loopback listens on 127.0.0.1 alone", func(t *testing.T) {
		t.Parallel()
		f := &fakeListen{v6Err: noIPv6, v6Fails: 100}

		lns, _, err := auth.ListenLoopbackForTest(f.listen)
		require.NoError(t, err)
		t.Cleanup(func() { closeAll(lns) })

		require.Len(t, lns, 1)
		require.Equal(t, 1, f.v6Tries)
	})

	t.Run("any other [::1] failure isn't retried", func(t *testing.T) {
		t.Parallel()
		f := &fakeListen{v6Err: denied, v6Fails: 100}

		_, _, err := auth.ListenLoopbackForTest(f.listen)
		require.ErrorIs(t, err, syscall.EACCES)
		require.Equal(t, 1, f.v6Tries)
		requireOnlyOpen(t, f.listeners, nil)
	})
}

func (f *fakeListen) listen(network, address string) (net.Listener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if host == "::1" {
		f.v6Tries++
		if f.v6Tries <= f.v6Fails {
			return nil, f.v6Err
		}
	}

	ln, err := net.Listen(network, address)
	if err != nil {
		return nil, err
	}
	f.listeners = append(f.listeners, ln)
	return ln, nil
}

// requireOnlyOpen checks that of all the listeners handed out, only want are
// still open: every other one was closed.
func requireOnlyOpen(t *testing.T, all, want []net.Listener) {
	t.Helper()

	for _, ln := range all {
		addr := ln.Addr().(*net.TCPAddr)
		conn, err := net.Dial("tcp", net.JoinHostPort(addr.IP.String(), strconv.Itoa(addr.Port)))
		if err == nil {
			_ = conn.Close()
		}

		open := false
		for _, w := range want {
			open = open || w == ln
		}
		if open {
			require.NoError(t, err, "%s should be open", addr)
		} else {
			require.True(t, errors.Is(err, syscall.ECONNREFUSED), "%s should be closed, got %v", addr, err)
		}
	}
}

func closeAll(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close()
	}
}
