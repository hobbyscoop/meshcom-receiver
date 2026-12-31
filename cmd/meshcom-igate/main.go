package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/hobbyscoop/meshcom-receiver/igate"
)

func main() {
	config := flag.String("config", "", "JSON configuration file (required)")
	check := flag.Bool("check-config", false, "validate configuration and exit")
	debug := flag.Bool("debug", false, "log rejected datagrams")
	flag.Parse()
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if err := run(*config, *check, logger); err != nil {
		logger.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}
func run(path string, check bool, logger *slog.Logger) error {
	if path == "" {
		return fmt.Errorf("-config is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	c, err := igate.ReadConfig(f)
	if err != nil {
		return err
	}
	if check {
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return igate.Run(ctx, c, os.Stdout, logger)
}
