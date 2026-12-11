package daemonctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/protocol"
)

// Endpoint mirrors ~/.cobo/endpoint.json published by cobod.
// Additional fields beyond url/token are optional so older cobod processes remain readable.
type Endpoint struct {
	URL         string `json:"url"`
	Token       string `json:"token"`
	PID         int    `json:"pid,omitempty"`
	Version     string `json:"version,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Binary      string `json:"binary,omitempty"`
	BinaryMtime int64  `json:"binaryMtime,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
}

// Health mirrors GET /v1/daemon/health from cobod.
type Health struct {
	Ready      bool   `json:"ready"`
	Version    string `json:"version,omitempty"`
	Commit     string `json:"commit,omitempty"`
	PID        int    `json:"pid,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	Binary     string `json:"binary,omitempty"`
	ActiveRuns int    `json:"activeRuns"`
}

// Status summarizes the live state of cobod for a given Cobo data directory.
type Status struct {
	DataDir         string   `json:"dataDir"`
	EndpointPath    string   `json:"endpointPath"`
	LogPath         string   `json:"logPath"`
	Running         bool     `json:"running"`
	Healthy         bool     `json:"healthy"`
	Stale           bool     `json:"stale"`
	Legacy          bool     `json:"legacy,omitempty"`
	StaleReason     string   `json:"staleReason,omitempty"`
	Endpoint        Endpoint `json:"endpoint,omitempty"`
	Health          Health   `json:"health,omitempty"`
	InstalledBinary  string                  `json:"installedBinary,omitempty"`
	InstalledMtime   int64                   `json:"installedMtime,omitempty"`
	ProtocolMismatch *protocol.MismatchError `json:"protocolMismatch,omitempty"`
	Error            string                  `json:"error,omitempty"`
}

// ActiveRunsError indicates cobod refused graceful shutdown because runs are active.
type ActiveRunsError struct {
	ActiveRuns int
	Message    string
}

func (e *ActiveRunsError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("cobod has %d active run(s); wait for completion or pass --force", e.ActiveRuns)
}

// StopOptions tunes graceful cobod shutdown.
type StopOptions struct {
	Force   bool
	Timeout time.Duration
}

// StopResult describes how cobod stopped.
type StopResult struct {
	WasRunning bool
	Previous   Status
	Method     string // "http", "sigterm", "none"
}

// RestartResult describes the outcome of restarting cobod.
type RestartResult struct {
	Previous              Status
	Current               Status
	RespawnedBySupervisor bool
}

// EnsureResult reports how EnsureStarted connected to cobod.
type EnsureResult struct {
	Endpoint           Endpoint
	Started            bool
	Recycled           bool
	StaleSkippedActive bool
	StaleLegacy        bool
	ActiveRuns         int
	PreviousVersion    string
	CurrentVersion     string
	ProtocolMismatch   *protocol.MismatchError
}

// FindBinary locates the cobod executable: sibling next to the current binary first,
// then PATH. Symlinks are resolved so Homebrew upgrades change the resolved path cleanly.
func FindBinary() (string, int64, bool) {
	candidates := make([]string, 0, 2)
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "cobod"))
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" && resolved != exe {
			candidates = append(candidates, filepath.Join(filepath.Dir(resolved), "cobod"))
		}
	}
	for _, cand := range candidates {
		if bin, mtime, ok := statExecutable(cand); ok {
			return bin, mtime, true
		}
	}
	if p, err := exec.LookPath("cobod"); err == nil {
		if bin, mtime, ok := statExecutable(p); ok {
			return bin, mtime, true
		}
	}
	return "", 0, false
}

func statExecutable(path string) (string, int64, bool) {
	resolved := path
	if r, err := filepath.EvalSymlinks(path); err == nil && r != "" {
		resolved = r
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", 0, false
	}
	return resolved, info.ModTime().UnixNano(), true
}

// ShouldAutoStart returns whether cobo should launch cobod automatically.
func ShouldAutoStart(homeDir string, noAutoStart bool) bool {
	if noAutoStart {
		return false
	}
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return true
	}
	if cfg, ok, err := config.ReadFile(config.GlobalPath(dir)); err == nil && ok && cfg.AutoStartDaemon != nil {
		return *cfg.AutoStartDaemon
	}
	return true
}

// ReadEndpoint reads and validates <homeDir>/endpoint.json.
func ReadEndpoint(homeDir string) (Endpoint, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return Endpoint{}, err
	}
	return readEndpointInDir(dir)
}

func readEndpointInDir(dir string) (Endpoint, error) {
	path := filepath.Join(dir, "endpoint.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return Endpoint{}, fmt.Errorf("cannot connect to cobod (%s): %w", path, err)
	}
	var ep Endpoint
	if err := json.Unmarshal(raw, &ep); err != nil {
		return Endpoint{}, errors.New("invalid cobod endpoint.json")
	}
	ep.URL = strings.TrimRight(strings.TrimSpace(ep.URL), "/")
	ep.Token = strings.TrimSpace(ep.Token)
	if err := validateEndpoint(ep); err != nil {
		return Endpoint{}, err
	}
	return ep, nil
}

func validateEndpoint(ep Endpoint) error {
	if ep.URL == "" || ep.Token == "" {
		return errors.New("invalid cobod endpoint.json")
	}
	u, err := url.Parse(ep.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid local cobod endpoint metadata")
	}
	return nil
}

// CheckHealth pings GET /v1/daemon/health on ep without a client build version string.
func CheckHealth(ctx context.Context, ep Endpoint) (Health, error) {
	return CheckHealthWithVersion(ctx, ep, "")
}

// CheckHealthWithVersion pings GET /v1/daemon/health on ep and checks protocol
// compatibility headers against the compiled client protocol.
func CheckHealthWithVersion(ctx context.Context, ep Endpoint, clientVersion string) (Health, error) {
	if err := validateEndpoint(ep); err != nil {
		return Health{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.URL+"/v1/daemon/health", nil)
	if err != nil {
		return Health{}, err
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	cli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirects disallowed") },
	}
	resp, err := cli.Do(req)
	if err != nil {
		return Health{}, err
	}
	defer resp.Body.Close()
	if mm := protocol.CheckResponse(resp.StatusCode, resp.Header, clientVersion); mm != nil {
		return Health{}, mm
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Health{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Health{}, fmt.Errorf("health HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var h Health
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &h); err != nil {
			return Health{}, err
		}
	}
	if !h.Ready {
		return Health{}, errors.New("cobod reported ready=false")
	}
	return h, nil
}

// Inspect checks whether cobod is running, healthy, and up-to-date relative to the installed binary.
func Inspect(ctx context.Context, homeDir, clientVersion string) Status {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return Status{Error: err.Error()}
	}
	st := Status{
		DataDir:      dir,
		EndpointPath: filepath.Join(dir, "endpoint.json"),
		LogPath:      filepath.Join(dir, "cobod.log"),
	}
	if bin, mtime, ok := FindBinary(); ok {
		st.InstalledBinary = bin
		st.InstalledMtime = mtime
	}
	ep, err := readEndpointInDir(dir)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Endpoint = ep
	hctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	h, err := CheckHealthWithVersion(hctx, ep, clientVersion)
	if err != nil {
		var mm *protocol.MismatchError
		if errors.As(err, &mm) {
			st.Running = true
			st.Healthy = false
			st.Stale = true
			st.Legacy = mm.Kind == protocol.MismatchLegacyServer
			st.ProtocolMismatch = mm
			st.StaleReason = mm.Error()
			st.Error = mm.Error()
			if st.Endpoint.Version == "" && mm.Server.Version != "" {
				st.Endpoint.Version = mm.Server.Version
			}
			return st
		}
		st.Error = err.Error()
		return st
	}
	st.Running = true
	st.Healthy = true
	st.Health = h
	// Merge health metadata into Endpoint view if endpoint.json was minimal.
	if st.Endpoint.PID == 0 && h.PID > 0 {
		st.Endpoint.PID = h.PID
	}
	if st.Endpoint.Version == "" && h.Version != "" {
		st.Endpoint.Version = h.Version
	}
	if st.Endpoint.Commit == "" && h.Commit != "" {
		st.Endpoint.Commit = h.Commit
	}
	if st.Endpoint.Binary == "" && h.Binary != "" {
		st.Endpoint.Binary = h.Binary
	}
	if st.Endpoint.StartedAt == "" && h.StartedAt != "" {
		st.Endpoint.StartedAt = h.StartedAt
	}

	evaluateStaleness(&st, clientVersion)
	return st
}

func evaluateStaleness(st *Status, clientVersion string) {
	if !st.Healthy {
		return
	}
	// Legacy cobod built before rich endpoint/health metadata.
	if st.Endpoint.PID == 0 && st.Endpoint.Binary == "" && st.Endpoint.BinaryMtime == 0 && st.Endpoint.Version == "" {
		st.Stale = true
		st.Legacy = true
		st.StaleReason = "legacy cobod without version metadata"
		return
	}
	if st.InstalledBinary != "" && st.Endpoint.Binary != "" && st.Endpoint.Binary != st.InstalledBinary {
		st.Stale = true
		st.StaleReason = "binary path changed"
		return
	}
	if st.InstalledMtime > 0 && st.Endpoint.BinaryMtime > 0 && st.Endpoint.BinaryMtime != st.InstalledMtime {
		st.Stale = true
		st.StaleReason = "cobod binary updated on disk"
		return
	}
	cv := strings.TrimSpace(clientVersion)
	rv := strings.TrimSpace(st.Endpoint.Version)
	if cv != "" && cv != "dev" && rv != "" && rv != "dev" && cv != rv {
		st.Stale = true
		st.StaleReason = fmt.Sprintf("version mismatch (running %s, cli %s)", rv, cv)
	}
}

// Start launches cobod detached in homeDir if not already healthy.
func Start(ctx context.Context, homeDir, binaryOverride string) (Endpoint, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return Endpoint{}, err
	}
	if ep, err := readEndpointInDir(dir); err == nil {
		hctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		_, herr := CheckHealth(hctx, ep)
		cancel()
		if herr == nil {
			return ep, nil
		}
	}
	bin := strings.TrimSpace(binaryOverride)
	if bin == "" {
		var ok bool
		bin, _, ok = FindBinary()
		if !ok {
			return Endpoint{}, errors.New("could not find cobod binary next to cobo or in PATH")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Endpoint{}, err
	}
	logPath := filepath.Join(dir, "cobod.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return Endpoint{}, err
	}
	cmd := exec.Command(bin, "-data", dir)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return Endpoint{}, fmt.Errorf("start cobod (%s): %w", bin, startErr)
	}
	_ = cmd.Process.Release()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return Endpoint{}, ctx.Err()
		default:
		}
		if ep, err := readEndpointInDir(dir); err == nil {
			hctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			_, herr := CheckHealth(hctx, ep)
			cancel()
			if herr == nil {
				return ep, nil
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	return Endpoint{}, fmt.Errorf("cobod (%s) did not become healthy within 4s (see %s)", bin, logPath)
}

// Stop requests graceful shutdown of the cobod instance serving homeDir.
func Stop(ctx context.Context, homeDir string, opts StopOptions) (StopResult, error) {
	st := Inspect(ctx, homeDir, "")
	res := StopResult{WasRunning: st.Healthy, Previous: st, Method: "none"}
	if !st.Healthy {
		return res, nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	// 1) Prefer authenticated POST /v1/daemon/shutdown (zero PID-reuse risk).
	statusCode, activeRuns, msg, err := requestHTTPShutdown(ctx, st.Endpoint, opts.Force)
	switch {
	case err == nil && statusCode >= 200 && statusCode < 300:
		res.Method = "http"
	case statusCode == http.StatusConflict:
		return res, &ActiveRunsError{ActiveRuns: activeRuns, Message: msg}
	case statusCode == http.StatusNotFound || statusCode == http.StatusMethodNotAllowed || statusCode == http.StatusNotImplemented:
		// Legacy cobod without /v1/daemon/shutdown.
		if st.Endpoint.PID > 0 {
			if sigErr := syscall.Kill(st.Endpoint.PID, syscall.SIGTERM); sigErr != nil && !errors.Is(sigErr, syscall.ESRCH) {
				return res, fmt.Errorf("signal legacy cobod (pid %d): %w", st.Endpoint.PID, sigErr)
			}
			res.Method = "sigterm"
		} else {
			return res, fmt.Errorf("running cobod is a legacy build without /v1/daemon/shutdown or PID metadata; stop it manually (e.g. `pkill -f \"cobod -data %s\"`) and run `cobo daemon start`", st.DataDir)
		}
	default:
		if opts.Force && st.Endpoint.PID > 0 {
			if sigErr := syscall.Kill(st.Endpoint.PID, syscall.SIGTERM); sigErr != nil && !errors.Is(sigErr, syscall.ESRCH) {
				return res, fmt.Errorf("force stop cobod (pid %d): %w", st.Endpoint.PID, sigErr)
			}
			res.Method = "sigterm"
		} else if err != nil {
			return res, fmt.Errorf("shutdown cobod: %w", err)
		} else {
			return res, fmt.Errorf("shutdown cobod: HTTP %d: %s", statusCode, msg)
		}
	}

	// Wait until the old instance stops answering health checks (and its PID exits if known).
	oldURL := st.Endpoint.URL
	oldTok := st.Endpoint.Token
	oldPID := st.Endpoint.PID
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		default:
		}
		hctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		_, herr := CheckHealth(hctx, Endpoint{URL: oldURL, Token: oldTok})
		cancel()
		pidGone := oldPID <= 0 || !processAlive(oldPID)
		if herr != nil && pidGone {
			return res, nil
		}
		time.Sleep(75 * time.Millisecond)
	}
	if opts.Force && oldPID > 0 && processAlive(oldPID) {
		_ = syscall.Kill(oldPID, syscall.SIGKILL)
		time.Sleep(150 * time.Millisecond)
		return res, nil
	}
	return res, fmt.Errorf("timed out waiting for cobod (pid %d) to stop", oldPID)
}

func requestHTTPShutdown(ctx context.Context, ep Endpoint, force bool) (statusCode int, activeRuns int, msg string, err error) {
	path := ep.URL + "/v1/daemon/shutdown"
	if force {
		path += "?force=1"
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, path, bytes.NewReader([]byte("{}")))
	if err != nil {
		return 0, 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirects disallowed") },
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var payload struct {
		Error      string `json:"error"`
		ActiveRuns int    `json:"activeRuns"`
	}
	_ = json.Unmarshal(body, &payload)
	errText := strings.TrimSpace(payload.Error)
	if errText == "" {
		errText = strings.TrimSpace(string(body))
	}
	return resp.StatusCode, payload.ActiveRuns, errText, nil
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Restart gracefully stops any running cobod and brings up a fresh instance.
// If launchd/systemd immediately respawns cobod, Restart detects and reuses it.
func Restart(ctx context.Context, homeDir, clientVersion string, opts StopOptions) (RestartResult, error) {
	prev := Inspect(ctx, homeDir, clientVersion)
	if prev.Healthy {
		if _, err := Stop(ctx, homeDir, opts); err != nil {
			return RestartResult{Previous: prev}, err
		}
		// Give launchd / systemd a short window to respawn if supervised.
		for i := 0; i < 4; i++ {
			time.Sleep(80 * time.Millisecond)
			cur := Inspect(ctx, homeDir, clientVersion)
			if cur.Healthy && (cur.Endpoint.URL != prev.Endpoint.URL || cur.Endpoint.Token != prev.Endpoint.Token) {
				return RestartResult{
					Previous:              prev,
					Current:               cur,
					RespawnedBySupervisor: true,
				}, nil
			}
		}
	}
	if _, err := Start(ctx, homeDir, ""); err != nil {
		return RestartResult{Previous: prev}, err
	}
	cur := Inspect(ctx, homeDir, clientVersion)
	return RestartResult{Previous: prev, Current: cur}, nil
}

// EnsureStarted returns a healthy local cobod endpoint, starting cobod if needed
// and transparently recycling an idle outdated daemon when auto-start is enabled.
func EnsureStarted(ctx context.Context, homeDir, clientVersion string, noAutoStart bool) (EnsureResult, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return EnsureResult{}, err
	}
	st := Inspect(ctx, dir, clientVersion)
	if st.ProtocolMismatch != nil {
		return EnsureResult{
			Endpoint:         st.Endpoint,
			CurrentVersion:   st.Endpoint.Version,
			ProtocolMismatch: st.ProtocolMismatch,
		}, nil
	}
	if st.Healthy {
		if !st.Stale || !ShouldAutoStart(dir, noAutoStart) {
			return EnsureResult{
				Endpoint:       st.Endpoint,
				CurrentVersion: st.Endpoint.Version,
			}, nil
		}
		if st.Legacy {
			return EnsureResult{
				Endpoint:        st.Endpoint,
				StaleLegacy:     true,
				PreviousVersion: st.Endpoint.Version,
				CurrentVersion:  st.Endpoint.Version,
			}, nil
		}
		if st.Health.ActiveRuns > 0 {
			return EnsureResult{
				Endpoint:           st.Endpoint,
				StaleSkippedActive: true,
				ActiveRuns:         st.Health.ActiveRuns,
				PreviousVersion:    st.Endpoint.Version,
				CurrentVersion:     st.Endpoint.Version,
			}, nil
		}
		// Idle outdated daemon -> transparently recycle to the updated cobod binary.
		rr, rerr := Restart(ctx, dir, clientVersion, StopOptions{Timeout: 4 * time.Second})
		if rerr != nil {
			// Fall back gracefully to the still-reachable daemon rather than blocking startup.
			return EnsureResult{
				Endpoint:       st.Endpoint,
				CurrentVersion: st.Endpoint.Version,
			}, nil
		}
		return EnsureResult{
			Endpoint:        rr.Current.Endpoint,
			Recycled:        true,
			PreviousVersion: st.Endpoint.Version,
			CurrentVersion:  rr.Current.Endpoint.Version,
		}, nil
	}

	if !ShouldAutoStart(dir, noAutoStart) {
		ep, rerr := readEndpointInDir(dir)
		return EnsureResult{Endpoint: ep}, rerr
	}
	ep, err := Start(ctx, dir, "")
	if err != nil {
		return EnsureResult{}, err
	}
	return EnsureResult{
		Endpoint:       ep,
		Started:        true,
		CurrentVersion: ep.Version,
	}, nil
}

// TailLog reads the last maxLines lines from <homeDir>/cobod.log.
func TailLog(homeDir string, maxLines int) (string, []string, error) {
	dir, err := config.HomeDir(homeDir)
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "cobod.log")
	if maxLines <= 0 {
		maxLines = 40
	}
	f, err := os.Open(path)
	if err != nil {
		return path, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return path, nil, err
	}
	const maxRead = 64 << 10
	size := info.Size()
	start := int64(0)
	if size > maxRead {
		start = size - maxRead
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return path, nil, err
	}
	raw := strings.ReplaceAll(string(buf[:n]), "\r\n", "\n")
	raw = strings.TrimRight(raw, "\n")
	if raw == "" {
		return path, nil, nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return path, lines, nil
}
