package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/darkydtm/whatsgram/internal/admin"
	"github.com/darkydtm/whatsgram/internal/config"
	"github.com/darkydtm/whatsgram/internal/coordinator"
	"github.com/darkydtm/whatsgram/internal/media"
	"github.com/darkydtm/whatsgram/internal/store"
	"github.com/darkydtm/whatsgram/internal/telegram"
	"github.com/darkydtm/whatsgram/internal/whatsapp"
)

// startPairing drives the startup pairing flow selected by configuration. The
// secret is a credential: it goes to the log redacted and to the driver operator
// only through the /pair command, never to the shared group.
// deliveryLease bounds how long a claimed delivery stays owned. It must outlast
// the slowest adapter call, otherwise the recovery loop reclaims an in-flight send,
// marks it uncertain, and the completion then fails its own lease fence. Both the
// Telegram HTTP client and the WhatsApp adapter allow 35s per call.
func deliveryLease(operationTimeout time.Duration) time.Duration {
	const adapterTimeout = 35 * time.Second
	if operationTimeout < adapterTimeout {
		operationTimeout = adapterTimeout
	}
	return operationTimeout + 10*time.Second
}

// telegramResumePoint reports the last moment the bridge can prove it was in contact
// with Telegram. The poller only rewinds a cursor that looks stale, and it decides
// that from this value, so handing it time.Now() unconditionally disabled the
// safeguard: a database restored from a backup claims to have been polling a second
// ago, and getUpdates with an offset past the bot's stream returns nothing forever.
// Use the database file's mtime as the evidence of when this process last ran.
func telegramResumePoint(ctx context.Context, st *store.Store, dbPath string, logger *slog.Logger) time.Time {
	cursor, err := st.Cursor(ctx, "telegram")
	if err != nil || cursor.NextOffset == 0 {
		// No stored offset means nothing to rewind, so a fresh start is correct.
		return time.Now()
	}
	info, statErr := os.Stat(dbPath)
	if statErr != nil {
		logger.Warn("cannot date the database, treating the telegram cursor as stale", "error", statErr)
		return time.Time{}
	}
	return info.ModTime()
}

// startPairing drives the startup pairing flow selected by configuration. The
// secret is a credential: it goes to the log redacted and to the driver operator
// only through the /pair command, never to the shared group.
func startPairing(ctx context.Context, logger *slog.Logger, client *whatsapp.Client, cfg config.WhatsApp) {
	switch strings.ToLower(strings.TrimSpace(cfg.PairingMode)) {
	case "", "manual", "off":
		return
	case "code":
		if cfg.Phone == "" {
			logger.Error("pairing mode is code but no phone number is configured; ignoring", "setting", "WHATSAPP_PHONE")
			return
		}
		notice, err := client.BeginPhoneCode(ctx, cfg.Phone)
		if err != nil {
			logger.Error("startup phone-code pairing failed", "error", err)
			return
		}
		logger.Warn("whatsapp pairing code issued at startup; use /pair in the meta group to receive it", "expires_at", notice.ExpiresAt.UTC())
	case "qr":
		ch, err := client.BeginQR(ctx)
		if err != nil {
			logger.Error("startup QR pairing failed", "error", err)
			return
		}
		logger.Warn("whatsapp QR pairing started; use /pair in the meta group to receive the code")
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case notice, ok := <-ch:
					if !ok {
						return
					}
					logger.Info("whatsapp QR notice refreshed; request it with /pair", "expires_at", notice.ExpiresAt.UTC())
				}
			}
		}()
	default:
		logger.Warn("unknown whatsapp pairing mode, expected qr or code", "mode", cfg.PairingMode)
	}
}

func parseLogLevel(levelStr string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func setupLogger(level slog.Level) *slog.Logger {
	opts := &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			key := strings.ToLower(a.Key)
			if strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") {
				return slog.String(a.Key, "[redacted]")
			}
			return a
		},
	}
	handler := slog.NewJSONHandler(os.Stdout, opts)
	return slog.New(handler)
}

func resolveEnvPath(envFlag, configFlag string, getenv func(string) string, stat func(string) (os.FileInfo, error)) string {
	if envFlag != "" {
		return envFlag
	}
	if configFlag != "" {
		return configFlag
	}
	if getenv != nil {
		if val := getenv("WHATSGRAM_ENV"); val != "" {
			return val
		}
		if val := getenv("WHATSGRAM_CONFIG"); val != "" {
			return val
		}
	}
	if stat != nil {
		if _, err := stat(".env"); err == nil {
			return ".env"
		}
	}
	return ""
}

func main() {
	var (
		envPath    string
		configPath string
		logLevel   string
	)

	flag.StringVar(&envPath, "env", "", "path to .env configuration file")
	flag.StringVar(&configPath, "config", "", "path to .env configuration file (alias for -env)")
	flag.StringVar(&logLevel, "log-level", "info", "log level (debug, info, warn, error)")
	flag.Parse()

	if envLevel := os.Getenv("LOG_LEVEL"); envLevel != "" && logLevel == "info" {
		logLevel = envLevel
	}

	logger := setupLogger(parseLogLevel(logLevel))
	slog.SetDefault(logger)

	logger.Info("starting whatsgram bridge")

	resolvedPath := resolveEnvPath(envPath, configPath, os.Getenv, os.Stat)

	cfg, err := config.Load(resolvedPath, nil)
	if err != nil {
		logger.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	str, err := store.OpenWithOptions(ctx, cfg.Database.Path, cfg.Database.BusyTimeout, store.Options{
		MaxInboxCount:  cfg.Runtime.QueueCapacity,
		MaxInboxBytes:  cfg.Media.MaxBytes * 4,
		MaxOutboxCount: cfg.Runtime.QueueCapacity,
		MaxOutboxBytes: cfg.Media.MaxBytes * 4,
	})
	if err != nil {
		logger.Error("failed to open database store", "error", err)
		os.Exit(1)
	}
	defer str.Close()

	// The pipeline owns temp files and ffmpeg. A failure to create it is fatal:
	// every later media conversion would fail the same way, and the coordinator
	// would silently fall back to forwarding unconverted bytes.
	ffmpeg := media.NewFFmpeg(cfg.Media.FFmpeg, cfg.Media.Timeout)
	// Applied here rather than inside the pipeline so the limit stays a
	// configuration decision: a long recording is capped instead of occupying a
	// worker for its whole duration.
	ffmpeg.MaxDuration = cfg.Media.MaxDuration
	pipeline, err := media.NewPipeline(cfg.Media.TempDir, ffmpeg)
	if err != nil {
		logger.Error("failed to initialize media pipeline", "error", err)
		os.Exit(1)
	}

	lastContact := telegramResumePoint(ctx, str, cfg.Database.Path, logger)

	tgClient, err := telegram.New(cfg.Telegram, nil, logger.With("component", "telegram"))
	if err != nil {
		logger.Error("failed to initialize telegram client", "error", err)
		os.Exit(1)
	}
	tgClient.BindParts(str)
	tgClient.BindPolling(str, telegram.PollOptions{LastContact: lastContact})

	initCtx, initCancel := context.WithTimeout(ctx, cfg.Runtime.OperationTimeout)
	defer initCancel()

	if err := tgClient.Initialize(initCtx); err != nil {
		logger.Error("failed to initialize telegram bot session", "error", err)
		os.Exit(1)
	}

	botUsername := tgClient.BotUsername()
	if botUsername == "" {
		botUsername = "WhatsgramBot"
	}

	policy, err := admin.NewPolicyWithOwner(cfg.Telegram.ChatID, cfg.Telegram.OwnerUserID, cfg.Telegram.AllowedUserIDs, botUsername)
	if err != nil {
		logger.Error("failed to initialize admin policy", "error", err)
		os.Exit(1)
	}

	deviceStore, err := str.SessionStore().GetFirstDevice(ctx)
	if err != nil {
		logger.Error("failed to load whatsapp device session", "error", err)
		os.Exit(1)
	}
	if deviceStore == nil {
		deviceStore = str.SessionStore().NewDevice()
	}

	waOpts := whatsapp.Options{
		Logger:             logger.With("component", "whatsapp"),
		ReconnectBase:      cfg.Runtime.RetryBase,
		ReconnectMax:       cfg.Runtime.RetryMax,
		MaxConnectAttempts: cfg.Runtime.MaxAttempts,
		// "recent" opts into backfilling history; "none" means the sync is ignored
		// instead of imported, which is what the documented default asks for.
		HistoryPolicy: cfg.WhatsApp.HistoryPolicy,
	}

	waClient, err := whatsapp.New(ctx, deviceStore, waOpts)
	if err != nil {
		logger.Error("failed to initialize whatsapp client", "error", err)
		os.Exit(1)
	}
	waClient.BindSink(str.Accept)

	coord, err := coordinator.New(
		cfg,
		str,
		tgClient,
		waClient,
		waClient,
		policy,
		coordinator.WithLeaseDuration(deliveryLease(cfg.Runtime.OperationTimeout)),
		coordinator.WithTranscoder(pipeline.WithWorkers(cfg.Media.Workers)),
		coordinator.WithLogger(logger.With("component", "coordinator")),
	)
	if err != nil {
		logger.Error("failed to initialize coordinator", "error", err)
		os.Exit(1)
	}

	var wg sync.WaitGroup

	// A runner that dies must take the process down with a non-zero status.
	// Previously it only called stop(), so main returned normally, the process
	// exited 0 and a supervisor with Restart=on-failure never restarted a dead
	// bridge.
	var runnerErr atomic.Value
	fail := func(runner string, err error) {
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		logger.Error("runner stopped with error", "runner", runner, "error", err)
		runnerErr.CompareAndSwap(nil, err)
		stop()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting telegram runner")
		fail("telegram", tgClient.Run(ctx, str.Accept))
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting coordinator runner")
		fail("coordinator", coord.Run(ctx))
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting whatsapp runner")
		pairingAttempted := false
		for {
			if ctx.Err() != nil {
				return
			}
			if waClient.IsPaired() {
				logger.Info("whatsapp device is paired, running connection loop")
				fail("whatsapp", waClient.Run(ctx, str.Accept))
				return
			}
			// An unpaired device never goes online, so delivery can never succeed.
			// Binding a pairing mode in config used to do nothing at all: the value
			// only rewrote the /pair command, and a "code" deployment waited forever.
			if !pairingAttempted && cfg.WhatsApp.PairingMode != "" {
				pairingAttempted = true
				startPairing(ctx, logger, waClient, cfg.WhatsApp)
			}
			logger.Info("whatsapp is unpaired; send /pair in telegram meta-group to pair")
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()

	<-ctx.Done()
	logger.Info("shutdown signal received, terminating runners...", "timeout", cfg.Runtime.ShutdownTimeout)

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.Runtime.ShutdownTimeout)
	defer shutdownCancel()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		logger.Info("all runners terminated cleanly")
	case <-shutdownCtx.Done():
		logger.Warn("shutdown deadline exceeded, forcing termination")
	}

	if failure := runnerErr.Load(); failure != nil {
		logger.Error("whatsgram bridge stopped because a runner failed", "error", failure)
		str.Close()
		os.Exit(1)
	}
	logger.Info("whatsgram bridge stopped")
}
