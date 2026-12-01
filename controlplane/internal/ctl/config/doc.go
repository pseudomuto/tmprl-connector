// Package config stores ctl's login contexts, like kubeconfig does for
// clusters.
//
// A context holds where to reach a control plane and the ID and refresh
// tokens for one login, so the file is a credential: it is written 0600 in a
// 0700 directory, replaced atomically, and refused when others can read it.
// A corrupt or over-permissive file is an error naming the file, never
// silently reset, because that would drop every other context.
//
// Callers that change the file, and anything that refreshes a token (Dex
// rotates refresh tokens, so a stale one is useless), go through Update, which
// holds an exclusive lock across load, change, and save so concurrent ctl
// processes serialize. ctl targets darwin and linux: the lock is
// syscall.Flock, built only for unix, so the package doesn't build elsewhere.
package config
