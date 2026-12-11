// Package fixture saves captured OTLP requests to disk as test fixtures.
package fixture

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"time"
)

// timeLayout is a filename-safe UTC timestamp with millisecond precision.
const timeLayout = "20060102T150405.000Z"

// namePart matches the values allowed in Record.Signal and Record.Format,
// which become part of a filename.
var namePart = regexp.MustCompile(`^[a-z]+$`)

// Record is one captured OTLP request.
type Record struct {
	// Signal is the OTLP signal name, for example "metrics" or "logs".
	Signal string
	// Format is the file extension of the wire format: "pb" or "json".
	Format string
	// Raw is the request body as received, after any decompression.
	Raw []byte
	// Decoded is a human-readable JSON rendering of Raw.
	Decoded []byte
	// ReceivedAt is when the request arrived.
	ReceivedAt time.Time
}

// Store writes records into one directory. It is safe for concurrent use.
type Store struct {
	dir string
	seq atomic.Uint64
}

// NewStore returns a Store that writes to dir, creating it if needed.
// The directory is private to the current user because fixtures contain
// email addresses.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create fixture directory: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Save writes r as two files that share a base name:
// <base>.raw.<format> holds the exact bytes, and <base>.decoded.json holds
// the readable form. It returns the base path. Existing files are never
// overwritten.
func (s *Store) Save(r Record) (string, error) {
	if !namePart.MatchString(r.Signal) || !namePart.MatchString(r.Format) {
		return "", fmt.Errorf("invalid record signal %q or format %q", r.Signal, r.Format)
	}
	name := fmt.Sprintf("%s-%06d-%s", r.ReceivedAt.UTC().Format(timeLayout), s.seq.Add(1), r.Signal)
	base := filepath.Join(s.dir, name)

	if err := writeNewFile(base+".raw."+r.Format, r.Raw); err != nil {
		return "", err
	}
	if err := writeNewFile(base+".decoded.json", r.Decoded); err != nil {
		return "", err
	}
	return base, nil
}

// writeNewFile creates path with owner-only permissions and fails if it
// already exists.
func writeNewFile(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create fixture file: %w", err)
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write fixture file %s: %w", path, err)
	}
	return nil
}
