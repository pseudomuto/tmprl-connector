// Package worker runs the control plane's Temporal worker in an fx app.
//
// The worker polls temporal.TaskQueue and runs the site, task, and sweeper
// workflows and their activities (see workflows/site, workflows/task, and
// workflows/sweeper). For its whole life it also keeps the sweeper running
// with sweeper.Client.Run, which starts the sweeper's workflow again within
// sweeper.Interval of it ending. It's a separate process from the API server,
// with its own small config (config.Worker), so it never holds the issuing CA
// key, Dex credentials, or serving TLS material.
package worker
