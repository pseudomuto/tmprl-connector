// Package site runs each site's entity workflow on the control plane worker.
//
// A site's workflow (ID sitewf.WorkflowID) is started by its first heartbeat
// and receives every later one as a sitewf.HeartbeatUpdate. It takes the
// site's account and ID only from its own workflow ID, never from its input
// or an update's arguments. When it starts it checks the site exists, and
// rejects every heartbeat with sitewf.ErrTypeUnknownSite and completes if it
// doesn't. Otherwise it writes the site's status to the store whenever the
// operator's reported status changes, and at most once a minute when only the
// contact time moves, so a site's heartbeats don't each cost a database write.
// When the site is deleted under it, the write fails with
// sitewf.ErrTypeUnknownSite and the workflow completes.
//
// Once a write records a new allowlist or tasks flag, or the site's first
// contact, the workflow nudges the workflow of each of the site's unfinished
// tasks (NudgeTasks lists them from the store), so each re-evaluates whether
// it's blocked against the row just written.
//
// The workflow continues as new when Temporal suggests it, carrying its State.
package site
