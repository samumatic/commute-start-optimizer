// Command commute collects commute travel times and serves an HTML report.
//
//	commute serve      run scheduler + report server (default)
//	commute sample     one live sample now, every active commute
//	commute predict    fetch today's predicted curve now
//	commute roadworks  run the roadworks sweep now
//	commute demo       fill an empty database with made-up data to try the app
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
	"github.com/samumatic/commute-start-optimizer/internal/demo"
	"github.com/samumatic/commute-start-optimizer/internal/report"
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
			slog.Warn("saved settings invalid, using defaults until fixed in the web UI", "err", err)
			cfg = base
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	live := config.NewLive(cfg)
	col := collector.New(cfg, st)
	col.Live = live

	commutes := func() ([]store.Commute, error) {
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		cs, err := st.Commutes(ctx)
		if err == nil && len(collector.Active(cs)) == 0 {
			err = errors.New("no active commute: add one in the web UI")
		}
		return cs, err
	}
	switch cmd {
	case "serve":
		return serve(ctx, live, st, col)
	case "sample":
		cs, err := commutes()
		if err != nil {
			return err
		}
		now := time.Now().In(cfg.Location)
		var jobs []collector.Job
		for _, c := range collector.Active(cs) {
			jobs = append(jobs, collector.Job{Commute: c, Departure: now, Kind: "observed"})
		}
		col.Run(ctx, jobs)
	case "predict":
		cs, err := commutes()
		if err != nil {
			return err
		}
		col.Run(ctx, col.DayJobs(time.Now(), "predicted", cs))
	case "roadworks":
		col.SweepRoadworks(ctx)
	case "demo":
		loc, _ := time.LoadLocation("Europe/Berlin")
		if err := demo.Fill(ctx, st, time.Now(), loc); err != nil {
			return err
		}
		fmt.Printf("Demo data written to %s. Sign in as %q with password %q.\n", cfg.DBPath, demo.User, demo.Password)
	default:
		return fmt.Errorf("unknown command %q (serve|sample|predict|roadworks|demo)", cmd)
	}
	return nil
}

func serve(ctx context.Context, live *config.Live, st *store.Store, col *collector.Collector) error {
	cfg := live.Get()
	names := []string{}
	for _, p := range col.Providers {
		names = append(names, p.Name())
	}
	slog.Info("collector running", "providers", names, "tz", cfg.Location.String(), "step", cfg.Step)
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
