// Command commute collects commute travel times and serves an HTML report.
//
//	commute serve      run scheduler + report server (default)
//	commute sample     one live sample now, both directions
//	commute predict    fetch today's predicted curve now
//	commute roadworks  run the roadworks sweep now
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/report"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	base, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(base.DBPath), 0o755); err != nil {
		return err
	}
	st, err := store.Open(base.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	cfg := base
	saved, err := st.Settings(context.Background())
	if err != nil {
		return err
	}
	if len(saved) > 0 {
		if cfg, err = config.LoadWith(saved); err != nil {
			slog.Warn("saved settings invalid, using env only", "err", err)
			cfg = base
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	live := config.NewLive(cfg)
	col := collector.New(cfg, st)
	col.Live = live

	switch cmd {
	case "serve":
		return serve(ctx, live, st, col)
	case "sample":
		if err := cfg.Validate(); err != nil {
			return err
		}
		now := time.Now().In(cfg.Location)
		col.Run(ctx, []collector.Job{{Direction: slots.ToWork, Departure: now, Kind: "observed"}, {Direction: slots.ToHome, Departure: now, Kind: "observed"}})
	case "predict":
		if err := cfg.Validate(); err != nil {
			return err
		}
		col.Run(ctx, col.DayJobs(time.Now(), "predicted"))
	case "roadworks":
		col.SweepRoadworks(ctx)
	default:
		return fmt.Errorf("unknown command %q (serve|sample|predict|roadworks)", cmd)
	}
	return nil
}

func serve(ctx context.Context, live *config.Live, st *store.Store, col *collector.Collector) error {
	cfg := live.Get()
	names := []string{}
	for _, p := range col.Providers {
		names = append(names, p.Name())
	}
	slog.Info("collector running", "providers", names, "tz", cfg.Location.String(),
		"morning", fmt.Sprintf("%s-%s", cfg.Morning.From, cfg.Morning.To),
		"evening", fmt.Sprintf("%s-%s", cfg.Evening.From, cfg.Evening.To), "step", cfg.Step)
	if cfg.AdminPassword == "" {
		slog.Warn("COMMUTE_ADMIN_PASSWORD not set: settings page is disabled")
	} else {
		slog.Info("settings page enabled", "password_len", len([]rune(cfg.AdminPassword)))
	}
	go col.Loop(ctx)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           (&report.Server{Live: live, Store: st}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	slog.Info("report server listening", "addr", cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
