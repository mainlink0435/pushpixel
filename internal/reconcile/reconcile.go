// Package reconcile compares what the database claims was uploaded with what
// actually exists in the user's Google Photos library.
package reconcile

import (
	"context"
	"fmt"
	"math/rand"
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
	// Incomplete is set when the listing returned fewer items than there are
	// success rows. Google truncates mediaItems.list for large accounts, so a
	// report built on an incomplete listing must not be used for repair.
	Incomplete bool
}

// SampleResult summarises a spot check of individual success rows.
type SampleResult struct {
	Checked   int
	Confirmed int
	Missing   []string
	Misnamed  []string
	MissingID []int64
}

// LookupFunc fetches one media item by id. found is false when the item no
// longer exists.
type LookupFunc func(ctx context.Context, id string) (item sync.MediaItemRef, found bool, err error)

// Sample checks a random selection of success rows by fetching the media id
// recorded for each one. Unlike Compare it does not enumerate the library, so
// it stays accurate for accounts of any size: one request per sampled file.
func Sample(ctx context.Context, database *db.DB, lookup LookupFunc, n int, repair bool) (SampleResult, error) {
	rows, err := database.ListByStatus(db.StatusSuccess)
	if err != nil {
		return SampleResult{}, fmt.Errorf("list success rows: %w", err)
	}

	rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	if n > 0 && len(rows) > n {
		rows = rows[:n]
	}

	var res SampleResult
	for _, row := range rows {
		res.Checked++

		if row.GoogleMediaID == nil || *row.GoogleMediaID == "" {
			res.Missing = append(res.Missing, row.AbsolutePath)
			res.MissingID = append(res.MissingID, row.ID)
			continue
		}

		item, found, err := lookup(ctx, *row.GoogleMediaID)
		if err != nil {
			return res, err
		}
		if !found {
			res.Missing = append(res.Missing, row.AbsolutePath)
			res.MissingID = append(res.MissingID, row.ID)
			continue
		}
		if item.Filename != filepath.Base(row.AbsolutePath) {
			res.Misnamed = append(res.Misnamed, row.AbsolutePath)
			continue
		}
		res.Confirmed++
	}

	if repair {
		for _, id := range res.MissingID {
			if err := database.ResetToPending(id); err != nil {
				return res, fmt.Errorf("reset row: %w", err)
			}
		}
	}

	return res, nil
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
	res.Incomplete = len(items) < len(rows)

	if !repair {
		return res, nil
	}

	if res.Incomplete {
		return res, fmt.Errorf("refusing to repair from an incomplete listing (%d items for %d rows)", len(items), len(rows))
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
