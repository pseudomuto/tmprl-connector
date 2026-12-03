package sitewf

import (
	"errors"
	"fmt"
	"strings"

	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// WorkflowType is the name the site workflow is registered under.
	WorkflowType = "Site"

	// HeartbeatUpdate is the update a site's heartbeat is delivered as. Its one
	// argument is a Heartbeat.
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

// Heartbeat is the status a site reports with each heartbeat. It carries no
// identity: the workflow's ID names the site.
type Heartbeat struct {
	OperatorVersion string
	TasksEnabled    bool
	AllowedImages   []string
}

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
