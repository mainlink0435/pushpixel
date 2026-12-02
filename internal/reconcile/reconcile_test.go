package reconcile

import (
	"reflect"
	"testing"

	"github.com/mainLink0435/pushpixel/internal/db"
	"github.com/mainLink0435/pushpixel/internal/sync"
)

func strPtr(s string) *string { return &s }

func row(id int64, path string, mediaID *string) *db.TrackedFile {
	return &db.TrackedFile{ID: id, AbsolutePath: path, GoogleMediaID: mediaID}
}

func TestCompare(t *testing.T) {
	tests := []struct {
		name         string
		rows         []*db.TrackedFile
		items        []sync.MediaItemRef
		wantConfirm  int
		wantRematch  int
		wantGaps     []string
		wantReassign map[int64]string
	}{
		{
			name: "id and filename match is confirmed",
			rows: []*db.TrackedFile{
				row(1, "/photos/trip/a.jpg", strPtr("id-a")),
			},
			items: []sync.MediaItemRef{
				{ID: "id-a", Filename: "a.jpg"},
			},
			wantConfirm:  1,
			wantGaps:     nil,
			wantReassign: map[int64]string{},
		},
		{
			name: "id pointing at a different file is rematched by name",
			rows: []*db.TrackedFile{
				row(1, "/photos/trip/a.jpg", strPtr("id-b")),
			},
			items: []sync.MediaItemRef{
				{ID: "id-a", Filename: "a.jpg"},
				{ID: "id-b", Filename: "b.jpg"},
			},
			wantRematch:  1,
			wantReassign: map[int64]string{1: "id-a"},
		},
		{
			name: "no library item means the file was never uploaded",
			rows: []*db.TrackedFile{
				row(1, "/photos/trip/a.jpg", strPtr("id-b")),
			},
			items: []sync.MediaItemRef{
				{ID: "id-b", Filename: "b.jpg"},
			},
			wantGaps:     []string{"/photos/trip/a.jpg"},
			wantReassign: map[int64]string{},
		},
		{
			name: "duplicate filenames cannot cover more rows than items",
			rows: []*db.TrackedFile{
				row(1, "/photos/one/IMG_1.jpg", nil),
				row(2, "/photos/two/IMG_1.jpg", nil),
			},
			items: []sync.MediaItemRef{
				{ID: "only-1", Filename: "IMG_1.jpg"},
			},
			wantRematch:  1,
			wantGaps:     []string{"/photos/two/IMG_1.jpg"},
			wantReassign: map[int64]string{1: "only-1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Compare(tt.rows, tt.items)

			if got.Confirmed != tt.wantConfirm {
				t.Errorf("confirmed: got %d, want %d", got.Confirmed, tt.wantConfirm)
			}
			if got.Rematched != tt.wantRematch {
				t.Errorf("rematched: got %d, want %d", got.Rematched, tt.wantRematch)
			}
			if !reflect.DeepEqual(got.Gaps, tt.wantGaps) {
				t.Errorf("gaps: got %v, want %v", got.Gaps, tt.wantGaps)
			}
			if !reflect.DeepEqual(got.Reassign, tt.wantReassign) {
				t.Errorf("reassign: got %v, want %v", got.Reassign, tt.wantReassign)
			}
			if len(got.Gaps) != len(got.GapRows) {
				t.Errorf("gap rows: got %d rows for %d gaps", len(got.GapRows), len(got.Gaps))
			}
		})
	}
}
