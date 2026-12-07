// Package taskstate is the one place the task state rules change: the
// states a task moves through, how they group into phases (waiting,
// delivered, finished), which states a site may report, which moves a report
// may make, and every rule a report must pass.
//
// The control plane's store applies these rules under the task's row lock, so
// it stays the authority on what happens (ADR-0009); this package only says
// what the rules are. The encodings that can't import Go (SQL, the schema,
// the protos, and each plane's enum maps) are pinned to it by tests, so
// drift fails a test instead of production.
//
// The package is pure. It depends only on taskresult, and has no Temporal,
// gRPC, or database imports, so every plane can share it.
package taskstate
