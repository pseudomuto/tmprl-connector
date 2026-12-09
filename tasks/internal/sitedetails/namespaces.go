package sitedetails

import (
	"context"
	"fmt"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/operatorservice/v1"
	"go.temporal.io/api/workflowservice/v1"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// systemNamespace is the server's own namespace, left out of the report.
	systemNamespace = "temporal-system"

	// namespacesPageSize is how many namespaces each ListNamespaces call
	// asks for.
	namespacesPageSize = 100

	// namespacesMaxPages caps how many pages listNamespaces follows, so a
	// server that never stops paging can't use up the collection's budget.
	namespacesMaxPages = 100

	// namespaceConcurrency is how many namespaces are queried at once.
	namespaceConcurrency = 4

	// sampleSize is how many closed workflows are read for the mean history
	// length: one page, which is enough for a rough estimate.
	sampleSize = 100

	noAdvancedVisibility = "advanced visibility isn't enabled"
)

// namespaces lists the namespaces (without temporal-system) and fills each
// one's volume, at most four at a time. A failed listing gives no namespaces
// and the section's error; a namespace's own failure only sets its Error.
func (c *Collector) namespaces(ctx context.Context) ([]Namespace, string) {
	list, err := c.listNamespaces(ctx)
	if err != nil {
		c.Log.WarnContext(ctx, "listing the namespaces", "error", err)
		return nil, sectionError(err)
	}

	now := c.Now()
	out := make([]Namespace, len(list))

	var g errgroup.Group
	g.SetLimit(namespaceConcurrency)
	for i, d := range list {
		out[i] = describeNamespace(d)
		out[i].span = countSpan(c.Window, d)
		if out[i].span < c.Window {
			out[i].CountedOver = formatRetention(out[i].span)
		}
		since := now.Add(-out[i].span).UTC().Format(time.RFC3339)
		g.Go(func() error {
			c.fillNamespace(ctx, &out[i], since)
			return nil
		})
	}
	_ = g.Wait() // fillNamespace records errors on the namespace instead
	return out, ""
}

// listNamespaces follows ListNamespaces' pages, skipping temporal-system. It
// fails when the server repeats a page token or sends more than
// namespacesMaxPages pages.
func (c *Collector) listNamespaces(ctx context.Context) ([]*workflowservice.DescribeNamespaceResponse, error) {
	var (
		out   []*workflowservice.DescribeNamespaceResponse
		token []byte
		seen  = map[string]bool{}
	)
	for page := 1; ; page++ {
		callCtx, cancel := callContext(ctx)
		resp, err := c.Frontend.ListNamespaces(callCtx, &workflowservice.ListNamespacesRequest{
			PageSize:      namespacesPageSize,
			NextPageToken: token,
		})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, d := range resp.GetNamespaces() {
			if d.GetNamespaceInfo().GetName() != systemNamespace {
				out = append(out, d)
			}
		}
		token = resp.GetNextPageToken()
		switch {
		case len(token) == 0:
			return out, nil
		case seen[string(token)]:
			return nil, errRepeatedToken
		case page == namespacesMaxPages:
			return nil, fmt.Errorf("more than %d pages of namespaces: %w", namespacesMaxPages, errTooManyPages)
		}
		seen[string(token)] = true
	}
}

// fillNamespace adds the search attribute count and the workflow counts to
// ns. The first failure sets its Error, and what couldn't be read stays nil.
// Only a failed count means the visibility store can't count: once the
// counts worked, a failed sample is any other failure.
func (c *Collector) fillNamespace(ctx context.Context, ns *Namespace, since string) {
	fail := func(what string, err error, msg string) {
		c.Log.WarnContext(ctx, what, "namespace", ns.Name, "error", err)
		if ns.Error == "" {
			ns.Error = msg
		}
	}
	countFailed := func(what string, err error) {
		switch status.Code(err) {
		case codes.InvalidArgument, codes.Unimplemented:
			fail(what, err, noAdvancedVisibility)
		default:
			fail(what, err, sectionError(err))
		}
	}

	callCtx, cancel := callContext(ctx)
	attrs, err := c.Operator.ListSearchAttributes(callCtx, &operatorservice.ListSearchAttributesRequest{
		Namespace: ns.Name,
	})
	cancel()
	if err != nil {
		fail("listing the search attributes", err, sectionError(err))
	} else {
		ns.CustomSearchAttributes = len(attrs.GetCustomAttributes())
	}

	open, err := c.count(ctx, ns.Name, `ExecutionStatus = "Running"`)
	if err != nil {
		countFailed("counting the open workflows", err)
		return
	}
	ns.OpenWorkflows = &open

	started, err := c.count(ctx, ns.Name, fmt.Sprintf("StartTime > %q", since))
	if err != nil {
		countFailed("counting the started workflows", err)
		return
	}
	ns.StartedInWindow = &started

	callCtx, cancel = callContext(ctx)
	resp, err := c.Frontend.ListWorkflowExecutions(callCtx, &workflowservice.ListWorkflowExecutionsRequest{
		Namespace: ns.Name,
		PageSize:  sampleSize,
		Query:     fmt.Sprintf(`ExecutionStatus != "Running" AND CloseTime > %q`, since),
	})
	cancel()
	if err != nil {
		fail("sampling the closed workflows", err, sectionError(err))
		return
	}
	if execs := resp.GetExecutions(); len(execs) > 0 {
		var sum float64
		for _, e := range execs {
			sum += float64(e.GetHistoryLength())
		}
		mean := sum / float64(len(execs))
		ns.MeanHistoryLength = &mean
	}
}

// count runs a visibility count query in a namespace.
func (c *Collector) count(ctx context.Context, namespace, query string) (int64, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()

	resp, err := c.Frontend.CountWorkflowExecutions(ctx, &workflowservice.CountWorkflowExecutionsRequest{
		Namespace: namespace,
		Query:     query,
	})
	if err != nil {
		return 0, err
	}
	return resp.GetCount(), nil
}

// describeNamespace maps a namespace's description to its record, before its
// volume is read.
func describeNamespace(d *workflowservice.DescribeNamespaceResponse) Namespace {
	cfg := d.GetConfig()
	return Namespace{
		Name: d.GetNamespaceInfo().GetName(),
		State: strings.ToLower(strings.TrimPrefix(
			d.GetNamespaceInfo().GetState().String(), "NAMESPACE_STATE_")),
		Retention: formatRetention(cfg.GetWorkflowExecutionRetentionTtl().AsDuration()),
		Archival: cfg.GetHistoryArchivalState() == enumspb.ARCHIVAL_STATE_ENABLED ||
			cfg.GetVisibilityArchivalState() == enumspb.ARCHIVAL_STATE_ENABLED,
		Global: d.GetIsGlobalNamespace(),
	}
}

// countSpan is how far back a namespace's workflows are counted: the
// window, or its retention when that's shorter, since workflows that closed
// before the retention are deleted and counting further back would miss
// them. An unknown (zero) retention counts the whole window.
func countSpan(window time.Duration, d *workflowservice.DescribeNamespaceResponse) time.Duration {
	if r := d.GetConfig().GetWorkflowExecutionRetentionTtl().AsDuration(); r > 0 && r < window {
		return r
	}
	return window
}

// formatRetention writes whole hours as "72h" and anything else as whole
// seconds, as in "90s".
func formatRetention(d time.Duration) string {
	if d > 0 && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%ds", int64(d/time.Second))
}
