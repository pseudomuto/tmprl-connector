package store

import (
	"context"
	"time"

	"go.uber.org/fx"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/config"
)

// openConnectTimeout bounds connecting to the database while the fx app is
// built, matching the server's own startup timeout.
const openConnectTimeout = 30 * time.Second

// Module adds a *Store to an fx app, connected to the Postgres database at
// the config.DatabaseURL the graph provides (config.FromFile and
// config.WorkerFromFile both do, through app.Run's Options.Config). The app
// fails to build if the database can't be reached within 30 seconds. Like
// Open, it doesn't check or change the schema.
//
// The store is closed when the app stops, after everything that depends on
// it has stopped (fx stops in reverse dependency order), so a server draining
// RPCs can still reach the database.
var Module = fx.Module("store", fx.Provide(provideStore))

// storeParams is what provideStore needs from the graph.
type storeParams struct {
	fx.In

	DatabaseURL config.DatabaseURL
	Lifecycle   fx.Lifecycle
}

// provideStore opens the store for the fx graph and closes it when the app
// stops.
func provideStore(p storeParams) (*Store, error) {
	ctx, cancel := context.WithTimeout(context.Background(), openConnectTimeout)
	defer cancel()

	s, err := Open(ctx, string(p.DatabaseURL))
	if err != nil {
		return nil, err
	}

	p.Lifecycle.Append(fx.StopHook(s.Close))
	return s, nil
}
