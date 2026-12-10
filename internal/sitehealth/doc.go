// Package sitehealth is the one place the site health rules change: the
// states a check or site can be in, how a site's overall state follows from
// its checks, and every rule a health report must pass.
//
// The monitor writes check results, the operator relays them on the
// heartbeat, the data plane checks them, and the control plane's store checks
// them again before storing them, all with this package, so the rules can't
// drift between them. The encodings that can't import Go (SQL, the schema,
// the protos) are pinned to it by tests.
//
// A site's overall state is always derived with Overall, never sent or
// stored as reported, so a site can't claim a state its checks don't
// support.
//
// The reserved MonitorCheck must stand alone. When the monitor is stale or
// hasn't reported, the operator sends only that check, Unknown, instead of
// the last checks it saw: Overall ignores Unknown checks next to evaluated
// ones, so adding it to stale Healthy checks would still read Healthy.
//
// The package is pure, with no Temporal, gRPC, Kubernetes, or database
// imports, so every component can share it.
package sitehealth
