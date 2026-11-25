// Package db holds the control plane's database schema and the migrations
// that build it.
//
// schema.sql is the desired state and the only SQL file to edit by hand.
// Atlas generates the goose-format files in migrations/ from it (`dev
// migrate:diff <name>`), and the server applies them with goose
// (`controlplane migrate up`). This package exists only to embed those files,
// since an embed directive can't reach a parent directory, so the store can't
// embed them itself.
package db

import (
	"embed"
	"io/fs"
)

var (
	//go:embed migrations/*.sql
	embedded embed.FS

	// Migrations holds the generated goose migrations at its root, ready to
	// hand to a goose Provider. It excludes atlas.sum, which only Atlas reads.
	Migrations = mustSub(embedded, "migrations")
)

// mustSub returns the subtree of fsys rooted at dir. It panics on failure,
// which can only mean the go:embed pattern above changed shape.
func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}

	return sub
}
