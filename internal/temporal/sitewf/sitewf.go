package sitewf

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
	"github.com/pseudomuto/tmprl-connector/internal/sitehealth"
)

const (
	// WorkflowType is the name the site workflow is registered under.
	WorkflowType = "Site"

	// HeartbeatUpdate is the update a site's heartbeat is delivered as. Its one
	// argument is a Heartbeat and its result a HeartbeatResult.
	HeartbeatUpdate = "heartbeat"

	// ErrTypeUnknownSite is the temporal.ApplicationError type the workflow and
	// its activities fail with when the control plane has no record of the
	// site. Client maps it to ErrUnknownSite.
	ErrTypeUnknownSite = "UnknownSite"

	// workflowIDPrefix starts every site workflow ID.
	workflowIDPrefix = "site"
)

// ErrUnknownSite is returned by Client.Heartbeat when the site's workflow
// rejects the heartbeat because the control plane has no record of the site.
var ErrUnknownSite = errors.New("site isn't registered on the control plane")

type (
	// Heartbeat is the status a site reports with each heartbeat. It carries
	// no identity: the workflow's ID names the site.
	Heartbeat struct {
		OperatorVersion string
		TasksEnabled    bool
		AllowedImages   []string
		// Health is the site health monitor's latest result, already
		// checked with sitehealth.Validate; nil when the heartbeat carries
		// none (monitoring is off, or the operator predates it).
		Health *Health
	}

	// Health is a site's health as its operator relayed it: the checks and
	// how long ago the monitor observed them, measured on the site.
	Health struct {
		Age    time.Duration
		Checks []sitehealth.Check
	}

	// HeartbeatResult is what a heartbeat hands back to its site: the tasks
	// it should run and the delivered tasks it should cancel.
	HeartbeatResult struct {
		// Tasks are the site's pending tasks, oldest first. It's empty when the
		// heartbeat said tasks are disabled, and it omits PENDING tasks whose
		// images the heartbeat's allowlist lacks.
		Tasks []Delivery
		// Cancel holds the IDs of delivered tasks with a cancel request.
		Cancel []string
	}

	// Delivery is a task as delivered to its site: what the site needs to run
	// its Job.
	Delivery struct {
		ID, Kind    string
		Manifest    []byte
		Permissions []Permission
		// TemporalAccess is whether the task's Job needs the site's Temporal
		// connection details.
		TemporalAccess bool
		// Retention is how long the site keeps the finished Job, or nil for
		// the site's default.
		Retention *time.Duration
	}

	// Permission is one Kubernetes RBAC rule a delivered task's Job needs.
	Permission struct {
		Verb, Group, Resource, Name string
	}
)

// WorkflowID returns the ID of the site workflow for accountID's site siteID:
// "site/<account>/<site>". Callers pass IDs that have already been validated.
func WorkflowID(accountID, siteID string) string {
	return workflowIDPrefix + "/" + accountID + "/" + siteID
}

// ParseWorkflowID splits a site workflow ID into its account and site IDs. It
// fails unless id has exactly the form WorkflowID produces and both IDs pass
// identity.ValidateAccountID and identity.ValidateSiteID.
func ParseWorkflowID(id string) (accountID, siteID string, err error) {
	parts := strings.Split(id, "/")
	if len(parts) != 3 || parts[0] != workflowIDPrefix {
		return "", "", fmt.Errorf("%q is not a site workflow ID: want %s/<account>/<site>", id, workflowIDPrefix)
	}

	if err := identity.ValidateAccountID(parts[1]); err != nil {
		return "", "", fmt.Errorf("parsing site workflow ID: %w", err)
	}

	if err := identity.ValidateSiteID(parts[2]); err != nil {
		return "", "", fmt.Errorf("parsing site workflow ID: %w", err)
	}

	return parts[1], parts[2], nil
}
