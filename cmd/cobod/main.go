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

	"cobo.local/agent/internal/adapters/credentials"
	"cobo.local/agent/internal/adapters/localtool"
	"cobo.local/agent/internal/adapters/provider"
	"cobo.local/agent/internal/adapters/sqlite"
	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/httpapi"
)

func main() {
	if err := run(); err != nil {
		slog.Error("cobod", "error", err)
		os.Exit(1)
	}
}
func run() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	data := os.Getenv("COBO_HOME")
	if data == "" {
		data = filepath.Join(home, "Library", "Application Support", "Cobo")
	}
	path := flag.String("data", data, "Cobo runtime and database directory")
	workers := flag.Int("workers", 4, "Maximum concurrent runs across distinct workspaces")
	flag.Parse()
	dir, err := filepath.Abs(*path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("Cobo data directory must be a private directory (0700): %s", dir)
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
	if err := storage.Recover(); err != nil {
		return err
	}
	secrets, err := credentials.Open(filepath.Join(dir, "credentials.json"))
	if err != nil {
		return err
	}
	service := app.New(storage, provider.New(), secrets, localtool.Factory{HomeDir: dir, SkillsDir: filepath.Join(dir, "skills")})
	if *workers > 0 {
		service.SetMaxWorkers(*workers)
	}
	token := agent.ID() + agent.ID()
	endpoint := filepath.Join(dir, "endpoint.json")
	if err := publish(dir, endpoint, map[string]string{"url": "http://" + listener.Addr().String(), "token": token}); err != nil {
		return err
	}
	defer os.Remove(endpoint)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	httpServer := &http.Server{
		Handler:           httpapi.New(service, token),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	done := make(chan struct{})
	go func() { defer close(done); service.Worker(ctx) }()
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
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func publish(dir, path string, data map[string]string) error {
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
