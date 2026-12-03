// Command cheap serves cHeap, the launch page for Heap. Everything it does is
// in package cheap; this reads the environment, handles signals and reports
// how it stopped.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/IanEff/cheap/internal/cheap"
)

// Stamped by the Makefile and the Dockerfile with -ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	printVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *printVersion {
		fmt.Printf("cheap %s\ncommit: %s\nbuilt:  %s\n", version, commit, date)
		return
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("cheap stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := cheap.ConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("cheap starting", "version", version, "commit", commit)
	return cheap.Run(ctx, cfg)
}
