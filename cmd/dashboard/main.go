package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jochenrieger/aid/internal/api"
	"github.com/jochenrieger/aid/internal/artifacts"
	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/setupstore"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/web"
	"github.com/jochenrieger/aid/internal/work"
)

const usage = "usage: dashboard serve [options] | history clear [--state-dir DIR] [--yes] | version"

// The confirmation of `history clear` reads standard input. Both are
// variables so a test can stand in for a terminal.
var historyInput io.Reader = os.Stdin

var historyTerminal = func() bool { return terminal(os.Stdin) }

// historyAnswerLimit bounds the confirmation line that is read.
const historyAnswerLimit = 64

// terminal reports a character device that is not the null device. The
// standard library has no terminal query, so every other character device,
// such as /dev/zero, still counts as a terminal, and so does the null device
// where the platform cannot compare the two. That stays safe: the
// confirmation reads one bounded line and only y or yes removes anything.
func terminal(file *os.File) bool {
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Release signal interception as soon as shutdown begins, so a second
	// interrupt retains the operating system's default termination behavior.
	go func() { <-ctx.Done(); stop() }()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "AID:", err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string, out, errout io.Writer) error {
	if len(args) == 1 && args[0] == "launch" {
		return production.LaunchDashboard()
	}
	if len(args) == 1 && args[0] == "provenance" {
		return buildinfo.WriteCatalogue(out)
	}
	if len(args) == 1 && args[0] == "capabilities" {
		return production.WriteCapabilities(out, "dashboard")
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(out, buildinfo.Read().Label())
		return nil
	}
	if len(args) > 0 && args[0] == "history" {
		return clearHistory(ctx, args[1:], out, errout)
	}
	if len(args) == 0 || args[0] != "serve" {
		return errors.New(usage)
	}
	config, err := serveConfig(args[1:], errout)
	if err != nil {
		return err
	}
	if config.Listener != nil {
		defer config.Listener.Close()
	}
	application, err := api.NewApplication(config)
	if err != nil {
		return err
	}
	defer application.Close()
	fmt.Fprintln(out, "AID listening:", application.URL)
	fmt.Fprintln(out, "Server build:", buildinfo.Read().Label())
	fmt.Fprintln(out, "Token file:", application.TokenFile)
	if config.Fixture != "" {
		fmt.Fprintln(out, "Mode: synthetic fixture", config.Fixture)
	} else {
		fmt.Fprintln(out, "Mode: live native, Tailscale, DDEV, container, on-disk LaunchAgents definitions, caller runtime and GUI disable override observations; the page shows each source's availability")
	}
	return application.Run(ctx)
}

// serveConfig parses and validates the options of `serve` before any state is
// opened. It also removes unsafe tool locations from an actual run.
func serveConfig(args []string, errout io.Writer) (api.ApplicationConfig, error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(errout)
	config := api.ApplicationConfig{Assets: web.Assets()}
	flags.IntVar(&config.Port, "port", 3140, "IPv4 loopback port; 0 chooses an available port")
	var socket string
	flags.Func("launchd-socket", "required launchd listener name", func(name string) error {
		if name == "" || socket != "" {
			return errors.New("expected one nonempty socket name")
		}
		socket = name
		return nil
	})
	var devRevision string
	flags.StringVar(&devRevision, "dev-reload", "", "development runner reload identity (set by scripts/dev.sh)")
	flags.StringVar(&config.StateDirectory, "state-dir", "", "private state directory (default: user config directory/ai-dashboard)")
	flags.StringVar(&config.TokenFile, "token-file", "", "existing private bearer token file")
	flags.StringVar(&config.Fixture, "fixture", "", "synthetic preset: healthy, initializing, empty, partial, stale, unavailable, hostile, coverage")
	flags.StringVar(&config.TailscalePath, "tailscale-path", "", "explicit Tailscale executable path")
	var catalogue, catalogueMode string
	flags.StringVar(&catalogueMode, "catalogue-mode", "", "catalogue topology: none, external or bundled")
	flags.StringVar(&config.CatalogueProducer, "catalogue-producer", "", "immutable private catalogue registration ID")
	flags.StringVar(&config.WorkspaceRoot, "workspace-root", "", "bundled catalogue's registered workspace root")
	flags.StringVar(&catalogue, "work-catalogue", "", "absolute catalogue state directory holding directory.json for the Work area; empty leaves Work unconfigured")
	flags.StringVar(&config.History, "history", "on", "retained history in the private state directory: on or off; off neither reads nor writes it")
	if err := flags.Parse(args); err != nil {
		return config, err
	}
	if flags.NArg() != 0 {
		return config, fmt.Errorf("unexpected positional argument")
	}
	if config.History != "on" && config.History != "off" {
		return config, fmt.Errorf("--history must be on or off")
	}
	modeSet, producerSet, rootSet := false, false, false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "catalogue-mode" {
			modeSet = true
		}
		if f.Name == "catalogue-producer" {
			producerSet = true
		}
		if f.Name == "workspace-root" {
			rootSet = true
		}
	})
	if modeSet {
		switch catalogueMode {
		case "none":
			if catalogue != "" {
				return config, fmt.Errorf("--catalogue-mode none cannot use --work-catalogue")
			}
		case "external":
			if catalogue == "" {
				return config, fmt.Errorf("--catalogue-mode external requires --work-catalogue")
			}
		case "bundled":
			if catalogue == "" || config.WorkspaceRoot == "" || config.CatalogueProducer == "" {
				return config, fmt.Errorf("--catalogue-mode bundled requires --work-catalogue, --workspace-root and --catalogue-producer")
			}
		default:
			return config, fmt.Errorf("--catalogue-mode must be none, external or bundled")
		}
	}
	config.CatalogueMode = catalogueMode
	if producerSet && (!modeSet || catalogueMode == "none" || !setupstore.ValidID(setupstore.PrefixProducer, config.CatalogueProducer)) {
		return config, fmt.Errorf("--catalogue-producer requires an explicit external or bundled mode and a valid producer ID")
	}
	if rootSet && (catalogueMode != "bundled" || !filepath.IsAbs(config.WorkspaceRoot) || filepath.Clean(config.WorkspaceRoot) != config.WorkspaceRoot || strings.ContainsAny(config.WorkspaceRoot, "\x00\r\n")) {
		return config, fmt.Errorf("--workspace-root requires bundled mode and a clean absolute directory path")
	}
	if catalogueMode == "bundled" {
		stateDir := config.StateDirectory
		if stateDir == "" {
			var err error
			stateDir, err = state.DefaultDirectory()
			if err != nil {
				return config, fmt.Errorf("private state directory unavailable")
			}
		}
		stateDir, err := filepath.Abs(stateDir)
		if err != nil {
			return config, fmt.Errorf("private state directory unavailable")
		}
		expected, err := catalogueprovider.CatalogueDirectory(stateDir, config.CatalogueProducer)
		if err != nil || expected != catalogue {
			return config, fmt.Errorf("bundled catalogue must use the selected private capsule directory")
		}
	}
	if catalogue != "" {
		if strings.ContainsAny(catalogue, "\x00\r\n") || !filepath.IsAbs(catalogue) || filepath.Clean(catalogue) != catalogue {
			return config, fmt.Errorf("--work-catalogue must be a clean absolute directory path")
		}
		config.Work = &work.Config{Directory: catalogue}
	}
	if devRevision != "" {
		assets, err := web.DevelopmentAssets(devRevision)
		if err != nil {
			return config, err
		}
		config.Assets = assets
		if config.StateDirectory != "" && config.Fixture == "" {
			dir, err := filepath.Abs(config.StateDirectory)
			if err != nil {
				return config, err
			}
			config.Artifacts = &artifacts.Config{
				StateDirectory: filepath.Join(dir, "artifacts"),
				ConfigFile:     filepath.Join(dir, "artifacts.json"),
			}
		}
	}
	if config.Fixture == "" && devRevision == "" {
		log := func(line string) { fmt.Fprintln(errout, "AID:", line) }
		production.CheckStartupPath(log)
		config.TailscalePath = production.CheckStartupTailscale(config.TailscalePath, log)
	}
	if socket != "" {
		listener, err := platform.LaunchdListener(socket, config.Port)
		if err != nil {
			return config, fmt.Errorf("launchd socket activation failed: %w", err)
		}
		config.Listener = listener
	}
	return config, nil
}

// clearHistory removes the retained-history ledger and its temp file. It
// takes only the instance lock, creates nothing, and prints file counts and
// byte sizes, never content. An interrupt at the confirmation cancels ctx and
// removes nothing.
func clearHistory(ctx context.Context, args []string, out, errout io.Writer) error {
	if len(args) == 0 || args[0] != "clear" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("history clear", flag.ContinueOnError)
	flags.SetOutput(errout)
	var directory string
	var yes bool
	flags.StringVar(&directory, "state-dir", "", "private state directory (default: user config directory/ai-dashboard)")
	flags.BoolVar(&yes, "yes", false, "remove without asking for confirmation")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument")
	}
	if !yes && !historyTerminal() {
		return errors.New("history clear needs --yes when standard input is not a terminal")
	}
	if directory == "" {
		var err error
		if directory, err = state.DefaultDirectory(); err != nil {
			return errors.New("private state directory unavailable")
		}
	}
	lock, err := state.LockLedger(directory)
	switch {
	case errors.Is(err, state.ErrStateDirectoryMissing):
		return errors.New("the state directory does not exist; nothing was removed")
	case errors.Is(err, state.ErrInstanceLockMissing):
		return errors.New("the state directory holds no instance.lock, so it is not a dashboard state directory; nothing was removed")
	case errors.Is(err, state.ErrStateDirectoryInUse):
		return errors.New("a dashboard is running on this state directory; stop it first")
	case err != nil:
		return err
	}
	defer lock.Close()
	files, err := lock.Files()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		fmt.Fprintln(out, "Retained history: no files to remove")
		return nil
	}
	if !yes {
		fmt.Fprintf(out, "Remove %s? [y/N] ", historyFiles(files))
		if !historyConfirmed(ctx) {
			fmt.Fprintln(out, "Retained history: nothing removed")
			return nil
		}
	}
	removed, err := lock.Clear()
	if len(removed) > 0 {
		fmt.Fprintln(out, "Retained history: removed", historyFiles(removed))
	}
	return err
}

// historyConfirmed reads one bounded line and reports a y or yes. A cancelled
// ctx is a refusal, whether it comes before the answer or with it; the read it
// interrupts cannot be stopped and ends with the process.
func historyConfirmed(ctx context.Context) bool {
	reader := bufio.NewReader(io.LimitReader(historyInput, historyAnswerLimit))
	answered := make(chan string, 1)
	go func() {
		answer, _ := reader.ReadString('\n')
		answered <- answer
	}()
	select {
	case <-ctx.Done():
		return false
	case answer := <-answered:
		answer = strings.ToLower(strings.TrimSpace(answer))
		return ctx.Err() == nil && (answer == "y" || answer == "yes")
	}
}

// historyFiles describes files by their number and byte sizes alone.
func historyFiles(files []state.LedgerRemoval) string {
	sizes := make([]string, len(files))
	for i, file := range files {
		sizes[i] = fmt.Sprint(file.Bytes)
	}
	noun := "files"
	if len(files) == 1 {
		noun = "file"
	}
	return fmt.Sprintf("%d retained history %s (%s bytes)", len(files), noun, strings.Join(sizes, " and "))
}
