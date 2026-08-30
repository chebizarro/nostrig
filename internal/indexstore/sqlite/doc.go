// Package sqlite implements indexstore.Store using database/sql and SQLite.
//
// It intentionally uses modernc.org/sqlite rather than mattn/go-sqlite3. The
// modernc driver is pure Go, so ordinary tests, race builds, containers, and
// cross-platform binaries do not acquire a C compiler or CGO prerequisite.
// SQLite is a serialized single-writer backend here; WAL permits concurrent
// readers while process-local write transactions use BEGIN IMMEDIATE.
package sqlite
