package reconcile

import (
	"context"
	"errors"
	"path/filepath"
	"time"
	"testing"

	"github.com/mainLink0435/pushpixel/internal/db"
	"github.com/mainLink0435/pushpixel/internal/sync"
)

func TestSample(t *testing.T) {
	database, err := db.OpenTest(filepath.Join(t.TempDir(), "sample.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	seed := func(path string, status db.Status, mediaID *string) *db.TrackedFile {
		row, err := database.UpsertFile(path, 100, time.Time{})
		if err != nil {
			t.Fatalf("upsert %s: %v", path, err)
		}
		if err := database.UpdateStatus(row.ID, status, mediaID, nil); err != nil {
			t.Fatalf("status %s: %v", path, err)
		}
		return row
	}

	seed("/photos/a.jpg", db.StatusSuccess, strPtr("id-a"))
	seed("/photos/b.jpg", db.StatusSuccess, strPtr("id-b"))
	seed("/photos/c.jpg", db.StatusSuccess, strPtr("id-c"))
	seed("/photos/d.jpg", db.StatusSuccess, nil)
	seed("/photos/e.jpg", db.StatusPending, strPtr("id-e"))

	library := map[string]string{
		"id-a": "a.jpg",
		"id-b": "other.jpg", // id points at a different file
		// id-c is absent: the item no longer exists in the library
	}
	lookup := func(_ context.Context, id string) (sync.MediaItemRef, bool, error) {
		name, ok := library[id]
		if !ok {
			return sync.MediaItemRef{}, false, nil
		}
		return sync.MediaItemRef{ID: id, Filename: name}, true, nil
	}

	res, err := Sample(context.Background(), database, lookup, 0, false)
	if err != nil {
		t.Fatalf("sample: %v", err)
	}

	if res.Checked != 4 {
		t.Errorf("checked: got %d, want 4 (pending rows must be ignored)", res.Checked)
	}
	if res.Confirmed != 1 {
		t.Errorf("confirmed: got %d, want 1", res.Confirmed)
	}
	if len(res.Misnamed) != 1 || res.Misnamed[0] != "/photos/b.jpg" {
		t.Errorf("misnamed: got %v", res.Misnamed)
	}
	if len(res.Missing) != 2 {
		t.Fatalf("missing: got %v, want 2 entries", res.Missing)
	}

	// repair re-queues exactly the missing rows.
	if _, err := Sample(context.Background(), database, lookup, 0, true); err != nil {
		t.Fatalf("sample repair: %v", err)
	}
	pending, err := database.ListByStatus(db.StatusPending)
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 3 {
		t.Errorf("pending after repair: got %d rows, want 3 (e.jpg was already pending)", len(pending))
	}
}

func TestSamplePropagatesLookupError(t *testing.T) {
	database, err := db.OpenTest(filepath.Join(t.TempDir(), "err.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	row, err := database.UpsertFile("/photos/a.jpg", 100, time.Time{})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := database.UpdateStatus(row.ID, db.StatusSuccess, strPtr("id-a"), nil); err != nil {
		t.Fatalf("status: %v", err)
	}

	lookup := func(context.Context, string) (sync.MediaItemRef, bool, error) {
		return sync.MediaItemRef{}, false, errors.New("rate limited")
	}

	if _, err := Sample(context.Background(), database, lookup, 0, false); err == nil {
		t.Fatal("expected error to propagate")
	}
}
