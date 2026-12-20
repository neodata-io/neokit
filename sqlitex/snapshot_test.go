package sqlitex_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/neodata-io/neokit/sqlitex"
	_ "modernc.org/sqlite"
)

func TestSnapshotToProducesAStandaloneDatabaseWithThePointInTimeRows(t *testing.T) {
	ctx := t.Context()
	src := openMem(t)
	if _, err := src.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := src.Exec("INSERT INTO items (id, name) VALUES (1, 'a'), (2, 'b')"); err != nil {
		t.Fatalf("insert: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "snapshot.db")
	if err := sqlitex.SnapshotTo(ctx, src, dst); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}

	// Mutate the source after the snapshot: a copy taken mid-write (or here,
	// just-before-a-write) must not see it — that's the transactional-
	// consistency guarantee VACUUM INTO exists for.
	if _, err := src.Exec("INSERT INTO items (id, name) VALUES (3, 'c')"); err != nil {
		t.Fatalf("insert after snapshot: %v", err)
	}

	// The snapshot must be a plain, standalone SQLite file — openable on its
	// own, with no -wal/-shm sidecars.
	if fi, err := os.Stat(dst); err != nil || fi.Size() == 0 {
		t.Fatalf("snapshot file missing or empty: %v", err)
	}
	if _, err := os.Stat(dst + "-wal"); !os.IsNotExist(err) {
		t.Errorf("snapshot must not have a WAL sidecar, stat err = %v", err)
	}

	snap, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer snap.Close()

	var count int
	if err := snap.QueryRow("SELECT COUNT(*) FROM items").Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 2 {
		t.Errorf("snapshot row count = %d, want 2 (must reflect the state at snapshot time, not after)", count)
	}

	var name string
	if err := snap.QueryRow("SELECT name FROM items WHERE id = 1").Scan(&name); err != nil {
		t.Fatalf("select: %v", err)
	}
	if name != "a" {
		t.Errorf("name = %q, want %q", name, "a")
	}
}

func TestSnapshotToWritesAPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permission bits")
	}
	src := openMem(t)
	if _, err := src.Exec("CREATE TABLE items (id INTEGER)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "snapshot.db")
	if err := sqlitex.SnapshotTo(t.Context(), src, dst); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}
	if got := perm(t, dst); got != 0o600 {
		t.Errorf("snapshot is %o, want 600", got)
	}
}

func TestSnapshotToLeavesNothingBehindWhenItFails(t *testing.T) {
	src := openMem(t)
	dst := filepath.Join(t.TempDir(), "snapshot.db")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sqlitex.SnapshotTo(ctx, src, dst); err == nil {
		t.Fatal("want the cancelled snapshot reported")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("a failed snapshot left its file behind (stat err = %v)", err)
	}
}

// Overwriting is not this function's call: the caller named a file that exists.
func TestSnapshotToRefusesAnExistingFile(t *testing.T) {
	src := openMem(t)
	dst := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(dst, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.SnapshotTo(t.Context(), src, dst); err == nil {
		t.Fatal("want an error for a destination that already exists")
	}
	if got, _ := os.ReadFile(dst); string(got) != "keep" {
		t.Errorf("the existing file was changed to %q", got)
	}
}

// The source connection reads filenames as URIs, so a relative "file:snap.db"
// once wrote the data to snap.db at 0644 and left the 0600 file empty.
func TestSnapshotToTreatsAFileColonNameAsAPlainPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("':' is not allowed in a file name")
	}
	dir := t.TempDir()
	src, err := sqlitex.Open(filepath.Join(dir, "app.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("CREATE TABLE items (id INTEGER); INSERT INTO items VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := sqlitex.SnapshotTo(t.Context(), src, "file:snap.db"); err != nil {
		t.Fatalf("SnapshotTo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "snap.db")); !os.IsNotExist(err) {
		t.Errorf("snap.db exists (stat err = %v): the name was read as a URI", err)
	}
	snap, err := sql.Open("sqlite", filepath.Join(dir, "file:snap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var n int
	if err := snap.QueryRow("SELECT count(*) FROM items").Scan(&n); err != nil || n != 1 {
		t.Errorf("snapshot holds %d rows (err %v), want 1", n, err)
	}
	if got := perm(t, filepath.Join(dir, "file:snap.db")); got != 0o600 {
		t.Errorf("snapshot is %o, want 600", got)
	}
}
