// Package monitor is the site health monitor: for each Site with
// spec.monitoring.enabled, it checks the Site's Temporal cluster and
// Prometheus (the checks package) every interval and writes the results to
// the Site's SiteHealth, which the operator relays to the control plane.
//
// It reads a Site's credentials only from the operator's copy in the
// monitor's own namespace (monitorcreds), never the operator's namespace,
// and it never talks to the data plane. It's the only writer of SiteHealth,
// each named for its Site and controlled by it. Reasons are fixed strings
// per outcome; causes are only logged (ADR 0015).
//
// Recoveries are damped (Tracker): a check moves to a worse state on the
// first run that sees it, but to a better state, or into UNKNOWN, only once
// that many runs in a row agree, so a flapping check can't write and log a
// change on every run, and a Prometheus blip doesn't hide what the other
// runs saw. It leaves UNKNOWN as soon as it can evaluate again. State lives
// in memory, so a restart reports the next run as observed, which never
// claims better than reality.
package monitor
