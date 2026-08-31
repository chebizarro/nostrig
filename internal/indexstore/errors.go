package indexstore

import (
	"errors"
	"fmt"
)

var (
	ErrSchemaTooNew            = errors.New("indexstore schema is newer than this binary")
	ErrSchemaChecksumMismatch  = errors.New("indexstore schema migration checksum mismatch")
	ErrProjectionConflict      = errors.New("indexstore projection row revision conflict")
	ErrGenerationChanged       = errors.New("indexstore active generation changed")
	ErrCorruptCanonicalJSON    = errors.New("indexstore canonical JSON is corrupt")
	ErrCorruptReplayBasis      = errors.New("indexstore replay basis is corrupt")
	ErrIntegrityViolation      = errors.New("indexstore integrity violation")
	ErrRevisionNotFound        = errors.New("task revision not found")
	ErrRevisionUnavailable     = errors.New("task revision unavailable")
	ErrHistoryIncomplete       = errors.New("task history evidence is incomplete")
	ErrInvalidQueryCursor      = errors.New("invalid query cursor")
	ErrSchemaMigrationRequired = errors.New("indexstore schema migration is required")
	ErrSearchUnavailable       = errors.New("lexical search is unavailable")
	ErrDuplicateScanLimit      = errors.New("duplicate candidate scan limit exceeded")
	ErrHygieneScanLimit        = errors.New("hygiene repository scan limit exceeded")
	ErrAmbiguousAlias          = errors.New("task alias is ambiguous")
	ErrDisplayAliasConflict    = errors.New("display alias reservation conflicts")
	ErrHierarchyInvalid        = errors.New("task hierarchy is invalid")
	ErrHierarchyCycle          = errors.New("task hierarchy contains a cycle")
	ErrHierarchyDepthLimit     = errors.New("task hierarchy depth limit exceeded")
	ErrHierarchyNodeLimit      = errors.New("task hierarchy node limit exceeded")
)

// SchemaVersionError reports an unsupported on-disk schema version.
type SchemaVersionError struct {
	Found     int
	Supported int
}

func (e *SchemaVersionError) Error() string {
	return fmt.Sprintf("%v: found version %d, maximum supported version %d", ErrSchemaTooNew, e.Found, e.Supported)
}

func (e *SchemaVersionError) Unwrap() error { return ErrSchemaTooNew }

// SchemaChecksumError reports drift in an already-applied migration.
type SchemaChecksumError struct {
	Version  int
	Found    string
	Expected string
}

func (e *SchemaChecksumError) Error() string {
	return fmt.Sprintf("%v: migration %d has checksum %s, expected %s", ErrSchemaChecksumMismatch, e.Version, e.Found, e.Expected)
}

func (e *SchemaChecksumError) Unwrap() error { return ErrSchemaChecksumMismatch }
