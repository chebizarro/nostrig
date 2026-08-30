// Package materializer deterministically folds verified Manifest kind-1900
// operations for one task.
//
// Callers MUST verify each NIP-01 event ID and signature and resolve the
// immutable authorization decision before calling Apply. This package performs
// signature-agnostic protocol validation and fixed capability enforcement; it
// does not perform relay I/O, persistence, publication, policy lookup, or
// coordination. A TaskMaterializer is not safe for concurrent use. Its owner
// must serialize calls for one task.
package materializer
