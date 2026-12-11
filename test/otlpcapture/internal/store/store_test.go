package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type row struct {
	ID   int    `json:"id"`
	Note string `json:"note"`
}

var day = time.Date(2026, 12, 11, 23, 30, 0, 0, time.UTC)

func TestAppendWritesJSONLines(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, 0)

	if err := Append(s, "events", day, []row{{1, "a"}, {2, "b"}}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if err := Append(s, "events", day, []row{{3, "c"}}); err != nil {
		t.Fatalf("second Append() error = %v", err)
	}

	path := filepath.Join(dir, "events", "2026-12-11.ndjson")
	got := readRows(t, path)
	if len(got) != 3 || got[0].ID != 1 || got[2].ID != 3 {
		t.Errorf("rows = %+v, want ids 1,2,3 in order", got)
	}
	assertPerm(t, path, 0o600)
	assertPerm(t, filepath.Join(dir, "events"), 0o700)
}

func TestAppendNothingCreatesNoFile(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, 0)

	if err := Append(s, "events", day, []row{}); err != nil {
		t.Fatalf("Append(empty) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "events")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("table directory exists after empty append (err = %v)", err)
	}
}

func TestAppendUsesUTCDay(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, 0)
	ist := time.FixedZone("IST", 5*3600+1800)
	// 02:00 IST on 12 Dec is 20:30 UTC on 11 Dec.
	if err := Append(s, "events", time.Date(2026, 12, 12, 2, 0, 0, 0, ist), []row{{1, "a"}}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "events", "2026-12-11.ndjson")); err != nil {
		t.Errorf("want file named by UTC day: %v", err)
	}
}

func TestAppendConcurrentWritersNeverInterleave(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, 0)
	const writers, perWriter = 8, 50
	note := strings.Repeat("x", 4096) // large rows make interleaving visible

	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range perWriter {
				if err := Append(s, "events", day, []row{{w*perWriter + i, note}}); err != nil {
					t.Errorf("Append() error = %v", err)
				}
			}
		})
	}
	wg.Wait()

	if got := readRows(t, filepath.Join(dir, "events", "2026-12-11.ndjson")); len(got) != writers*perWriter {
		t.Errorf("read %d valid rows, want %d", len(got), writers*perWriter)
	}
}

func TestAppendRefusesWhenDiskIsLow(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir, 1<<30)
	s.freeBytes = func(string) (uint64, error) { return 1 << 20, nil }

	err := Append(s, "events", day, []row{{1, "a"}})

	if !errors.Is(err, ErrLowDisk) {
		t.Errorf("Append() error = %v, want ErrLowDisk", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "events")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("data was written despite low disk")
	}
}

func TestAppendRejectsUnsafeTableNames(t *testing.T) {
	s := mustOpen(t, t.TempDir(), 0)
	for _, table := range []string{"", "../etc", "Events", "events/x", "1events"} {
		if err := Append(s, table, day, []row{{1, "a"}}); err == nil {
			t.Errorf("Append(table %q) error = nil, want an error", table)
		}
	}
}

func TestOpenRepairsTornLastLine(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "torn tail removed", content: "{\"id\":1}\n{\"id\":2}\n{\"id\":3,\"no", want: "{\"id\":1}\n{\"id\":2}\n"},
		{name: "complete file untouched", content: "{\"id\":1}\n", want: "{\"id\":1}\n"},
		{name: "only a torn line", content: "{\"id\":1", want: ""},
		{name: "empty file", content: "", want: ""},
		{name: "torn tail longer than a chunk", content: "{\"id\":1}\n" + strings.Repeat("y", repairChunk+10), want: "{\"id\":1}\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "events", "2026-12-11.ndjson")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}

			mustOpen(t, dir, 0)

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("after repair = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAppendAfterRepairContinuesCleanly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events", "2026-12-11.ndjson")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"id\":1,\"note\":\"a\"}\n{\"id\":2,\"no"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, dir, 0)

	if err := Append(s, "events", day, []row{{3, "c"}}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if got := readRows(t, path); len(got) != 2 || got[1].ID != 3 {
		t.Errorf("rows = %+v, want ids 1 and 3", got)
	}
}

func mustOpen(t *testing.T, dir string, minFree uint64) *Store {
	t.Helper()
	s, err := Open(dir, minFree)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	return s
}

// readRows parses every line of path, failing on any invalid line.
func readRows(t *testing.T, path string) []row {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var rows []row
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var r row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("invalid line %q: %v", sc.Text(), err)
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return rows
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permissions = %o, want %o", path, got, want)
	}
}
