package cliapp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
)

const defaultOutputSpoolThreshold int64 = 1 << 20

// OutputTransaction renders into bounded memory and spills to a private
// temporary file above Threshold. Callers publish it only after validation and
// rendering succeed, preventing partial command output on pre-commit errors.
type OutputTransaction struct {
	threshold int64
	tempDir   string
	buffer    bytes.Buffer
	file      *os.File
	closed    bool
}

func NewOutputTransaction(threshold int64, tempDir string) *OutputTransaction {
	if threshold <= 0 {
		threshold = defaultOutputSpoolThreshold
	}
	return &OutputTransaction{threshold: threshold, tempDir: tempDir}
}

func (t *OutputTransaction) Write(p []byte) (int, error) {
	if t == nil || t.closed {
		return 0, fmt.Errorf("output transaction is closed")
	}
	if t.file == nil && int64(t.buffer.Len()+len(p)) <= t.threshold {
		return t.buffer.Write(p)
	}
	if t.file == nil {
		file, err := os.CreateTemp(t.tempDir, "manifest-cli-output-*")
		if err != nil {
			return 0, fmt.Errorf("create output spool: %w", err)
		}
		if err := file.Chmod(0o600); err != nil {
			file.Close()
			os.Remove(file.Name())
			return 0, fmt.Errorf("secure output spool: %w", err)
		}
		if _, err := file.Write(t.buffer.Bytes()); err != nil {
			file.Close()
			os.Remove(file.Name())
			return 0, fmt.Errorf("initialize output spool: %w", err)
		}
		t.buffer.Reset()
		t.file = file
	}
	return t.file.Write(p)
}

// CommitTo publishes the completely rendered transaction. Cancellation before
// commit leaves the destination untouched.
func (t *OutputTransaction) CommitTo(ctx context.Context, destination io.Writer) error {
	if t == nil || t.closed {
		return fmt.Errorf("output transaction is closed")
	}
	if destination == nil {
		return fmt.Errorf("output destination is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.file == nil {
		_, err := destination.Write(t.buffer.Bytes())
		return err
	}
	if err := t.file.Sync(); err != nil {
		return fmt.Errorf("sync output spool: %w", err)
	}
	if _, err := t.file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind output spool: %w", err)
	}
	_, err := io.Copy(destination, &contextReader{ctx: ctx, reader: t.file})
	return err
}

// SpoolPath reports the current temporary path for diagnostics/tests. It is
// empty while the transaction remains in memory.
func (t *OutputTransaction) SpoolPath() string {
	if t == nil || t.file == nil {
		return ""
	}
	return t.file.Name()
}

func (t *OutputTransaction) Close() error {
	if t == nil || t.closed {
		return nil
	}
	t.closed = true
	if t.file == nil {
		t.buffer.Reset()
		return nil
	}
	name := t.file.Name()
	closeErr := t.file.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !os.IsNotExist(removeErr) {
		return removeErr
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
