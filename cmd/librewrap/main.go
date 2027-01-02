package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/doctor"
	"github.com/hzcht/librewrap/internal/envfile"
	"github.com/hzcht/librewrap/internal/probe"
	"github.com/hzcht/librewrap/internal/proxy"
)

const (
	shutdownTimeout    = 10 * time.Second
	watchInterval      = 1 * time.Second
	stateFlushInterval = 30 * time.Second
)

// buildVersion is surfaced through /healthz and /stats; override with -ldflags.
var buildVersion = "0.11.0"

type cliOptions struct {
	command          string // "", "serve", "probe", "doctor", "opencode-config", "init", "migrate-budgets", "route", "stop", "restart", "estimate", "quotas", "savings", "drill"
	configPath       string
	envPath          string
	pidFile          string
	logFile          string
	dryRun           bool
	stats            bool
	probeJSON        bool
	probeTools       bool
	probeStream      bool
	doctorJSON       bool
	force            bool
	estimateFile     string
	estimateAlias    string
	estimateAllTiers bool
	initOpencode     bool
	opencodePath     string
	routeFile        string
	routeJSON        bool
	drillTier        string
	catalogFrom      string
	catalogFeed      string
	catalogOut       string
	evalFile         string
	evalAliases      string
	evalBaseURL      string
	evalOut          string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "librewrap:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	return runWithOutput(args, os.Stdout, os.Stderr)
}

func runWithOutput(args []string, stdout, stderr io.Writer) error {
	opts, err := parseFlags(args)
	if err != nil {
		return err
	}
	switch opts.command {
	case "doctor":
		rep := doctor.Run(context.Background(), doctor.Options{ConfigPath: opts.configPath, EnvPath: opts.envPath})
		if opts.doctorJSON {
			return doctor.WriteJSON(stdout, rep)
		}
		return doctor.WriteText(stdout, rep)
	case "stop":
		return stopCommand(opts, stdout)
	case "restart":
		return restartCommand(opts, stdout)
	case "drill":
		return runDrill(stdout, opts.drillTier)
	case "catalog":
		return runCatalog(stdout, opts)
	}
	if opts.envPath != "" {
		if err := envfile.Load(opts.envPath); err != nil {
			return err
		}
	}
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return err
	}
	switch opts.command {
	case "estimate":
		return runEstimateWithOptions(stdout, cfg, opts.estimateFile, opts.estimateAlias, opts.estimateAllTiers)
	case "quotas":
		return runQuotas(stdout, cfg)
	case "savings":
		return runSavings(stdout, cfg)
	case "probe":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runProbeWithOptions(ctx, cfg, probe.Options{Tools: opts.probeTools, Stream: opts.probeStream}, opts.probeJSON, stdout)
	case "opencode-config":
		return writeOpencodeConfig(stdout, cfg)
	case "init":
		if !opts.initOpencode {
			return errors.New("init requires --opencode")
		}
		return runInitOpencode(stdout, cfg, opts.opencodePath, opts.dryRun)
	case "migrate-budgets":
		return runMigrateBudgets(stdout, cfg, opts.configPath, opts.dryRun)
	case "eval":
		return runEval(stdout, cfg, opts)
	}
	guard, err := budget.New(budget.Options{
		DayBoundary:  cfg.BudgetGuard.DayBoundary,
		Budgets:      cfg.BudgetGuard.BudgetConfigs(),
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
	})
	if err != nil {
		return err
	}
	if opts.command == "route" {
		return runRoute(stdout, cfg, guard, opts.routeFile, opts.routeJSON)
	}
	switch {
	case opts.dryRun:
		return printDryRun(stdout, cfg)
	case opts.stats:
		return printStats(stdout, guard)
	default:
		logger := newLogger(cfg.Logging, stderr)
		return serve(cfg, guard, logger, opts, stderr)
	}
}

func parseFlags(args []string) (cliOptions, error) {
	if len(args) > 0 {
		switch args[0] {
		case "probe":
			return parseProbeFlags(args[1:])
		case "doctor":
			return parseDoctorFlags(args[1:])
		case "opencode-config":
			return parseOpencodeConfigFlags(args[1:])
		case "init":
			return parseInitFlags(args[1:])
		case "migrate-budgets":
			return parseMigrateBudgetsFlags(args[1:])
		case "route":
			return parseRouteFlags(args[1:])
		case "stop":
			return parseStopFlags(args[1:])
		case "restart":
			return parseRestartFlags(args[1:])
		case "estimate":
			return parseEstimateFlags(args[1:])
		case "quotas":
			return parseSimpleFlags("quotas", args[1:])
		case "savings":
			return parseSimpleFlags("savings", args[1:])
		case "drill":
			return parseDrillFlags(args[1:])
		case "catalog":
			return parseCatalogFlags(args[1:])
		case "eval":
			return parseEvalFlags(args[1:])
		case "serve":
			fs := flag.NewFlagSet("librewrap serve", flag.ContinueOnError)
			var opts cliOptions
			opts.command = "serve"
			bindConfigFlags(fs, &opts)
			fs.StringVar(&opts.pidFile, "pid-file", "", "override server.pid_file path")
			fs.BoolVar(&opts.dryRun, "dry-run", false, "validate config and environment, then exit")
			fs.BoolVar(&opts.stats, "stats", false, "print budget ledger status as JSON and exit")
			if err := fs.Parse(args[1:]); err != nil {
				return cliOptions{}, err
			}
			return opts, nil
		}
	}
	fs := flag.NewFlagSet("librewrap", flag.ContinueOnError)
	var opts cliOptions
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.pidFile, "pid-file", "", "override server.pid_file path")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "validate config and environment, then exit")
	fs.BoolVar(&opts.stats, "stats", false, "print budget ledger status as JSON and exit")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseEstimateFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap estimate", flag.ContinueOnError)
	opts := cliOptions{command: "estimate"}
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.estimateFile, "file", "", "request JSON file to estimate")
	fs.StringVar(&opts.estimateAlias, "alias", "", "alias name (default: all aliases)")
	fs.BoolVar(&opts.estimateAllTiers, "all-tiers", false, "show every alias and all ladder tiers (overrides --alias)")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseDrillFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap drill", flag.ContinueOnError)
	opts := cliOptions{command: "drill", drillTier: "all"}
	fs.StringVar(&opts.drillTier, "tier", "all", "drill tier: cheap, local or all")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseCatalogFlags(args []string) (cliOptions, error) {
	if len(args) == 0 || args[0] != "enrich" {
		return cliOptions{}, errors.New("catalog requires subcommand: enrich")
	}
	fs := flag.NewFlagSet("librewrap catalog enrich", flag.ContinueOnError)
	opts := cliOptions{command: "catalog", catalogFeed: "docs/providers.json"}
	fs.StringVar(&opts.catalogFrom, "from", "", "local models.dev api.json snapshot path")
	fs.StringVar(&opts.catalogFeed, "feed", "docs/providers.json", "provider feed JSON to enrich")
	fs.StringVar(&opts.catalogOut, "out", "", "output path (default stdout)")
	if err := fs.Parse(args[1:]); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseEvalFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap eval", flag.ContinueOnError)
	opts := cliOptions{command: "eval"}
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.evalFile, "file", "", "JSONL prompts file (JSON request bodies or plain-text prompts)")
	fs.StringVar(&opts.evalAliases, "aliases", "", "comma-separated aliases to replay (default: librewrap/auto or first alias)")
	fs.StringVar(&opts.evalBaseURL, "base-url", "", "override OpenAI-compatible base URL (default: from server.listen)")
	fs.StringVar(&opts.evalOut, "out", "", "write JSON report to this path")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseSimpleFlags(name string, args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap "+name, flag.ContinueOnError)
	opts := cliOptions{command: name}
	bindConfigFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseProbeFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap probe", flag.ContinueOnError)
	opts := cliOptions{command: "probe"}
	bindConfigFlags(fs, &opts)
	fs.BoolVar(&opts.probeJSON, "json", false, "print probe results as JSON")
	fs.BoolVar(&opts.probeTools, "tools", false, "send tool definitions and require valid tool call JSON")
	fs.BoolVar(&opts.probeStream, "stream", false, "probe with SSE streaming and record TTFT")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseDoctorFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap doctor", flag.ContinueOnError)
	opts := cliOptions{command: "doctor"}
	bindConfigFlags(fs, &opts)
	fs.BoolVar(&opts.doctorJSON, "json", false, "print doctor report as JSON")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseOpencodeConfigFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap opencode-config", flag.ContinueOnError)
	opts := cliOptions{command: "opencode-config"}
	bindConfigFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseInitFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap init", flag.ContinueOnError)
	opts := cliOptions{command: "init"}
	bindConfigFlags(fs, &opts)
	fs.BoolVar(&opts.initOpencode, "opencode", false, "merge providers.librewrap and default model into OpenCode config")
	fs.StringVar(&opts.opencodePath, "opencode-path", "", "path to opencode.jsonc (default ~/.config/opencode/opencode.jsonc)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "print merged OpenCode config without writing")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseRouteFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap route", flag.ContinueOnError)
	opts := cliOptions{command: "route"}
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.routeFile, "file", "", "request JSON file to preview")
	fs.BoolVar(&opts.routeJSON, "json", false, "print routing preview as JSON")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseMigrateBudgetsFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap migrate-budgets", flag.ContinueOnError)
	opts := cliOptions{command: "migrate-budgets"}
	bindConfigFlags(fs, &opts)
	fs.BoolVar(&opts.dryRun, "dry-run", false, "show planned budget migrations without writing config")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseStopFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap stop", flag.ContinueOnError)
	opts := cliOptions{command: "stop"}
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.pidFile, "pid-file", "", "override server.pid_file path")
	fs.BoolVar(&opts.force, "force", false, "kill the PID from the PID file when /healthz lacks the librewrap service identity")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func parseRestartFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("librewrap restart", flag.ContinueOnError)
	opts := cliOptions{command: "restart"}
	bindConfigFlags(fs, &opts)
	fs.StringVar(&opts.pidFile, "pid-file", "", "override server.pid_file path")
	fs.StringVar(&opts.logFile, "log-file", "", "log file for the detached server (default: librewrap.log next to the PID file)")
	fs.BoolVar(&opts.force, "force", false, "kill the PID from the PID file when /healthz lacks the librewrap service identity")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	return opts, nil
}

func bindConfigFlags(fs *flag.FlagSet, opts *cliOptions) {
	fs.StringVar(&opts.configPath, "config", "config.yaml", "path to config file")
	fs.StringVar(&opts.envPath, "env-file", "", "optional KEY=VALUE file; existing env vars win")
}

func runProbeWithOptions(ctx context.Context, cfg *config.Config, probeOpts probe.Options, asJSON bool, out io.Writer) error {
	var results []probe.Result
	if probeOpts == (probe.Options{}) {
		results = probe.Run(ctx, cfg, nil)
	} else {
		results = probe.RunWithOptions(ctx, cfg, nil, probeOpts)
	}
	if asJSON {
		return probe.WriteJSON(out, results)
	}
	return probe.WriteTable(out, results)
}

func printDryRun(w io.Writer, cfg *config.Config) error {
	_, err := fmt.Fprintf(w, "config OK: %d provider(s), %d alias(es), currency=%s daily_limit=%.2f monthly_limit=%.2f storage=%s\n",
		len(cfg.Providers), len(cfg.Aliases), cfg.BudgetGuard.Currency,
		cfg.BudgetGuard.Limits.Daily, cfg.BudgetGuard.Limits.Monthly, cfg.BudgetGuard.StoragePath)
	if err != nil {
		return fmt.Errorf("write dry-run summary: %w", err)
	}
	for _, name := range cfg.AliasNames() {
		a := cfg.Aliases[name]
		if _, err := fmt.Fprintf(w, "  alias %s: type=%s strategy=%s\n", name, a.Type, a.Strategy); err != nil {
			return fmt.Errorf("write dry-run alias: %w", err)
		}
	}
	return nil
}

func printStats(w io.Writer, guard *budget.Guard) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(guard.Status()); err != nil {
		return fmt.Errorf("encode stats: %w", err)
	}
	return nil
}

func serve(cfg *config.Config, guard *budget.Guard, logger *slog.Logger, opts cliOptions, _ io.Writer) error {
	proxy.Version = buildVersion
	logger, eventsCloser, err := attachEventsFile(logger, cfg.Logging)
	if err != nil {
		return err
	}
	if eventsCloser != nil {
		defer func() {
			// NOERR: closing an append-only event log at shutdown has no recovery path.
			_ = eventsCloser.Close()
		}()
	}
	srv := proxy.New(cfg, guard, logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.SetShutdownHook(stop)
	if opts.configPath != "" {
		cfgPath := opts.configPath
		envPath := opts.envPath
		srv.SetReloadLoader(func() (*config.Config, error) { return loadConfigFresh(cfgPath, envPath) })
		if cfg.Server.WatchConfig {
			go watchConfig(ctx, cfgPath, envPath, srv, logger)
		}
	}
	pidPath := cfg.Server.PIDFile
	if opts.pidFile != "" {
		pidPath = opts.pidFile
	}
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Server.Listen, err)
	}
	if pidPath != "" {
		if err := writePIDFile(pidPath, os.Getpid()); err != nil {
			logger.Warn("pid file write failed", "path", pidPath, "error", err.Error())
		}
		defer removePIDFile(pidPath, os.Getpid(), logger)
	}
	stopState := srv.StartStatePersistence(ctx, stateFlushInterval)
	defer stopState()
	stopReconcile := srv.StartBudgetReconcile(ctx, 0)
	defer stopReconcile()
	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: time.Duration(cfg.Server.ReadTimeoutSec) * time.Second,
		IdleTimeout:       time.Duration(cfg.Server.IdleTimeoutSec) * time.Second,
		// WriteTimeout stays 0: SSE streams may outlive any fixed server timeout.
	}
	errCh := make(chan error, 1) // buffered: single server goroutine sends one result
	// Lifecycle: exits after sending the Serve result to errCh.
	go func() {
		logger.Info("librewrap listening", "addr", ln.Addr().String(), "version", buildVersion, "pid", os.Getpid())
		errCh <- httpServer.Serve(ln)
	}()
	select {
	case <-ctx.Done():
		logger.Info("shutting down", "op", "lifecycle")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Warn("graceful shutdown timed out; closing active connections", "op", "lifecycle", "error", err.Error())
			// NOERR: best-effort close; Serve's exit is collected from errCh below.
			_ = httpServer.Close()
		}
		cancel()
		return serverResult(<-errCh)
	case err := <-errCh:
		return serverResult(err)
	}
}

// loadConfigFresh reloads config with a fresh .env map that overrides process
// environment values, so rotated keys apply without restarting the process.
func loadConfigFresh(cfgPath, envPath string) (*config.Config, error) {
	envMap := map[string]string{}
	if envPath != "" {
		m, err := envfile.ReadMap(envPath)
		if err != nil {
			return nil, err
		}
		envMap = m
	}
	lookup := func(name string) (string, bool) {
		if v, ok := envMap[name]; ok && v != "" {
			return v, true
		}
		v, ok := os.LookupEnv(name)
		return v, ok
	}
	return config.LoadWithLookup(cfgPath, lookup)
}

func writePIDFile(path string, pid int) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("mkdir pid dir: %w", err)
		}
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return fmt.Errorf("write pid file: %w", err)
	}
	return nil
}

func removePIDFile(path string, pid int, logger *slog.Logger) {
	// #nosec G304 -- pid file path is an operator-configured local path.
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if string(data) != strconv.Itoa(pid) {
		return
	}
	if err := os.Remove(path); err != nil && logger != nil {
		logger.Warn("pid file remove failed", "path", path, "error", err.Error())
	}
}

func serverResult(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func newLogger(cfg config.LoggingConfig, stderr io.Writer) *slog.Logger {
	if stderr == nil {
		stderr = os.Stderr
	}
	var level slog.Level
	switch cfg.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if cfg.Format == "console" {
		return slog.New(slog.NewTextHandler(stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(stderr, opts))
}
