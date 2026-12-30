package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/envfile"
	"github.com/hzcht/librewrap/internal/proxy"
)

const (
	healthPollInterval = 100 * time.Millisecond
	shutdownWait       = 10 * time.Second
	restartWait        = 30 * time.Second
)

// restartWaitDuration is a variable so tests can shorten the readiness wait.
var restartWaitDuration = restartWait

var errNoPIDFile = errors.New("pid file not found")

type healthBody struct {
	Status     string `json:"status"`
	Service    string `json:"service"`
	Version    string `json:"version"`
	StartedAt  string `json:"started_at"`
	ConfigLoad string `json:"config_loaded_at"`
}

func loadRuntimeConfig(opts cliOptions) (*config.Config, error) {
	if opts.envPath != "" {
		if err := envfile.Load(opts.envPath); err != nil {
			return nil, err
		}
	}
	return config.Load(opts.configPath)
}

func localAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func fetchHealth(ctx context.Context, listen string) (healthBody, error) {
	var h healthBody
	// #nosec G704 -- health URL targets the locally configured listen address.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+localAddr(listen)+"/healthz", nil)
	if err != nil {
		return h, err
	}
	client := &http.Client{Timeout: 2 * time.Second}
	// #nosec G704 -- health URL targets the locally configured listen address.
	resp, err := client.Do(req)
	if err != nil {
		return h, err
	}
	defer func() {
		// NOERR: body close errors are not actionable for a health probe.
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return h, fmt.Errorf("read healthz: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return h, fmt.Errorf("healthz returned HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return h, fmt.Errorf("healthz is not JSON: %w", err)
	}
	return h, nil
}

func requestShutdown(ctx context.Context, listen, apiKey string) error {
	// #nosec G704 -- shutdown URL targets the locally configured listen address.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+localAddr(listen)+"/admin/shutdown", nil)
	if err != nil {
		return err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	// #nosec G704 -- shutdown URL targets the locally configured listen address.
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("shutdown request: %w", err)
	}
	defer func() {
		// NOERR: body close errors are not actionable after shutdown was accepted.
		_ = resp.Body.Close()
	}()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("shutdown request returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func readPIDFile(path string) (int, error) {
	// #nosec G304 -- pid file path is an operator-configured local path.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, errNoPIDFile
		}
		return 0, fmt.Errorf("read pid file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("pid file %s has invalid content", path)
	}
	return pid, nil
}

func stopCommand(opts cliOptions, out io.Writer) error {
	cfg, err := loadRuntimeConfig(opts)
	if err != nil {
		return err
	}
	pidPath := opts.pidFile
	if pidPath == "" {
		pidPath = cfg.Server.PIDFile
	}
	return stopWithConfig(cfg, pidPath, opts.force, out)
}

func stopWithConfig(cfg *config.Config, pidPath string, force bool, out io.Writer) error {
	listen := cfg.Server.Listen
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	h, err := fetchHealth(ctx, listen)
	cancel()
	if err == nil && h.Service == "librewrap" {
		reqCtx, reqCancel := context.WithTimeout(context.Background(), 3*time.Second)
		shutdownErr := requestShutdown(reqCtx, listen, cfg.Server.APIKey)
		reqCancel()
		if shutdownErr != nil {
			return shutdownErr
		}
		if !waitUnhealthy(listen, shutdownWait) {
			return fmt.Errorf("shutdown requested but %s is still answering /healthz", listen)
		}
		if pidPath != "" {
			// NOERR: the server removes its own pid file; this only cleans up leftover files.
			_ = os.Remove(pidPath)
		}
		_, _ = fmt.Fprintf(out, "librewrap stopped (listen=%s)\n", listen)
		return nil
	}
	if err == nil && h.Service != "librewrap" {
		if !force {
			return fmt.Errorf("service at %s does not report service=librewrap on /healthz (stale build running?); pass --force to kill PID from %s", listen, pidPath)
		}
		return killFromPIDFile(pidPath, out)
	}
	if force {
		if killErr := killFromPIDFile(pidPath, out); killErr == nil || !errors.Is(killErr, errNoPIDFile) {
			return killErr
		}
	}
	if pid, pidErr := readPIDFile(pidPath); pidErr == nil {
		// NOERR: stale pid file cleanup is best-effort.
		_ = os.Remove(pidPath)
		_, _ = fmt.Fprintf(out, "librewrap is not answering on %s; removed stale pid file %s (pid %d)\n", listen, pidPath, pid)
		return nil
	}
	_, _ = fmt.Fprintf(out, "librewrap is not running (listen=%s)\n", listen)
	return nil
}

func killFromPIDFile(pidPath string, out io.Writer) error {
	if pidPath == "" {
		return errNoPIDFile
	}
	pid, err := readPIDFile(pidPath)
	if err != nil {
		return err
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find pid %d: %w", pid, err)
	}
	if err := proc.Kill(); err != nil {
		return fmt.Errorf("kill pid %d: %w", pid, err)
	}
	// NOERR: removing a pid file of a killed process is best-effort.
	_ = os.Remove(pidPath)
	_, _ = fmt.Fprintf(out, "killed pid %d from %s\n", pid, pidPath)
	return nil
}

func waitUnhealthy(listen string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, err := fetchHealth(ctx, listen)
		cancel()
		if err != nil {
			return true
		}
		time.Sleep(healthPollInterval)
	}
	return false
}

func waitHealthy(listen string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		h, err := fetchHealth(ctx, listen)
		cancel()
		if err == nil && h.Service == "librewrap" {
			return true
		}
		time.Sleep(healthPollInterval * 2)
	}
	return false
}

func restartCommand(opts cliOptions, out io.Writer) error {
	cfg, err := loadRuntimeConfig(opts)
	if err != nil {
		return err
	}
	pidPath := opts.pidFile
	if pidPath == "" {
		pidPath = cfg.Server.PIDFile
	}
	if err := stopWithConfig(cfg, pidPath, opts.force, out); err != nil {
		return err
	}
	return restartWithConfig(cfg, opts, pidPath, out)
}

func restartWithConfig(cfg *config.Config, opts cliOptions, pidPath string, out io.Writer) error {
	absCfg, err := filepath.Abs(opts.configPath)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}
	absPid, err := filepath.Abs(pidPath)
	if err != nil {
		return fmt.Errorf("resolve pid path: %w", err)
	}
	args := []string{"--config", absCfg, "--pid-file", absPid}
	if opts.envPath != "" {
		absEnv, envErr := filepath.Abs(opts.envPath)
		if envErr != nil {
			return fmt.Errorf("resolve env path: %w", envErr)
		}
		args = append(args, "--env-file", absEnv)
	}
	logPath := opts.logFile
	if logPath == "" {
		logPath = filepath.Join(filepath.Dir(absPid), "librewrap.log")
	}
	absLog, err := filepath.Abs(logPath)
	if err != nil {
		return fmt.Errorf("resolve log path: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	pid, err := launchDetached(exe, args, absLog)
	if err != nil {
		return err
	}
	if !waitHealthy(cfg.Server.Listen, restartWaitDuration) {
		return fmt.Errorf("started pid %d but %s did not become healthy within %s (check %s)", pid, cfg.Server.Listen, restartWaitDuration, absLog)
	}
	_, _ = fmt.Fprintf(out, "librewrap restarted pid=%d listen=%s log=%s\n", pid, cfg.Server.Listen, absLog)
	return nil
}

func launchDetached(exe string, args []string, logPath string) (int, error) {
	if dir := filepath.Dir(logPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return 0, fmt.Errorf("create log dir: %w", err)
		}
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- log path is an operator-supplied CLI flag
	if err != nil {
		return 0, fmt.Errorf("open log file: %w", err)
	}
	defer func() {
		// NOERR: closing the parent log handle after spawn is best-effort.
		_ = logFile.Close()
	}()
	cmd := exec.Command(exe, args...) // #nosec G204 -- restarts the librewrap binary with fixed flags
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start librewrap: %w", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Release(); err != nil {
		return pid, fmt.Errorf("release librewrap process: %w", err)
	}
	return pid, nil
}

func fileModSignature(cfgPath, envPath string) string {
	part := func(path string) string {
		info, err := os.Stat(path)
		if err != nil {
			return path + ":missing"
		}
		return fmt.Sprintf("%s:%d:%d", path, info.ModTime().UnixNano(), info.Size())
	}
	sig := part(cfgPath)
	if envPath != "" {
		sig += "|" + part(envPath)
	}
	return sig
}

// watchConfig polls config and env file metadata and triggers a reload when
// either changes. Invalid config is rejected once per file modification so the
// old configuration stays active without a retry hot loop.
func watchConfig(ctx context.Context, cfgPath, envPath string, srv *proxy.Server, logger *slog.Logger) {
	watchConfigInterval(ctx, cfgPath, envPath, srv, logger, watchInterval)
}

func watchConfigInterval(ctx context.Context, cfgPath, envPath string, srv *proxy.Server, logger *slog.Logger, interval time.Duration) {
	lastTried := fileModSignature(cfgPath, envPath)
	pendingSig := ""
	var pendingSince time.Time
	debounce := 5 * interval
	if debounce > 500*time.Millisecond {
		debounce = 500 * time.Millisecond
	}
	if debounce < 30*time.Millisecond {
		debounce = 30 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		sig := fileModSignature(cfgPath, envPath)
		if sig == lastTried {
			pendingSig = ""
			continue
		}
		if sig != pendingSig {
			pendingSig = sig
			pendingSince = time.Now()
			continue
		}
		if time.Since(pendingSince) < debounce {
			continue
		}
		pendingSig = ""
		lastTried = sig
		newCfg, err := loadConfigFresh(cfgPath, envPath)
		if err != nil {
			srv.RecordReloadError(err)
			logger.Warn("config reload rejected", "op", "reload", "source", "watcher", "error", err.Error())
			continue
		}
		if err := srv.Reload(newCfg); err != nil {
			logger.Warn("config reload rejected", "op", "reload", "source", "watcher", "error", err.Error())
		}
	}
}
