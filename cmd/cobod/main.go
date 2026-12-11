package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/credentials"
	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/mcpclient"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/httpapi"
)

// Build metadata injected at release time via -ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if err := run(); err != nil {
		slog.Error("cobod", "error", err)
		os.Exit(1)
	}
}
func run() error {
	defaultData, err := config.HomeDir("")
	if err != nil {
		return err
	}
	path := flag.String("data", defaultData, "Cobo runtime and database directory")
	workers := flag.Int("workers", 0, "Maximum concurrent runs across distinct workspaces (overrides config.json)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("cobod %s (%s, %s)\n", version, commit, date)
		return nil
	}
	dir, err := filepath.Abs(*path)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("a backend already owns this data directory")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()

	storage, err := sqlite.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		return err
	}
	defer storage.Close()
	storage.SetPricingProvider(func() map[string]config.Price {
		if cfg, ok, err := config.ReadFile(config.GlobalPath(dir)); err == nil && ok {
			return cfg.Pricing
		}
		return nil
	})
	if err := storage.Recover(); err != nil {
		return err
	}
	secrets, err := credentials.Open(filepath.Join(dir, "credentials.json"))
	if err != nil {
		return err
	}
	mcpPool := mcpclient.NewPool(10 * time.Minute)
	defer mcpPool.Close()
	service := app.New(storage, provider.New(), secrets, localtool.Factory{
		HomeDir:   dir,
		SkillsDir: filepath.Join(dir, "skills"),
		MCPPool:   mcpPool,
	})
	service.SetHomeDir(dir)
	effectiveWorkers := config.DefaultWorkers
	if resolved, cfgErr := config.Load(config.LoadOptions{HomeDir: dir}); cfgErr == nil && resolved.Effective.Workers != nil {
		effectiveWorkers = *resolved.Effective.Workers
	} else if cfgErr != nil {
		slog.Warn("load global config.json", "error", cfgErr)
	}
	if *workers > 0 {
		effectiveWorkers = *workers
	}
	service.SetMaxWorkers(effectiveWorkers)
	token := agent.ID() + agent.ID()
	endpoint := filepath.Join(dir, "endpoint.json")
	exePath, binMtime := currentBinaryMeta()
	startedAt := time.Now().UTC().Format(time.RFC3339)
	epMeta := map[string]any{
		"url":         "http://" + listener.Addr().String(),
		"token":       token,
		"pid":         os.Getpid(),
		"version":     version,
		"commit":      commit,
		"binary":      exePath,
		"binaryMtime": binMtime,
		"startedAt":   startedAt,
	}
	if err := publish(dir, endpoint, epMeta); err != nil {
		return err
	}
	defer os.Remove(endpoint)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	httpServer := &http.Server{
		Handler: httpapi.NewWithOptions(service, token, httpapi.Options{
			Version:   version,
			Commit:    commit,
			Date:      date,
			PID:       os.Getpid(),
			StartedAt: startedAt,
			Binary:    exePath,
			Shutdown:  stop,
		}),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	done := make(chan struct{})
	go func() { defer close(done); service.Worker(ctx) }()
	schedDone := make(chan struct{})
	go func() { defer close(schedDone); service.RunTriggerScheduler(ctx) }()
	failure := make(chan error, 1)
	go func() { failure <- httpServer.Serve(listener) }()
	slog.Info("Cobo backend ready", "address", listener.Addr().String())
	select {
	case err = <-failure:
		stop()
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdown)
	select {
	case <-done:
	case <-shutdown.Done():
		return errors.New("worker did not stop before the shutdown deadline")
	}
	select {
	case <-schedDone:
	case <-shutdown.Done():
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
// ensurePrivateDir creates dir with 0700 permissions and rejects symlinks or
// directories owned by another user. If an existing real directory owned by the
// current user has looser permissions (e.g. 0755), it tightens them to 0700.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("Cobo data directory must be a real directory (not a symlink): %s", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Getuid() {
			return fmt.Errorf("Cobo data directory must be a private directory (0700) owned by current user: %s", dir)
		}
		prev := info.Mode().Perm()
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("failed to tighten Cobo data directory to 0700 (%s): %w", dir, err)
		}
		info, err = os.Lstat(dir)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("Cobo data directory must be a private directory (0700): %s", dir)
		}
		slog.Warn("tightened Cobo data directory permissions to 0700", "dir", dir, "previous", fmt.Sprintf("%04o", prev))
	}
	return nil
}

func currentBinaryMeta() (string, int64) {
	exe, err := os.Executable()
	if err != nil {
		return "", 0
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	if info, err := os.Stat(exe); err == nil {
		return exe, info.ModTime().UnixNano()
	}
	return exe, 0
}

func publish(dir, path string, data any) error {
	tmp, err := os.CreateTemp(dir, "endpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := json.NewEncoder(tmp).Encode(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
