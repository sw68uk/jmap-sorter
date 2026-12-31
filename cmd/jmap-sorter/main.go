package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sw68uk/jmap-sorter/internal/auth"
	"github.com/sw68uk/jmap-sorter/internal/config"
	"github.com/sw68uk/jmap-sorter/internal/jmap"
	"github.com/sw68uk/jmap-sorter/internal/sorter"
	"github.com/sw68uk/jmap-sorter/internal/store"
	"github.com/sw68uk/jmap-sorter/internal/web"
)

func main() {
	var (
		dataDir         = flag.String("data-dir", "", "persistent data directory (overrides DATA_DIR)")
		dryRun          = flag.Bool("dry-run", false, "preview mode: never create mailboxes or move emails")
		once            = flag.Bool("once", false, "run a single scan and exit")
		reorganize      = flag.Bool("reorganize", false, "with --once, re-evaluate already-sorted emails inside Archive subfolders")
		reorganizeScope = flag.String("reorganize-scope", "", "optional subfolder scope for --reorganize (e.g. Archive/Bank)")
	)
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load(config.Overrides{
		DataDir: *dataDir,
		DryRun:  *dryRun,
	})
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	st, err := store.Open(cfg.DataDir, cfg.HistoryLimit)
	if err != nil {
		logger.Error("failed to open store", "dir", cfg.DataDir, "err", err)
		os.Exit(1)
	}

	client := jmap.NewClient(cfg.JMAPSessionURL, cfg.JMAPAccountID, jmap.AuthOptions{
		BearerToken: cfg.JMAPBearerToken,
		Username:    cfg.JMAPUsername,
		AppPassword: cfg.JMAPAppPassword,
	})
	sr := sorter.New(cfg, client, st, logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	sr.SetRootContext(ctx)

	if *once {
		mode := sorter.ModeAuto
		scope := ""
		if *reorganize {
			mode = sorter.ModeReorganize
			scope = *reorganizeScope
		}
		if err := sr.RunOnceWithScope(ctx, mode, cfg.DryRun, scope); err != nil {
			logger.Error("scan failed", "err", err)
			os.Exit(1)
		}
		stInfo := sr.Status()
		logger.Info("single scan finished",
			"mode", mode,
			"scope", scope,
			"dryRun", cfg.DryRun,
			"scanned", stInfo.Progress.Scanned,
			"matched", stInfo.Progress.Matched,
			"moved", stInfo.Progress.Moved,
			"wouldMove", stInfo.Progress.WouldMove,
			"skippedSame", stInfo.Progress.SkippedSame,
			"createdFolders", stInfo.Progress.CreatedFolders,
			"failed", stInfo.Progress.Failed,
		)
		return
	}

	authMgr, creds, err := auth.Init(cfg.DataDir, cfg.CookieSecure)
	if err != nil {
		logger.Error("failed to initialize auth", "err", err)
		os.Exit(1)
	}
	if creds.Generated {
		fmt.Println("============================================================")
		fmt.Println("jmap-sorter first-run admin credentials (printed ONCE):")
		fmt.Printf("  ADMIN_USER:     %s\n", creds.Username)
		fmt.Printf("  ADMIN_PASSWORD: %s\n", creds.Password)
		fmt.Println("Only a salted PBKDF2-SHA256 hash is stored in auth.json (0600).")
		fmt.Println("============================================================")
	}

	webSrv, err := web.NewServer(authMgr, st, sr, cfg.AllowedTargets)
	if err != nil {
		logger.Error("failed to initialize web server", "err", err)
		os.Exit(1)
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Start periodic polling + initial scan on startup.
	go runScheduler(ctx, cfg, client, sr, logger)

	errCh := make(chan error, 1)
	go func() {
		logger.Info("web admin server listening", "addr", cfg.ListenAddr, "dryRun", cfg.DryRun)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http server error", "err", err)
			stop()
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down gracefully")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	_ = sr.Wait(shutdownCtx)
}

func runScheduler(ctx context.Context, cfg config.Config, client *jmap.Client, sr *sorter.Sorter, logger *slog.Logger) {
	// Kick off an initial scan on startup.
	sr.Trigger(sorter.ModeAuto, cfg.DryRun)

	// Optional JMAP EventSource SSE listener with debounce.
	if cfg.JMAPEventSource {
		wakeCh := make(chan struct{}, 1)
		go func() {
			var debounceTimer *time.Timer
			defer func() {
				if debounceTimer != nil {
					debounceTimer.Stop()
				}
			}()
			for {
				select {
				case <-ctx.Done():
					return
				case <-wakeCh:
					if cfg.EventSourceDebounce <= 0 {
						sr.Trigger(sorter.ModeAuto, cfg.DryRun)
						continue
					}
					if debounceTimer == nil {
						debounceTimer = time.NewTimer(cfg.EventSourceDebounce)
					} else {
						if !debounceTimer.Stop() {
							select {
							case <-debounceTimer.C:
							default:
							}
						}
						debounceTimer.Reset(cfg.EventSourceDebounce)
					}
				case <-timerChan(debounceTimer):
					sr.Trigger(sorter.ModeAuto, cfg.DryRun)
				}
			}
		}()

		go client.RunEventSource(ctx, func(status string) {
			sr.SetEventSourceStatus(status)
			if status == jmap.EventSourceUnsupported {
				logger.Info("JMAP EventSource unsupported; continuing with periodic polling")
			}
		}, func(_ string) {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		})
	} else {
		sr.SetEventSourceStatus(jmap.EventSourceDisabled)
	}

	ticker := time.NewTicker(cfg.ScanInterval)
	defer ticker.Stop()
	sr.SetNextScanAt(time.Now().Add(cfg.ScanInterval))

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sr.SetNextScanAt(time.Now().Add(cfg.ScanInterval))
			sr.Trigger(sorter.ModeAuto, cfg.DryRun)
		}
	}
}

func timerChan(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}
