package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/scubadam/human-tracks/internal/auth"
	"github.com/scubadam/human-tracks/internal/cast"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/homeassistant"
	"github.com/scubadam/human-tracks/internal/providers/musicbrainz"
	"github.com/scubadam/human-tracks/internal/providers/webhook"
	"github.com/scubadam/human-tracks/internal/providers/ytmusic"
	"github.com/scubadam/human-tracks/internal/server"
	"github.com/scubadam/human-tracks/internal/store"
	"github.com/scubadam/human-tracks/web"
)

func main() {
	cfgPath := flag.String("config", "", "optional path to YAML configuration file")
	flag.Parse()

	logLevel := slog.LevelInfo
	if strings.EqualFold(os.Getenv("HUMAN_TRACKS_LOG_LEVEL"), "debug") {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logger.Error("failed to load configuration", "err", err)
		os.Exit(1)
	}

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		logger.Error("failed to open state store", "err", err)
		os.Exit(1)
	}

	feedIdx := feeds.NewIndex(cfg.Feeds, nil)
	if err := feedIdx.AttachDB(st.DB()); err != nil {
		logger.Error("failed to attach sqlite store to feed index", "err", err)
		_ = st.Close()
		os.Exit(1)
	}

	var mbClient engine.MusicBrainzLookup
	if cfg.Providers.MusicBrainz.Enabled {
		mbClient = musicbrainz.NewClient(
			cfg.Providers.MusicBrainz.BaseURL,
			time.Duration(cfg.Providers.MusicBrainz.TimeoutMs)*time.Millisecond,
			time.Second,
		)
	}

	var ytClient engine.YTMusicLookup
	if cfg.Providers.YTMusic.Enabled {
		ytClient = ytmusic.NewClient(
			cfg.Providers.YTMusic.BaseURL,
			time.Duration(cfg.Providers.YTMusic.TimeoutMs)*time.Millisecond,
		)
	}

	var whClient engine.WebhookLookup
	if cfg.Providers.Webhook.Enabled && cfg.Providers.Webhook.URL != "" {
		whClient = webhook.NewClient(
			cfg.Providers.Webhook.URL,
			time.Duration(cfg.Providers.Webhook.TimeoutMs)*time.Millisecond,
		)
	}

	eng := engine.New(st, feedIdx, mbClient, ytClient, whClient)
	castWatcher := cast.NewWatcher(cfg.Cast, eng, st, logger)
	haWatcher := homeassistant.NewWatcher(cfg.HomeAssistant, eng, st, logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup

	// Initial async community feed sync + hourly check honoring per-feed SyncIntervalHours.
	wg.Add(1)
	go func() {
		defer wg.Done()
		syncOnce := func(dueOnly bool) {
			sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			var err error
			if dueOnly {
				err = feedIdx.SyncDue(sctx)
			} else {
				err = feedIdx.SyncAll(sctx)
			}
			if err != nil {
				logger.Warn("feed sync completed with warnings", "err", err)
			}
			a, c := feedIdx.Totals()
			logger.Info("community feeds ready", "artists", a, "channels", c)
		}
		syncOnce(true)
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncOnce(true)
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		castWatcher.Start(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		haWatcher.Start(ctx)
	}()

	srv := server.New(cfg.APIToken, st, feedIdx, eng, castWatcher, haWatcher, web.StaticFS())
	if cfg.OIDC.Enabled {
		srv.SetOIDC(auth.NewOIDCManager(cfg.OIDC, st, logger))
		logger.Info("OIDC SSO enabled", "issuer", cfg.OIDC.IssuerURL, "provider", cfg.OIDC.ProviderName)
	}
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("human-tracks listening", "addr", cfg.Listen, "mode", st.Policy().Mode)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	wg.Wait()
	if err := st.Close(); err != nil {
		logger.Warn("failed to close sqlite store", "err", err)
	}
	logger.Info("human-tracks stopped")
}
