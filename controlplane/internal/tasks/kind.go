package tasks

import (
	"encoding/json"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"
	batchv1 "k8s.io/api/batch/v1"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
)

var (
	// ErrUnknownKind means no kind has the requested name.
	ErrUnknownKind = errors.New("unknown task kind")

	// ErrKindUnavailable means the kind exists but has no configured image,
	// so tasks of that kind can't be created.
	ErrKindUnavailable = errors.New("task kind isn't available")
)

type (
	// Kind is one kind of task. Implementations are stateless and safe for
	// concurrent use.
	Kind interface {
		// Name is the kind's identifier, as callers name it.
		Name() string

		// Description says what the kind does, for people choosing one.
		Description() string

		// NewParams returns an empty message to decode and validate a task's
		// params into.
		NewParams() proto.Message

		// Permissions are what the task's Job needs from the Kubernetes API.
		// They are fixed per kind, never taken from params.
		Permissions() []store.TaskPermission

		// TemporalAccess reports whether the kind's Job needs the site's
		// Temporal connection details. The site still decides which images
		// get them.
		TemporalAccess() bool

		// Job builds the Job that runs the task with params, in image. It sets
		// no namespace, name, or service account; the operator does.
		Job(params proto.Message, image string) (*batchv1.Job, error)

		// RunDeadline is how long the Job may run once started.
		RunDeadline() time.Duration
	}

	// Prepared is a validated task, ready to store.
	Prepared struct {
		Kind             string
		Params, Manifest json.RawMessage
		Images           []string
		Permissions      []store.TaskPermission
		TemporalAccess   bool
	}

	// InvalidParamsError says why params were rejected; its message is safe to
	// return to the caller.
	InvalidParamsError struct{ Reason string }
)

func (e *InvalidParamsError) Error() string { return "invalid task params: " + e.Reason }
