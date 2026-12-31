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

	baseCfg, err := config.Load(config.Overrides{
		DataDir:         *dataDir,
		DryRun:          *dryRun,
		AllowIncomplete: !*once,
	})
	if err != nil && !*once {
		logger.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	dataPath := baseCfg.DataDir
	if dataPath == "" {
		dataPath = config.DefaultDataDir
	}

	masterKey, err := store.LoadOrCreateMasterKey(dataPath)
	if err != nil {
		logger.Error("failed to initialize master key", "err", err)
		os.Exit(1)
	}

	st, err := store.Open(dataPath, max(baseCfg.HistoryLimit, config.DefaultHistoryLimit))
	if err != nil {
		logger.Error("failed to open store", "dir", dataPath, "err", err)
		os.Exit(1)
	}

	appCfg, exists, err := store.LoadAppConfig(dataPath)
	if err != nil {
		logger.Error("failed to load config.json", "err", err)
		os.Exit(1)
	}

	// If no persisted config.json exists yet but env vars supply full JMAP settings, seed config.json.
	if !exists && baseCfg.HasJMAP() {
		appCfg, err = seedAppConfigFromEnv(baseCfg, masterKey)
		if err != nil {
			logger.Error("failed to seed config from environment", "err", err)
			os.Exit(1)
		}
		if err := store.SaveAppConfig(dataPath, appCfg); err != nil {
			logger.Error("failed to save seeded config.json", "err", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *once {
		var runCfg config.Config
		var client *jmap.Client
		if appCfg.Initialized {
			runCfg, client, err = web.BuildRuntimeConfig(baseCfg, appCfg, masterKey)
			if err != nil {
				logger.Error("failed to load runtime config", "err", err)
				os.Exit(1)
			}
			if *dryRun {
				runCfg.DryRun = true
			}
		} else {
			if !baseCfg.HasJMAP() {
				logger.Error("JMAP configuration required for --once mode (complete onboarding or pass env vars)")
				os.Exit(1)
			}
			runCfg = baseCfg
			client = jmap.NewClient(runCfg.JMAPSessionURL, runCfg.JMAPAccountID, jmap.AuthOptions{
				BearerToken: runCfg.JMAPBearerToken,
				Username:    runCfg.JMAPUsername,
				AppPassword: runCfg.JMAPAppPassword,
			})
		}

		sr := sorter.New(runCfg, client, st, logger)
		sr.SetRootContext(ctx)

		mode := sorter.ModeAuto
		scope := ""
		if *reorganize {
			mode = sorter.ModeReorganize
			scope = *reorganizeScope
		}
		if err := sr.RunOnceWithScope(ctx, mode, runCfg.DryRun, scope); err != nil {
			logger.Error("scan failed", "err", err)
			os.Exit(1)
		}
		stInfo := sr.Status()
		logger.Info("single scan finished",
			"mode", mode,
			"scope", scope,
			"dryRun", runCfg.DryRun,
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

	runtimeCfg := baseCfg
	var client *jmap.Client
	if appCfg.Initialized {
		runtimeCfg, client, err = web.BuildRuntimeConfig(baseCfg, appCfg, masterKey)
		if err != nil {
			logger.Error("failed to build runtime config", "err", err)
			os.Exit(1)
		}
		if *dryRun {
			runtimeCfg.DryRun = true
		}
	}

	authMgr, creds, err := auth.Init(dataPath, baseCfg.CookieSecure)
	if err != nil {
		logger.Error("failed to initialize auth", "err", err)
		os.Exit(1)
	}
	if appCfg.Initialized {
		authMgr.ClearBootstrapCredentials()
		if creds.Generated {
			fmt.Println("============================================================")
			fmt.Println("jmap-sorter first-run admin credentials (printed ONCE):")
			fmt.Printf("  ADMIN_USER:     %s\n", creds.Username)
			fmt.Printf("  ADMIN_PASSWORD: %s\n", creds.Password)
			fmt.Println("Only a salted PBKDF2-SHA256 hash is stored in auth.json (0600).")
			fmt.Println("============================================================")
		}
	} else {
		logger.Info("onboarding required: open the Web UI at /onboarding to complete initial setup")
	}

	sr := sorter.New(runtimeCfg, client, st, logger)
	sr.SetRootContext(ctx)

	if appCfg.Initialized && appCfg.MonitoringEnabled && sr.EnabledRuleCount() > 0 {
		if err := sr.StartMonitor(); err != nil {
			logger.Warn("monitoring could not auto-start", "err", err)
		}
	} else if appCfg.MonitoringEnabled && sr.EnabledRuleCount() == 0 {
		appCfg.MonitoringEnabled = false
		_ = store.SaveAppConfig(dataPath, appCfg)
	}

	webSrv, err := web.NewServerWithOptions(web.ServerOptions{
		DataDir:   dataPath,
		MasterKey: masterKey,
		AppConfig: appCfg,
		BaseCfg:   baseCfg,
		Auth:      authMgr,
		Store:     st,
		Sorter:    sr,
	})
	if err != nil {
		logger.Error("failed to initialize web server", "err", err)
		os.Exit(1)
	}

	httpSrv := &http.Server{
		Addr:              baseCfg.ListenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("web admin server listening", "addr", baseCfg.ListenAddr, "initialized", appCfg.Initialized, "dryRun", runtimeCfg.DryRun)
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

	sr.StopMonitor()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	_ = sr.Wait(shutdownCtx)
}

func seedAppConfigFromEnv(cfg config.Config, masterKey []byte) (store.AppConfig, error) {
	encKey, err := store.EncryptSecret(masterKey, cfg.JMAPBearerToken)
	if err != nil {
		return store.AppConfig{}, err
	}
	encPass, err := store.EncryptSecret(masterKey, cfg.JMAPAppPassword)
	if err != nil {
		return store.AppConfig{}, err
	}
	app := store.AppConfig{
		Initialized:         true,
		JMAPSessionURL:      cfg.JMAPSessionURL,
		JMAPAccountID:       cfg.JMAPAccountID,
		JMAPAccountName:     cfg.JMAPAccountID,
		EncryptedAPIKey:     encKey,
		EncryptedAppPass:    encPass,
		JMAPUsername:        cfg.JMAPUsername,
		ScanInterval:        cfg.ScanInterval.String(),
		JMAPEventSource:     cfg.JMAPEventSource,
		EventSourceDebounce: cfg.EventSourceDebounce.String(),
		BatchSizeConfigured: cfg.BatchSizeConfigured,
		BatchPauseMs:        int(cfg.BatchPause / time.Millisecond),
		AllowedTargets:      append([]string(nil), cfg.AllowedTargets...),
		DryRun:              cfg.DryRun,
		MonitoringEnabled:   false,
	}
	if cfg.BatchSizeConfigured {
		app.BatchSize = cfg.BatchSize
	}
	return app, nil
}
