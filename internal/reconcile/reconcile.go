// Package reconcile compares what the database claims was uploaded with what
// actually exists in the user's Google Photos library.
package reconcile

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"

	"github.com/mainLink0435/pushpixel/internal/db"
	"github.com/mainLink0435/pushpixel/internal/sync"
)

// Result describes how the tracked files line up with the library.
type Result struct {
	LibraryItems int
	SuccessRows  int
	Confirmed    int
	Rematched    int
	Gaps         []string
	Reassign     map[int64]string
	GapRows      []int64
}

// Compare matches success rows against library items. A row is confirmed when
// its recorded media id points at a library item carrying the same filename.
// Rows whose id is missing or points elsewhere are matched again by filename;
// whatever is still unmatched was never uploaded.
func Compare(rows []*db.TrackedFile, items []sync.MediaItemRef) Result {
	res := Result{
		LibraryItems: len(items),
		SuccessRows:  len(rows),
		Reassign:     make(map[int64]string),
	}

	filenameByID := make(map[string]string, len(items))
	for _, item := range items {
		filenameByID[item.ID] = item.Filename
	}

	used := make(map[string]bool, len(items))
	var unresolved []*db.TrackedFile

	for _, row := range rows {
		if row.GoogleMediaID != nil && !used[*row.GoogleMediaID] {
			if filename, ok := filenameByID[*row.GoogleMediaID]; ok && filename == filepath.Base(row.AbsolutePath) {
				used[*row.GoogleMediaID] = true
				res.Confirmed++
				continue
			}
		}
		unresolved = append(unresolved, row)
	}

	leftover := make(map[string][]string)
	for _, item := range items {
		if used[item.ID] {
			continue
		}
		leftover[item.Filename] = append(leftover[item.Filename], item.ID)
	}

	for _, row := range unresolved {
		name := filepath.Base(row.AbsolutePath)
		if ids := leftover[name]; len(ids) > 0 {
			res.Reassign[row.ID] = ids[0]
			leftover[name] = ids[1:]
			res.Rematched++
			continue
		}
		res.Gaps = append(res.Gaps, row.AbsolutePath)
		res.GapRows = append(res.GapRows, row.ID)
	}

	sort.Strings(res.Gaps)
	return res
}

// Run lists the library, compares it with the database and, when repair is
// set, rewrites the rows that do not line up so the next sync can fix them.
func Run(ctx context.Context, database *db.DB, client *http.Client, repair bool) (Result, error) {
	items, err := sync.ListMediaItems(ctx, client)
	if err != nil {
		return Result{}, err
	}

	rows, err := database.ListByStatus(db.StatusSuccess)
	if err != nil {
		return Result{}, fmt.Errorf("list success rows: %w", err)
	}

	res := Compare(rows, items)

	if !repair {
		return res, nil
	}

	for rowID, mediaID := range res.Reassign {
		if err := database.SetMediaItemID(rowID, mediaID); err != nil {
			return res, fmt.Errorf("reassign media id: %w", err)
		}
	}
	for _, rowID := range res.GapRows {
		if err := database.ResetToPending(rowID); err != nil {
			return res, fmt.Errorf("reset row: %w", err)
		}
	}

	return res, nil
}
