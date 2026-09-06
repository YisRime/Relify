package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"Relify/internal"
	_ "Relify/internal/driver/discord"
	_ "Relify/internal/driver/kook"
	_ "Relify/internal/driver/matrix"
	_ "Relify/internal/driver/milky"
	_ "Relify/internal/driver/onebot"
	_ "Relify/internal/driver/qq"
	_ "Relify/internal/driver/telegram"
)

// main 启动核心服务，收到中断信号后优雅停机。
func main() {
	config := setup()
	ctx, cancel := context.WithCancel(context.Background())
	app, err := internal.NewCore(config)
	if err == nil {
		err = app.Start(ctx)
	}
	if err != nil {
		slog.Error("Relify Start Failed", "err", err)
		cancel()
		os.Exit(1)
	}
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	<-sigChan
	slog.Info("Relify Stopping")
	cancel()
	stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	app.Stop(stopCtx)
}

// setup 准备数据目录，加载或生成配置，并安装 JSON 日志器。
func setup() *internal.Config {
	os.MkdirAll("data/logs", 0755)
	configPath := filepath.Join("data", "config.yaml")
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		if internal.SaveConfig(configPath, internal.DefaultConfig()) == nil {
			slog.Info("Config Generated", "path", configPath)
			os.Exit(0)
		}
	}
	config, err := internal.LoadConfig(configPath)
	if err != nil || config.Check() != nil {
		slog.Error("Config Load Failed", "err", err)
		os.Exit(1)
	}
	logFile, _ := os.OpenFile(
		filepath.Join("data/logs", fmt.Sprintf("relify_%s.log", time.Now().Format("2006-01-02_15-04-05"))),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND,
		0666,
	)
	logLevel := slog.LevelInfo
	switch config.LogLevel {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stdout, logFile), &slog.HandlerOptions{
		Level: logLevel,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{Key: a.Key, Value: slog.StringValue(a.Value.Time().Format("2006-01-02 15:04:05.000"))}
			}
			return a
		},
	})))
	return config
}
