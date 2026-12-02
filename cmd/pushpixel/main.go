package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/mainLink0435/pushpixel/internal/auth"
	"github.com/mainLink0435/pushpixel/internal/config"
	"github.com/mainLink0435/pushpixel/internal/db"
	"github.com/mainLink0435/pushpixel/internal/log"
	"github.com/mainLink0435/pushpixel/internal/monitor"
	"github.com/mainLink0435/pushpixel/internal/reconcile"
	"github.com/mainLink0435/pushpixel/internal/sync"
	"github.com/mainLink0435/pushpixel/internal/webui"
)

var version = "dev"

func main() {
	configPath := flag.String("config", "config.yaml", "path to configuration file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}

	if err := log.Setup(cfg.Logging); err != nil {
		fmt.Fprintf(os.Stderr, "logger: %v\n", err)
		os.Exit(1)
	}

	slog.Info("pushpixel starting",
		"version", version,
		"go", runtime.Version(),
		"directories", cfg.Directories,
		"db", cfg.DBPath,
	)

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		slog.Error("database", "error", err)
		os.Exit(1)
	}
	defer database.Close()

	if n, err := database.ResetUploading(); err != nil {
		slog.Warn("reset stale uploading files", "error", err)
	} else if n > 0 {
		slog.Info("reset stale uploading files to pending", "count", n)
	}

	a, err := auth.NewAuth(cfg.Auth)
	if err != nil {
		slog.Error("auth init", "error", err)
		os.Exit(1)
	}

	if flag.Arg(0) == "verify" {
		os.Exit(runVerify(database, a, flag.Args()[1:]))
	}

	srv := webui.New(a, cfg.WebUI, database)
	go func() {
		if err := srv.Start(); err != nil {
			slog.Error("webui", "error", err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := monitor.New(cfg.Directories, cfg.FileExtensions, cfg.Polling.Interval, database)
	scanCh := m.Start(ctx)

	fileCh := make(chan string, 100)

	client := a.HTTPClient(context.Background())
	uploader := sync.NewUploader(client, cfg.Upload)
	engine := sync.NewEngine(*cfg, database, uploader, srv, a.IsAuthenticated)
	go func() {
		if err := engine.Run(ctx, fileCh); err != nil && err != context.Canceled {
			slog.Error("sync engine", "error", err)
		}
	}()

	go feedFiles(ctx, database, fileCh, scanCh, a.IsAuthenticated)

	if a.IsAuthenticated() {
		slog.Info("authenticated with Google Photos")
	} else {
		slog.Warn("not authenticated — visit the web UI to sign in")
	}

	slog.Info("pushpixel ready",
		"webui", fmt.Sprintf("http://%s:%d", cfg.WebUI.Host, cfg.WebUI.Port),
	)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	slog.Info("shutting down", "signal", sig)

	cancel()
	log.Close()
	time.Sleep(500 * time.Millisecond)
}

// runVerify spot checks the database against the library and reports, or with
// --repair fixes, the rows that do not line up.
//
// By default a random sample of success rows is checked with one request each.
// --listing compares against the full library listing instead, but Google
// truncates that listing for large accounts, so it is report-only in practice.
func runVerify(database *db.DB, a *auth.Auth, args []string) int {
	sampleSize := 100
	listing := false
	repair := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--repair":
			repair = true
		case "--listing":
			listing = true
		case "--sample":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "verify: --sample needs a number")
				return 2
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				fmt.Fprintf(os.Stderr, "verify: invalid sample size %q\n", args[i+1])
				return 2
			}
			sampleSize = n
			i++
		default:
			fmt.Fprintf(os.Stderr, "verify: unknown argument %q\n", args[i])
			return 2
		}
	}

	if !a.IsAuthenticated() {
		fmt.Fprintln(os.Stderr, "verify: not authenticated — sign in through the web UI first")
		return 2
	}

	ctx := context.Background()
	client := a.HTTPClient(ctx)

	if listing {
		res, err := reconcile.Run(ctx, database, client, repair)
		if err != nil {
			fmt.Fprintf(os.Stderr, "verify: %v\n", err)
			return 1
		}

		fmt.Printf("library items:            %d\n", res.LibraryItems)
		fmt.Printf("database success rows:    %d\n", res.SuccessRows)
		fmt.Printf("confirmed (id + filename): %d\n", res.Confirmed)
		fmt.Printf("matched by filename only: %d\n", res.Rematched)
		fmt.Printf("never uploaded:           %d\n", len(res.Gaps))
		if res.Incomplete {
			fmt.Println()
			fmt.Println("WARNING: the listing returned fewer items than there are tracked files.")
			fmt.Println("Google truncates mediaItems.list for large accounts, so 'never uploaded'")
			fmt.Println("is NOT trustworthy here. Use the default sampling mode instead.")
		}
		limit := len(res.Gaps)
		if limit > 50 {
			limit = 50
		}
		for _, path := range res.Gaps[:limit] {
			fmt.Printf("  %s\n", path)
		}
		if limit < len(res.Gaps) {
			fmt.Printf("  ... %d more\n", len(res.Gaps)-limit)
		}
		if repair && !res.Incomplete {
			fmt.Printf("repair applied: %d media ids reassigned, %d files re-queued\n", res.Rematched, len(res.GapRows))
		}
		return 0
	}

	lookup := func(ctx context.Context, id string) (sync.MediaItemRef, bool, error) {
		return sync.GetMediaItem(ctx, client, id)
	}

	res, err := reconcile.Sample(ctx, database, lookup, sampleSize, repair)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify: %v\n", err)
		return 1
	}

	fmt.Printf("sampled success rows: %d\n", res.Checked)
	fmt.Printf("confirmed:            %d\n", res.Confirmed)
	fmt.Printf("missing from library: %d\n", len(res.Missing))
	fmt.Printf("wrong file behind id: %d\n", len(res.Misnamed))
	for _, path := range res.Missing {
		fmt.Printf("  MISSING %s\n", path)
	}
	for _, path := range res.Misnamed {
		fmt.Printf("  MISNAMED %s\n", path)
	}
	if repair {
		fmt.Printf("repair applied: %d files re-queued\n", len(res.MissingID))
	}

	return 0
}

func feedFiles(ctx context.Context, database *db.DB, fileCh chan<- string, scanCh <-chan struct{}, authed func() bool) {
	for {
		if !authed() {
			slog.Debug("feed: not authenticated, sleeping")
			select {
			case <-ctx.Done():
				close(fileCh)
				return
			case <-time.After(30 * time.Second):
			}
			continue
		}

		pending, err := database.ListPendingLimit(100)
		if err != nil {
			slog.Error("feed pending files", "error", err)
			select {
			case <-ctx.Done():
				close(fileCh)
				return
			case <-time.After(30 * time.Second):
			}
			continue
		}

		for _, f := range pending {
			select {
			case <-ctx.Done():
				close(fileCh)
				return
			case fileCh <- f.AbsolutePath:
			}
		}

		if len(pending) == 0 {
			select {
			case <-ctx.Done():
				close(fileCh)
				return
			case <-scanCh:
			case <-time.After(5 * time.Minute):
			}
		}
	}
}
