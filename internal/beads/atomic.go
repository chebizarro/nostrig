package beads

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// writeAtomicFile replaces path only after write has completed, the temporary
// file has been synced, and its permissions have been fixed. The temporary is
// created beside the destination so rename cannot cross filesystems.
func writeAtomicFile(ctx context.Context, path string, mode os.FileMode, write func(io.Writer) error) (err error) {
	if ctx == nil {
		return fmt.Errorf("context is required")
	}
	if path == "" {
		return fmt.Errorf("output path is required")
	}
	if write == nil {
		return fmt.Errorf("atomic writer is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()

	if err := write(file); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	file = nil
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}

	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func copyWithContext(ctx context.Context, destination io.Writer, source io.Reader) (int64, error) {
	buffer := make([]byte, 64*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		count, readErr := source.Read(buffer)
		if count > 0 {
			n, writeErr := destination.Write(buffer[:count])
			written += int64(n)
			if writeErr != nil {
				return written, writeErr
			}
			if n != count {
				return written, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, readErr
		}
	}
}
