// Package backup archives canonical Manifest history and reconstructs a
// workspace from one.
//
// # What an archive is, and is not
//
// An archive holds retained signed events and the relay provenance recorded for
// them. It holds no projections. Projections are disposable by standing rule --
// a rebuild re-derives every one of them from the same signed inputs -- so
// shipping them would ship a second, unverifiable source of truth that a restore
// could silently prefer to the events. It also holds no authorization decisions,
// quarantine records, or dispositions: those are this machine's local judgments
// about signed bytes, not history, and a restore re-derives them from policy so
// a decision that was wrong stays correctable.
//
// An archive is never Manifest authority. Restoring one cannot change Manifest
// state, because every event it replays is re-verified and re-authorized through
// the ordinary Ingest path; an archive is a faster way to obtain events a relay
// could also have served, never a way to introduce events no principal signed.
//
// # Which source is authoritative
//
// Create reads the local verified index, not relays. This is a deliberate
// choice between two imperfect sources.
//
// A relay serves what it still retains. It cannot tell a caller what it has
// pruned, and it holds no record of which *other* relay served an event, so a
// relay-sourced archive silently loses both history and the coverage evidence
// that would have made the loss visible. The verified local index holds the
// exact retained bytes, the encoding they arrived in, and one
// ValidEventObservation per relay that served each event -- the provenance
// recorded at verification time, which no later relay query can reconstruct.
//
// The cost is that an index can be stale. That is why staleness is stated rather
// than hidden: the header carries the index's own coverage rows verbatim, and a
// caller that wants relay-current bytes refreshes the index first (the
// CLI's --refresh) so the archive is taken from an index that just scanned the
// team's relays. A relay that was unreachable during that refresh leaves its
// incompleteness in the coverage evidence the archive then copies, and Restore
// reports it as bounded_incomplete.
//
// # Integrity
//
// The stream is newline-delimited JSON frames: one header, then chunk frames,
// then one trailer. Each chunk's chain link is SHA-256 over the previous link
// and this chunk's exact payload bytes, seeded from the header's own bytes, and
// the trailer pins the terminal link and the record counts. A single flipped bit
// anywhere therefore refuses at restore time with the chunk it broke at, and a
// truncated archive refuses for want of a trailer rather than restoring a
// prefix and calling it a repository.
//
// # Repository policy
//
// Operations pin the exact policy revision they were authorized under, and the
// index does not retain repository policy entities -- nothing queries them, so a
// restored index would have no way to authorize the history it just replayed.
// Create therefore resolves the pinned revisions and the current policy through
// a caller-supplied resolver and archives those signed events in their own
// section, which is what lets a restore run with no network at all. When no
// resolver is available the archive declares an authority gap instead of
// pretending it captured one, and a restore from it is bounded_incomplete.
package backup
