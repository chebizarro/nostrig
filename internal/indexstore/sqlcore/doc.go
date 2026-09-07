// Package sqlcore implements indexstore.Store over database/sql for every SQL
// backend the project supports.
//
// There is exactly one SQL corpus. SQLite and PostgreSQL are two Dialects over
// it, not two implementations of it. That is a correctness property rather than
// a tidiness one: the store contract requires a repository indexed from one
// canonical event stream to produce byte-identical projections whatever backend
// holds them, and two hand-written implementations of a ~200-method interface
// would drift until that stopped being true.
//
// The dialect seam is deliberately narrow. Statements are written once in
// SQLite's idiom -- `?` placeholders, INTEGER for 0/1 flags -- and a Dialect
// translates them on the way to the driver. Everything a dialect may change is
// listed on the Dialect interface; anything not listed is identical across
// backends by construction.
package sqlcore
