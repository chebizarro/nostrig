package graphql

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// CursorVersion is the only facade cursor version this build accepts. An
// unknown version fails closed rather than being interpreted, because a cursor
// this service cannot fully understand is a page boundary it cannot honour.
const CursorVersion = "manifest.api.cursor.v1"

// CursorV1 wraps a landed store cursor with the identity it is only valid
// within.
//
// The store's own task, search, and hierarchy cursors already fail closed when
// the generation or query changes. This wrapper adds the two facts the store
// cursor cannot carry across an HTTP boundary: which repository the page belongs
// to, and which GraphQL query produced it. Without them a caller could present a
// cursor from one field to another, or from one repository to another, and be
// answered from a page boundary that means something different there.
type CursorV1 struct {
	Version     string `json:"v"`
	Field       string `json:"field"`
	Repository  string `json:"repository"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	// Store is the landed cursor, passed through opaquely. This facade never
	// interprets it: the service that issued it owns what it means.
	Store string `json:"store"`
}

// encodeCursor renders a store cursor for the wire. An empty store cursor is
// the end of the page set and is rendered as an empty string, never as an
// encoded cursor that would resume nothing.
func encodeCursor(field, repository, generation, queryDigest, store string) (string, error) {
	if strings.TrimSpace(store) == "" {
		return "", nil
	}
	body, err := json.Marshal(CursorV1{
		Version: CursorVersion, Field: field, Repository: repository,
		Generation: generation, QueryDigest: queryDigest, Store: store,
	})
	if err != nil {
		return "", classify(err)
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

// decodeCursor validates a presented cursor and returns the store cursor inside
// it. Every mismatch is refused: reinterpreting a cursor issued for another
// field, repository, generation, or query would silently answer a different
// question from a page boundary that was never drawn for it.
func decodeCursor(encoded, field, repository, generation, queryDigest string) (string, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return "", nil
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", badInput("cursor is not valid base64url")
	}
	var cursor CursorV1
	if err := json.Unmarshal(body, &cursor); err != nil {
		return "", badInput("cursor is malformed")
	}
	switch {
	case cursor.Version != CursorVersion:
		return "", badInput("cursor version %q is not supported by this service", cursor.Version)
	case cursor.Field != field:
		return "", badInput("cursor was issued for the %q field", cursor.Field)
	case cursor.Repository != repository:
		return "", badInput("cursor belongs to another repository")
	case cursor.QueryDigest != queryDigest:
		return "", badInput("cursor belongs to another query; a cursor cannot be moved between filters")
	case cursor.Generation != generation:
		return "", &Error{Code: CodeStaleIndexSnapshot,
			Message: "cursor was issued against projection generation " + cursor.Generation +
				", which is no longer active; restart the query",
			Remediation: "re-run the query without a cursor and page forward again"}
	case strings.TrimSpace(cursor.Store) == "":
		return "", badInput("cursor carries no page boundary")
	}
	return cursor.Store, nil
}

// queryDigest identifies the query a cursor belongs to. Page size is excluded
// on purpose: paging one query with a different page size is the same query.
func queryDigest(identity any) (string, error) {
	body, err := json.Marshal(identity)
	if err != nil {
		return "", classify(err)
	}
	canonical, err := indexstore.CanonicalJSON(body)
	if err != nil {
		return "", classify(err)
	}
	return indexstore.DigestBytes(canonical), nil
}
