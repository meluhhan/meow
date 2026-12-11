// Package store appends rows to local newline-delimited JSON files and
// makes sure they are on disk before the caller acknowledges them.
//
// Layout: <dir>/<table>/<YYYY-MM-DD>.ndjson, one file per table per UTC day
// of receipt. Files are append-only; nothing is ever rewritten except to cut
// off a half-written last line after a crash.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// ErrLowDisk is returned when free disk space is below the configured
// minimum. Callers should ask the client to retry later.
var ErrLowDisk = errors.New("free disk space below minimum")

// tableName matches allowed table names, which become directory names.
var tableName = regexp.MustCompile(`^[a-z][a-z_]*$`)

// Store appends rows durably. It is safe for concurrent use.
type Store struct {
	dir          string
	minFreeBytes uint64
	freeBytes    func(dir string) (uint64, error) // replaced in tests

	mu sync.Mutex // serializes appends, so lines never interleave
}

// Open returns a Store rooted at dir, creating dir if needed. It repairs any
// file whose last line was cut short by a crash. Appends fail with
// ErrLowDisk while free space is below minFreeBytes.
func Open(dir string, minFreeBytes uint64) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := repairAll(dir); err != nil {
		return nil, err
	}
	return &Store{dir: dir, minFreeBytes: minFreeBytes, freeBytes: freeBytes}, nil
}

// Append writes rows as JSON lines to the table's file for day, then flushes
// them to disk. Either every row is written or none is: on any failure the
// file is cut back to its previous length. Writing nothing is a no-op.
func Append[T any](s *Store, table string, day time.Time, rows []T) error {
	if len(rows) == 0 {
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // Encode ends every row with '\n'
	for i := range rows {
		if err := enc.Encode(rows[i]); err != nil {
			return fmt.Errorf("encode %s row: %w", table, err)
		}
	}
	return s.appendLines(table, day, buf.Bytes())
}

func (s *Store) appendLines(table string, day time.Time, data []byte) error {
	if !tableName.MatchString(table) {
		return fmt.Errorf("invalid table name %q", table)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.minFreeBytes > 0 {
		free, err := s.freeBytes(s.dir)
		if err != nil {
			return fmt.Errorf("check free disk space: %w", err)
		}
		if free < s.minFreeBytes {
			return fmt.Errorf("%w: %d bytes free, need %d", ErrLowDisk, free, s.minFreeBytes)
		}
	}

	path, err := s.ensureFile(table, day)
	if err != nil {
		return err
	}
	return appendAtomically(path, data)
}

// ensureFile returns the path of the table's file for day, creating its
// directory and syncing parent directories so a new file survives a crash.
func (s *Store) ensureFile(table string, day time.Time) (string, error) {
	tableDir := filepath.Join(s.dir, table)
	if _, err := os.Stat(tableDir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(tableDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("create table directory: %w", err)
		}
		if err := syncDir(s.dir); err != nil {
			return "", err
		}
	}
	path := filepath.Join(tableDir, day.UTC().Format(time.DateOnly)+".ndjson")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("create data file: %w", err)
		}
		if err == nil {
			if err := f.Close(); err != nil {
				return "", fmt.Errorf("close new data file: %w", err)
			}
			if err := syncDir(tableDir); err != nil {
				return "", err
			}
		}
	}
	return path, nil
}

// appendAtomically appends data to path and syncs it. If the write or the
// sync fails, it truncates the file back to its old length so no partial
// batch remains. If even that fails, the client's retry is still safe:
// every row carries a dedupe key.
func appendAtomically(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open data file: %w", err)
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat data file: %w", err)
	}
	before := info.Size()

	if _, err := f.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write data file: %w", err), f.Truncate(before))
	}
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync data file: %w", err), f.Truncate(before))
	}
	return nil
}

// syncDir flushes a directory entry so a newly created file or directory
// is not lost if the machine crashes.
func syncDir(dir string) (err error) {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}
	defer func() {
		err = errors.Join(err, d.Close())
	}()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}
