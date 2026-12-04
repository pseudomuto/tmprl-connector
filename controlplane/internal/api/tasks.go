package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pseudomuto/tmprl-connector/controlplane/api/taskadmin/v1"
	tasksv1 "github.com/pseudomuto/tmprl-connector/controlplane/api/tasks/v1"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/store"
	"github.com/pseudomuto/tmprl-connector/controlplane/internal/tasks"
	"github.com/pseudomuto/tmprl-connector/internal/identity"
)

const (
	// workflowCallTimeout bounds each call to Temporal for a task's
	// workflow, which runs detached from the caller's context.
	workflowCallTimeout = 5 * time.Second

	// scheduleFailedReason is the state reason of a task whose workflow
	// couldn't be started.
	scheduleFailedReason = "couldn't schedule the task"
)

var (
	// errInvalidPageToken is the status for a page token that doesn't mark
	// a position in a task listing.
	errInvalidPageToken = status.Error(codes.InvalidArgument, "invalid page token")

	// taskStates maps the store's task states to their API form.
	taskStates = map[store.TaskState]tasksv1.State{
		store.TaskBlocked:   tasksv1.State_STATE_BLOCKED,
		store.TaskPending:   tasksv1.State_STATE_PENDING,
		store.TaskAccepted:  tasksv1.State_STATE_ACCEPTED,
		store.TaskRunning:   tasksv1.State_STATE_RUNNING,
		store.TaskSucceeded: tasksv1.State_STATE_SUCCEEDED,
		store.TaskFailed:    tasksv1.State_STATE_FAILED,
		store.TaskCancelled: tasksv1.State_STATE_CANCELLED,
		store.TaskExpired:   tasksv1.State_STATE_EXPIRED,
	}
)

type (
	// taskWorkflows starts and nudges tasks' workflows; *taskwf.Client
	// implements it.
	taskWorkflows interface {
		Start(ctx context.Context, accountID, taskID string) error
		Nudge(ctx context.Context, accountID, taskID string) error
	}

	// TasksService implements the tasks.v1.TasksService gRPC API: any
	// signed-in user reads their own account's tasks.
	//
	// Every RPC acts on the caller's own account, taken from its tenant
	// (identity.TenantFromContext), never from the request, so another
	// account's task is NOT_FOUND, and a page token from another account's
	// listing only ever pages through the caller's tasks. The server's
	// policy requires an account but no role.
	//
	// It embeds UnimplementedTasksServiceServer (by value, as gRPC requires)
	// so RPCs added to the proto later return codes.Unimplemented until
	// they're implemented here. Requests are validated by the server's
	// protovalidate interceptor before they reach these methods.
	//
	// Errors are gRPC status errors: NotFound for an unknown task,
	// InvalidArgument for a page token that isn't one, and Internal
	// (logged, with the cause kept out of the response) otherwise.
	TasksService struct {
		tasksv1.UnimplementedTasksServiceServer
		taskService
	}

	// TaskAdminService implements the taskadmin.v1.TaskAdminService gRPC
	// API, which lets global admins create, read, and cancel tasks for any
	// account's sites. Its RPCs act on the account ID in the request, which
	// is why it's a separate service from TasksService: the server's policy
	// requires a global admin for every RPC here.
	//
	// It embeds UnimplementedTaskAdminServiceServer by value. Errors are
	// gRPC status errors: NotFound for an unknown task, site, or account,
	// InvalidArgument for an unknown kind, params the kind rejects, or a
	// bad page token, FailedPrecondition for a kind without an image, a
	// deleted account, or cancelling a task already delivered to its site
	// or finished, Unavailable when a new task's workflow couldn't be
	// started (the task is then FAILED), and Internal (logged, with the
	// cause kept out of the response) otherwise.
	TaskAdminService struct {
		taskadmin.UnimplementedTaskAdminServiceServer
		taskService
	}

	// taskService does the work for both task services, on whichever
	// account they pass. Callers are responsible for choosing that account;
	// the store scopes every lookup to it, so a task ID never chooses it.
	taskService struct {
		store     *store.Store
		registry  *tasks.Registry
		workflows taskWorkflows
		logger    logr.Logger
	}

	// taskListing is what ListTasks asks for, from either service's request.
	taskListing struct {
		siteID    string
		state     tasksv1.State
		pageSize  int32
		pageToken string
	}
)

// GetTask returns one task of the caller's account.
func (s *TasksService) GetTask(ctx context.Context, req *tasksv1.GetTaskRequest) (*tasksv1.GetTaskResponse, error) {
	task, err := s.get(ctx, accountID(ctx), req.GetId())
	if err != nil {
		return nil, err
	}

	return tasksv1.GetTaskResponse_builder{Task: task}.Build(), nil
}

// ListTasks returns a page of the caller's account's tasks, newest first.
// See taskService.list for the page token.
func (s *TasksService) ListTasks(ctx context.Context, req *tasksv1.ListTasksRequest) (*tasksv1.ListTasksResponse, error) {
	page, next, err := s.list(ctx, accountID(ctx), taskListing{
		siteID:    req.GetSiteId(),
		state:     req.GetState(),
		pageSize:  req.GetPageSize(),
		pageToken: req.GetPageToken(),
	})
	if err != nil {
		return nil, err
	}

	return tasksv1.ListTasksResponse_builder{Tasks: page, NextPageToken: new(next)}.Build(), nil
}

// CancelTask cancels a task of the requested account that hasn't been
// delivered to its site yet (BLOCKED or PENDING), then nudges its workflow
// so it notices. For a delivered task (ACCEPTED or RUNNING) it requests
// cancellation instead: the task keeps its state and gets a
// cancel_requested_time, and the site carries the cancellation out on its
// next heartbeat. A finished task is FailedPrecondition. A failed nudge is
// logged, not returned: the request is already recorded, and the workflow
// finds it the next time it reads the task.
func (s *TaskAdminService) CancelTask(
	ctx context.Context,
	req *taskadmin.CancelTaskRequest,
) (*taskadmin.CancelTaskResponse, error) {
	t, err := s.store.CancelTask(ctx, req.GetAccountId(), req.GetId())
	if errors.Is(err, store.ErrInvalidTransition) {
		return nil, status.Error(codes.FailedPrecondition, "task can no longer be cancelled")
	}
	if err != nil {
		return nil, s.error(err, "cancelling task", req.GetId())
	}

	wfCtx, cancel := workflowContext(ctx)
	defer cancel()
	if err := s.workflows.Nudge(wfCtx, t.AccountID, t.ID); err != nil {
		s.logger.Error(err, "nudging the cancelled task's workflow", "account", t.AccountID, "task", t.ID)
	}

	task, err := s.proto(t)
	if err != nil {
		return nil, err
	}

	return taskadmin.CancelTaskResponse_builder{Task: task}.Build(), nil
}

// CreateTask validates the kind and params, stores a BLOCKED task for the
// requested account's site, and starts its workflow. If the workflow can't
// be started the task is moved to FAILED and the RPC is Unavailable, so
// retrying creates a fresh task rather than leaving one nothing will run.
func (s *TaskAdminService) CreateTask(
	ctx context.Context,
	req *taskadmin.CreateTaskRequest,
) (*taskadmin.CreateTaskResponse, error) {
	prepared, err := s.registry.Prepare(req.GetKind(), req.GetParams())
	if err != nil {
		return nil, s.prepareError(err, req.GetKind())
	}

	// The policy only lets a global admin in, so a missing tenant means the
	// wiring is broken: refuse rather than record a task nobody created.
	tenant, ok := identity.TenantFromContext(ctx)
	if !ok || tenant.AccountID == "" {
		s.logger.Error(errors.New("no tenant in context"), "creating task")
		return nil, status.Error(codes.Internal, "creating task failed")
	}

	nt := store.NewTask{
		AccountID:      req.GetAccountId(),
		SiteID:         req.GetSiteId(),
		Kind:           prepared.Kind,
		Params:         prepared.Params,
		Manifest:       prepared.Manifest,
		Images:         prepared.Images,
		Permissions:    prepared.Permissions,
		CreatedBy:      tenant.Principal.Name,
		CreatedByEmail: tenant.Principal.Email,
		TemporalAccess: prepared.TemporalAccess,
	}
	if req.HasRetention() {
		nt.Retention = new(req.GetRetention().AsDuration())
	}

	t, err := s.store.CreateTask(ctx, nt)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "site not found")
		}
		return nil, s.error(err, "creating task", "")
	}

	if err := s.start(ctx, t); err != nil {
		s.logger.Error(err, "starting the task's workflow", "account", t.AccountID, "task", t.ID)
		s.failUnscheduled(ctx, t)
		return nil, status.Error(codes.Unavailable, "couldn't schedule the task, try again")
	}

	task, err := s.proto(t)
	if err != nil {
		return nil, err
	}

	return taskadmin.CreateTaskResponse_builder{Task: task}.Build(), nil
}

// GetTask returns one task of the requested account.
func (s *TaskAdminService) GetTask(ctx context.Context, req *taskadmin.GetTaskRequest) (*taskadmin.GetTaskResponse, error) {
	task, err := s.get(ctx, req.GetAccountId(), req.GetId())
	if err != nil {
		return nil, err
	}

	return taskadmin.GetTaskResponse_builder{Task: task}.Build(), nil
}

// ListTaskKinds returns the kinds that have an image, ordered by name.
func (s *TaskAdminService) ListTaskKinds(
	context.Context,
	*taskadmin.ListTaskKindsRequest,
) (*taskadmin.ListTaskKindsResponse, error) {
	available := s.registry.Available()
	kinds := make([]*taskadmin.TaskKind, 0, len(available))
	for _, k := range available {
		kinds = append(kinds, taskadmin.TaskKind_builder{
			Name:        new(k.Name()),
			Description: new(k.Description()),
			Image:       new(s.registry.Image(k.Name())),
			Permissions: permissionProtos(k.Permissions()),
		}.Build())
	}

	return taskadmin.ListTaskKindsResponse_builder{Kinds: kinds}.Build(), nil
}

// ListTasks returns a page of the requested account's tasks, newest first.
// See taskService.list for the page token.
func (s *TaskAdminService) ListTasks(
	ctx context.Context,
	req *taskadmin.ListTasksRequest,
) (*taskadmin.ListTasksResponse, error) {
	page, next, err := s.list(ctx, req.GetAccountId(), taskListing{
		siteID:    req.GetSiteId(),
		state:     req.GetState(),
		pageSize:  req.GetPageSize(),
		pageToken: req.GetPageToken(),
	})
	if err != nil {
		return nil, err
	}

	return taskadmin.ListTasksResponse_builder{Tasks: page, NextPageToken: new(next)}.Build(), nil
}

// error converts a store error from doing what to task taskID into a status
// error, logging anything unexpected.
func (s *taskService) error(err error, what, taskID string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return status.Error(codes.NotFound, "task not found")
	case errors.Is(err, store.ErrAccountDeleted):
		return status.Error(codes.FailedPrecondition, "account is deleted")
	case errors.Is(err, store.ErrInvalidTransition):
		return status.Error(codes.FailedPrecondition, "task isn't in a state that allows this")
	default:
		s.logger.Error(err, what, "task", taskID)
		return status.Error(codes.Internal, what+" failed")
	}
}

// failUnscheduled moves t, whose workflow couldn't be started, to FAILED.
// It gets its own context, detached from the caller's and from the start's,
// which may have run out: otherwise the task would stay BLOCKED with no
// workflow to run or expire it. A failure here is only logged.
func (s *taskService) failUnscheduled(ctx context.Context, t *store.Task) {
	failCtx, cancel := workflowContext(ctx)
	defer cancel()

	if _, err := s.store.FailTask(failCtx, t.AccountID, t.ID, scheduleFailedReason); err != nil {
		s.logger.Error(err, "failing the unscheduled task", "account", t.AccountID, "task", t.ID)
	}
}

// get returns accountID's task id in its API form.
func (s *taskService) get(ctx context.Context, accountID, id string) (*tasksv1.Task, error) {
	t, err := s.store.GetTask(ctx, accountID, id)
	if err != nil {
		return nil, s.error(err, "getting task", id)
	}

	return s.proto(t)
}

// list returns a page of accountID's tasks matching l, newest first, and the
// token for the next page, which is empty on the last one. A page size of 0
// means defaultPageSize.
//
// The page token is the base64url (no padding) encoding of the last task's
// creation time (RFC 3339 with nanoseconds) and ID, separated by a space.
// It only marks a position: the account always comes from accountID, so a
// token from another account's listing can't reach that account's tasks. A
// token that isn't one is InvalidArgument.
//
// A task whose stored JSON can't be converted fails its whole page with
// Internal, as GetTask fails for it, rather than leaving it out. The store
// refuses results that couldn't be converted, so only a row written around
// it can do that.
func (s *taskService) list(ctx context.Context, accountID string, l taskListing) ([]*tasksv1.Task, string, error) {
	after, err := decodeTaskPageToken(l.pageToken)
	if err != nil {
		return nil, "", errInvalidPageToken
	}

	size := int(l.pageSize)
	if size == 0 {
		size = defaultPageSize
	}

	filter := store.TaskFilter{SiteID: l.siteID, After: after, Limit: size + 1}
	if l.state != tasksv1.State_STATE_UNSPECIFIED {
		if filter.State, err = storeTaskState(l.state); err != nil {
			// The proto only allows defined states, so this is a state
			// added to the proto without a mapping here.
			s.logger.Error(err, "listing tasks")
			return nil, "", status.Error(codes.Internal, "listing tasks failed")
		}
	}

	// Ask for one more than a page, to learn whether there's another one
	// without returning an empty trailing page.
	found, err := s.store.ListTasks(ctx, accountID, filter)
	if err != nil {
		if errors.Is(err, store.ErrInvalidCursor) {
			return nil, "", errInvalidPageToken
		}
		return nil, "", s.error(err, "listing tasks", "")
	}

	next := ""
	if len(found) > size {
		found = found[:size]
		next = encodeTaskPageToken(found[size-1])
	}

	page := make([]*tasksv1.Task, len(found))
	for i, t := range found {
		if page[i], err = s.proto(t); err != nil {
			return nil, "", err
		}
	}

	return page, next, nil
}

// prepareError converts an error from preparing a task of kind into a
// status error, logging anything unexpected. An InvalidParamsError's reason
// is safe to return; it's built to be.
func (s *taskService) prepareError(err error, kind string) error {
	if invalid, ok := errors.AsType[*tasks.InvalidParamsError](err); ok {
		return status.Error(codes.InvalidArgument, invalid.Error())
	}

	switch {
	case errors.Is(err, tasks.ErrUnknownKind):
		return status.Errorf(codes.InvalidArgument, "unknown task kind %q", kind)
	case errors.Is(err, tasks.ErrKindUnavailable):
		return status.Errorf(codes.FailedPrecondition, "task kind %q isn't available", kind)
	default:
		s.logger.Error(err, "preparing task", "kind", kind)
		return status.Error(codes.Internal, "preparing task failed")
	}
}

// start starts t's workflow. The task exists now, so starting it mustn't
// depend on the caller staying connected.
func (s *taskService) start(ctx context.Context, t *store.Task) error {
	startCtx, cancel := workflowContext(ctx)
	defer cancel()

	return s.workflows.Start(startCtx, t.AccountID, t.ID)
}

// proto converts t to its API form, logging and returning Internal if its
// stored JSON or state can't be converted.
func (s *taskService) proto(t *store.Task) (*tasksv1.Task, error) {
	task, err := taskProto(t)
	if err != nil {
		s.logger.Error(err, "converting task", "account", t.AccountID, "task", t.ID)
		return nil, status.Error(codes.Internal, "reading task failed")
	}

	return task, nil
}

// decodeTaskPageToken returns the position a task page token marks, or nil
// for the empty token (the first page). The store checks the ID.
func decodeTaskPageToken(token string) (*store.TaskCursor, error) {
	if token == "" {
		return nil, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("decoding page token: %w", err)
	}

	at, id, ok := strings.Cut(string(raw), " ")
	if !ok {
		return nil, errors.New("page token has no ID")
	}

	createdAt, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, fmt.Errorf("parsing page token time: %w", err)
	}

	return &store.TaskCursor{CreatedAt: createdAt, ID: id}, nil
}

// encodeTaskPageToken returns the page token for the page after t.
func encodeTaskPageToken(t *store.Task) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.CreatedAt.UTC().Format(time.RFC3339Nano) + " " + t.ID))
}

// permissionProtos converts a kind's or task's permissions to their API
// form.
func permissionProtos(perms []store.TaskPermission) []*tasksv1.Permission {
	out := make([]*tasksv1.Permission, len(perms))
	for i, p := range perms {
		out[i] = tasksv1.Permission_builder{
			Verb:     new(p.Verb),
			Group:    new(p.Group),
			Resource: new(p.Resource),
			Name:     new(p.Name),
		}.Build()
	}

	return out
}

// storeTaskState returns the store's form of an API task state.
func storeTaskState(state tasksv1.State) (store.TaskState, error) {
	for s, v := range taskStates {
		if v == state {
			return s, nil
		}
	}

	return "", fmt.Errorf("no store state for %v", state)
}

// structProto decodes stored JSON into a Struct, or returns nil for none.
func structProto(raw []byte) (*structpb.Struct, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	s := new(structpb.Struct)
	if err := protojson.Unmarshal(raw, s); err != nil {
		return nil, err
	}

	return s, nil
}

// taskProto converts a stored task to its API form. finished_at, retention,
// result, and cancel_requested_time are only set when the task has them.
func taskProto(t *store.Task) (*tasksv1.Task, error) {
	state, ok := taskStates[t.State]
	if !ok {
		return nil, fmt.Errorf("unknown task state %q", t.State)
	}

	params, err := structProto(t.Params)
	if err != nil {
		return nil, fmt.Errorf("decoding params: %w", err)
	}

	manifest, err := structProto(t.Manifest)
	if err != nil {
		return nil, fmt.Errorf("decoding manifest: %w", err)
	}

	result, err := structProto(t.Result)
	if err != nil {
		return nil, fmt.Errorf("decoding result: %w", err)
	}

	b := tasksv1.Task_builder{
		AccountId:      new(t.AccountID),
		SiteId:         new(t.SiteID),
		Id:             new(t.ID),
		Kind:           new(t.Kind),
		State:          state.Enum(),
		StateReason:    new(t.StateReason),
		Params:         params,
		Manifest:       manifest,
		Result:         result,
		Images:         t.Images,
		Permissions:    permissionProtos(t.Permissions),
		CreatedBy:      new(t.CreatedBy),
		CreatedByEmail: new(t.CreatedByEmail),
		CreatedAt:      timestamppb.New(t.CreatedAt),
		UpdatedAt:      timestamppb.New(t.UpdatedAt),
	}
	if t.Retention != nil {
		b.Retention = durationpb.New(*t.Retention)
	}
	if t.FinishedAt != nil {
		b.FinishedAt = timestamppb.New(*t.FinishedAt)
	}
	if t.CancelRequestedAt != nil {
		b.CancelRequestedTime = timestamppb.New(*t.CancelRequestedAt)
	}

	return b.Build(), nil
}

// workflowContext returns a context for work that must outlive the
// caller's context (keeping its values), such as a call to Temporal or
// cleaning up after one, bounded by workflowCallTimeout.
func workflowContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), workflowCallTimeout)
}
