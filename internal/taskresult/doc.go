// Package taskresult holds the rules for the result a task reports, once, so
// the operator (which checks a result before reporting it) and the control
// plane (which checks it again before storing it) can't drift apart. A
// result the control plane would refuse is answered InvalidArgument, which
// the operator would retry until the task timed out, so the two must agree.
//
// A result is a JSON object of at most 256 KiB, raw and re-encoded, with no
// NUL in any string or key, and objects and arrays nested at most 64 levels
// (the top-level object is 1). Every number is inside float64's range (one
// that underflows to zero is out of range; a zero literal is fine) and has
// at most 16383 digits after the decimal point once its exponent is applied,
// which is what Postgres's numeric keeps. Its exponent is at most
// 1073741823 in magnitude, which is as far as Postgres's numeric goes, zero
// literals included.
package taskresult
