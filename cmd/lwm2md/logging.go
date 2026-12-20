package main

import (
	"fmt"
	"log/slog"
	"os"
)

func configureLogging(format, level string) error {
	levels := map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError}
	minimum, ok := levels[level]
	if !ok {
		return fmt.Errorf("invalid log-level %q: use debug, info, warn, or error", level)
	}
	if format != "text" && format != "json" {
		return fmt.Errorf("invalid log-format %q: use text or json", format)
	}
	if format == "text" && level == "info" {
		return nil
	}
	options := &slog.HandlerOptions{Level: minimum}
	var handler slog.Handler
	if format == "json" {
		handler = slog.NewJSONHandler(os.Stderr, options)
	} else {
		handler = slog.NewTextHandler(os.Stderr, options)
	}
	slog.SetDefault(slog.New(handler))
	return nil
}
