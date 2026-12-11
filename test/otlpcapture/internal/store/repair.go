package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// repairChunk is how much of a file's tail is read at a time when looking
// for the last complete line.
const repairChunk = 64 << 10

// repairAll repairs every data file under dir.
func repairAll(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*.ndjson"))
	if err != nil {
		return fmt.Errorf("list data files: %w", err)
	}
	for _, path := range paths {
		if err := repairFile(path); err != nil {
			return err
		}
	}
	return nil
}

// repairFile cuts off a final line that lacks its newline, which only a
// crash mid-write can leave behind. Complete lines are never touched.
func repairFile(path string) (err error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open %s for repair: %w", path, err)
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	size := info.Size()
	if size == 0 {
		return nil
	}

	keep, err := lastCompleteLineEnd(f, size)
	if err != nil {
		return fmt.Errorf("scan %s: %w", path, err)
	}
	if keep == size {
		return nil
	}
	if err := f.Truncate(keep); err != nil {
		return fmt.Errorf("truncate torn line in %s: %w", path, err)
	}
	return f.Sync()
}

// lastCompleteLineEnd returns the length of the file up to and including
// its last newline, or 0 if it has none.
func lastCompleteLineEnd(r io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, repairChunk)
	for end := size; end > 0; {
		start := max(end-repairChunk, 0)
		chunk := buf[:end-start]
		if _, err := r.ReadAt(chunk, start); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}
