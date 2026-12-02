# Runbook: tracking drift, verification and repair

## What went wrong (December 2026)

`UpsertFile` used `result.LastInsertId()` to identify the row it had just written.
SQLite does not change `last_insert_rowid()` when `INSERT … ON CONFLICT DO UPDATE`
takes the UPDATE path, so for every **already-tracked** file the function returned
an unrelated row's id.

`Engine.handleFile` then used that id to mark the file `uploading` and carried it
into the upload job. Effects:

- The row that was actually being uploaded stayed `pending`, so `feedFiles`
  handed it back on the next loop and the same file was uploaded again.
  Measured on the `laura` instance: 10,532 `upload success` log lines for
  6,751 distinct paths (≈36% wasted upload requests).
- The `success` state and media id landed on a different row, so the database
  could claim a file was uploaded when it never was.

Fixed in `v0.5.6`: `UpsertFile` now reads its own id via `RETURNING id`, and
`handleFile` prefers the id of the row it already looked up. Regression test:
`internal/db/db_test.go` `TestUpsertFile_ReturnsOwnIDWithOtherRows`.

## Quotas that shape any recovery plan

Google Photos Library API: **10,000 requests per project per day**, covering
uploads, batch creates and listings. Each instance runs its own Google Cloud
project (`client_id` in `<data>/config.yaml`), so `ben` and `laura` do not share
the budget.

A first sync of 37.5k files therefore needs roughly four days of quota even with
perfectly efficient code. Duplicate uploads are not free: they consume the same
quota as useful work.

## Repairing a database from container logs (no re-upload)

The log is the authority on what actually reached Google, because each success
line pairs the path with the media id Google returned:

```
msg="upload success" path="/photos/…/IMG_0001.JPG" media_id=AMdpTp4K…
```

Procedure (stop the container first so the database is quiescent):

1. `docker logs <container> > /tmp/<container>.log`
2. `docker stop <container>`
3. `PRAGMA wal_checkpoint(TRUNCATE)` and take a backup copy of `pushpixel.db`.
4. For every path in the log: set `status='success'`, `google_media_id`,
   `uploaded_at` from the log line.
5. Reset everything else that was marked `success` during the container's
   lifetime back to `pending` (`google_media_id=NULL`, `uploaded_at=NULL`,
   `retry_count=0`).
6. Promote any row left `uploading` with a media id back to `success`, then
   reset the remaining `uploading` rows to `pending`.

Only rows the log cannot prove are queued again, so a stopped-then-repaired
instance resumes from where it genuinely was.

## Verifying a database against the library

`v0.5.7` added a `verify` subcommand; `v0.5.8` reworked it after finding that
Google **truncates** `mediaItems.list` for large accounts — on a 37.5k-item
account it returned 619 items across 400 pages in roughly 20 seconds per page,
scattered across the whole date range. A whole-library comparison is therefore
not a reliable test and must never drive a repair.

The default mode samples individual rows instead: pick N random `success` rows
and fetch each row's recorded media id directly (`GET /v1/mediaItems/{id}`). One
request per sampled file, accurate at any library size.

```sh
# spot check 100 random uploads
docker run --rm -e PUSHPIXEL_DOCKER=1 -v /path/to/<instance>_data:/app/data \
  ghcr.io/mainlink0435/pushpixel:latest verify

# bigger sample
… verify --sample 500

# re-queue rows whose media id no longer resolves (run against a stopped instance)
… verify --sample 500 --repair
```

Output is `confirmed`, `missing from library` (row claims success but the media
id resolves to nothing — `--repair` re-queues it) and `wrong file behind id`
(the media id belongs to a different file; not repaired automatically).

`--listing` still performs the whole-library comparison, but it reports when the
listing is incomplete and refuses to repair from it.

### Which source of truth to use

| Situation | Use |
| --- | --- |
| Container logs from the original sync survive | Replay them (exact path → media id). Cheapest and most reliable. |
| No logs, library larger than a few hundred items | `verify --sample N`, then `--repair` for the misses |
| Library small (hundreds of items) | `verify --listing` |

Both instances keep their logs in `<data>/pushpixel*.log` as JSON with rotation
(10 MB × 3 backups by default), which was enough to prove 37,502 of ben's
37,503 files.

Repair procedure in short: stop the instance, back up `pushpixel.db`, reset every
`success` row to `pending` in one transaction, then re-apply `path → media_id`
from the log lines. Whatever the logs cannot prove stays pending and is uploaded
again — Google deduplicates identical bytes, so a re-upload costs quota but does
not duplicate the photo in the library.

## Operational notes

- `total tracked` in the web UI is the number of files on the mounted photo
  directory, not upload progress. Identical values across instances that share a
  mount are expected; compare `uploaded` / `remaining` instead.
- Ports `1978`/`1979` on the nas host expose both web UIs, and the Docker API on
  `192.168.1.6:2375` is unauthenticated — restrict both.
