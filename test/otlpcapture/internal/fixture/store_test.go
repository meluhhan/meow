package fixture

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var testTime = time.Date(2026, 12, 11, 8, 30, 0, 0, time.UTC)

func TestSaveWritesRawAndDecodedFiles(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	rec := Record{
		Signal:     "metrics",
		Format:     "pb",
		Raw:        []byte{0x0a, 0x01},
		Decoded:    []byte(`{"resourceMetrics":[]}`),
		ReceivedAt: testTime,
	}

	base, err := store.Save(rec)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	wantBase := "20261211T083000.000Z-000001-metrics"
	if got := filepath.Base(base); got != wantBase {
		t.Errorf("Save() base = %q, want %q", got, wantBase)
	}
	assertFile(t, base+".raw.pb", rec.Raw)
	assertFile(t, base+".decoded.json", rec.Decoded)
}

func TestSaveUsesUniqueNamesForSameInstant(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	rec := Record{Signal: "logs", Format: "json", ReceivedAt: testTime}

	first, err := store.Save(rec)
	if err != nil {
		t.Fatalf("first Save() error = %v", err)
	}
	second, err := store.Save(rec)
	if err != nil {
		t.Fatalf("second Save() error = %v", err)
	}
	if first == second {
		t.Errorf("Save() returned the same base %q twice", first)
	}
}

func TestSaveRejectsUnsafeNames(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	tests := []struct {
		name string
		rec  Record
	}{
		{name: "empty signal", rec: Record{Format: "pb"}},
		{name: "empty format", rec: Record{Signal: "metrics"}},
		{name: "path in signal", rec: Record{Signal: "../etc", Format: "pb"}},
		{name: "dot in format", rec: Record{Signal: "logs", Format: "raw.pb"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Save(tc.rec); err == nil {
				t.Errorf("Save(%+v) error = nil, want an error", tc.rec)
			}
		})
	}
}

func assertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", path, err)
	}
	if string(got) != string(want) {
		t.Errorf("%s content = %q, want %q", path, got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("%s permissions = %o, want 600", path, perm)
	}
}
