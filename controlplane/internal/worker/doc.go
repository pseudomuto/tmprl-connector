// Package worker runs the control plane's Temporal worker in an fx app.
//
// The worker polls temporal.TaskQueue and runs the site workflow (see
// workflows/site). It's a separate process from the API server, with its own
// small config (config.Worker), so it never holds the issuing CA key, Dex
// credentials, or serving TLS material.
package worker
