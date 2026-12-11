// Package monitorcreds keeps the site health monitor's copies of Sites'
// Temporal credentials. For each Site with spec.monitoring.enabled and a
// spec.temporal.credentialsSecretName, the operator copies the recognized
// keys (taskruntime.CredentialFiles()) of that Secret, which lives in the
// operator's namespace next to the site's own credentials, into
// SecretName(site) in the monitor's namespace. The monitor reads only its
// own namespace, so it never sees a site's client key (ADR 0015).
//
// Unlike a task's copy, which lives as long as one Job and is never
// refreshed, this copy is kept in sync with its source, since the monitor
// runs for a long time and credentials rotate. It's deleted as soon as it
// isn't wanted (monitoring off, no spec.temporal or credentials Secret, a
// missing or empty source, or the Site deleted); the Site's controller
// reference is only the fallback. A Secret in the monitor namespace that the
// Site doesn't control is never changed or deleted, even when it has the
// copy's name.
package monitorcreds
