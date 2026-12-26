//go:build unix

// Package supervisor runs the AID control CLI in a downstream Unix binary.
package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/control"
	"github.com/jochenrieger/aid/internal/production"
	"github.com/jochenrieger/aid/internal/state"
	"github.com/jochenrieger/aid/internal/work"
)

const usage = `usage: aid-control <command> [--state-dir DIR] [arguments]

  enroll FILE      validate a reviewed enrollment file and install it (starts nothing)
  unenroll ID      remove an enrollment that has no open run
  serve            run the supervisor and follow the confirmed bundled workspace
                   or use --work-catalogue DIR to select a fixed catalogue
  status           print the current control status as JSON
  reconcile ID     clear an unresolved run after proving that nothing of it remains
  shutdown         end the supervisor; --stop-runs stops owned runs first
  hold             take the supervisor lock without creating it; prints held
                   and keeps it until standard input ends, else busy (exit 1)
                   or missing (exit 3)
  version          print the build label
`

// holdInput is what `hold` waits on; a variable so a test can end it.
var holdInput io.Reader = os.Stdin

// Manifest registers a downstream surface declaration at a dedicated root file.
// Filename must match <name>.aid.yml. Decode translates its verified contents
// to aid/v1 YAML. Leave Decode nil for native aid/v1 declarations.
type Manifest struct {
	Filename string
	Decode   func([]byte) ([]byte, error)
}

// Run dispatches all aid-control roles, including its private child process.
// A nil manifest uses the stock provider chain.
func Run(arguments []string, stdout, stderr io.Writer, manifest *Manifest) int {
	if len(arguments) == 1 && arguments[0] == "provenance" {
		if buildinfo.WriteCatalogue(stdout) != nil {
			return 1
		}
		return 0
	}
	if len(arguments) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if arguments[0] == control.AnchorCommand {
		// The supervisor's own helper role. It takes no argument and obeys
		// only the supervisor that started it.
		if len(arguments) != 1 {
			return 2
		}
		return anchor()
	}
	if arguments[0] == "capabilities" {
		if len(arguments) != 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		if production.WriteCapabilities(stdout, "aid-control") != nil {
			return 1
		}
		return 0
	}
	if arguments[0] == "version" {
		if len(arguments) != 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		fmt.Fprintln(stdout, buildinfo.Read().Label())
		return 0
	}
	flags := flag.NewFlagSet(arguments[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	stateDir := flags.String("state-dir", "", "installation state directory (default: the dashboard's)")
	stopRuns := flags.Bool("stop-runs", false, "shutdown: stop owned runs first")
	catalogue := flags.String("work-catalogue", "", "serve: absolute catalogue state directory holding directory.json; empty follows the confirmed bundled workspace")
	reconcileID := ""
	if flags.Parse(arguments[1:]) != nil {
		return 2
	}
	if arguments[0] == "reconcile" && flags.NArg() > 0 {
		reconcileID = flags.Arg(0)
		// The first parse accepts flags before the ID. Resume after the
		// positional ID for operators that put flags after it.
		if flags.Parse(flags.Args()[1:]) != nil {
			return 2
		}
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "aid-control:", err)
		return 1
	}
	if *stateDir == "" {
		directory, err := state.DefaultDirectory()
		if err != nil {
			return fail(err)
		}
		*stateDir = directory
	}
	wantArguments := map[string]int{"enroll": 1, "unenroll": 1}[arguments[0]]
	if (arguments[0] == "reconcile" && reconcileID == "") || flags.NArg() != wantArguments || (*stopRuns && arguments[0] != "shutdown") || (*catalogue != "" && arguments[0] != "serve" && arguments[0] != "reconcile") {
		fmt.Fprint(stderr, usage)
		return 2
	}
	print := func(envelope control.Envelope) {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		encoder.Encode(envelope)
	}
	ctx := context.Background()
	switch arguments[0] {
	case "enroll":
		record, err := control.Enroll(*stateDir, flags.Arg(0), time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "enrolled %s (%s); nothing was started\n", record.ID, record.Manager)
	case "unenroll":
		if err := control.Unenroll(*stateDir, flags.Arg(0)); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "removed", flags.Arg(0))
	case "serve":
		if *catalogue != "" && (!filepath.IsAbs(*catalogue) || filepath.Clean(*catalogue) != *catalogue) {
			return fail(errors.New("--work-catalogue must be a clean absolute directory path"))
		}
		return serve(*stateDir, *catalogue, stderr, manifest)
	case "status":
		envelope := control.NewOperator(*stateDir).View(ctx)
		print(envelope)
		if envelope.Availability != control.AvailabilityOK {
			return 1
		}
	case "reconcile":
		if *catalogue != "" && (!filepath.IsAbs(*catalogue) || filepath.Clean(*catalogue) != *catalogue || strings.ContainsAny(*catalogue, "\x00\r\n")) {
			return fail(errors.New("--work-catalogue must be a clean absolute directory path"))
		}
		var reader interface {
			SourceContext() (string, bool)
			Close()
		}
		if *catalogue == "" {
			config := control.Config{StateDir: *stateDir}
			reader = config.UseWorkspaceSource()
		} else {
			reader = work.New(work.Config{Directory: *catalogue})
		}
		defer reader.Close()
		expected, proved := reader.SourceContext()
		if !proved {
			return fail(errors.New("configured catalogue source cannot be proved; restore the verified control definition's directory identity and retry; receipts were retained"))
		}
		envelope, proof, err := reconcileBound(ctx, *stateDir, expected, reconcileID)
		after, stillProved := reader.SourceContext()
		if err != nil && proof == "" {
			var refused *control.Error
			if !errors.As(err, &refused) || refused.Reason != control.ReasonSourceUnavailable {
				return fail(err)
			}
		}
		if proof != expected || !stillProved || after != expected {
			return fail(errors.New("supervisor source or epoch proof is unavailable; use the current operator and verified control definition, then retry; no unbound reconcile was attempted"))
		}
		if err != nil {
			var refused *control.Error
			if errors.As(err, &refused) && refused.Reason == control.ReasonOwnershipUnknown {
				return fail(errors.New("refused: absence could not be established; nothing was changed"))
			}
			return fail(err)
		}
		print(envelope)
	case "shutdown":
		if _, err := control.NewOperator(*stateDir).Shutdown(ctx, *stopRuns); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "shutdown requested; it is refused while owned runs remain")
	case "hold":
		return hold(*stateDir, stdout, stderr)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	return 0
}

// hold keeps the supervisor's lock while its input stays open, so that an
// operation can change the supervisor's job while no supervisor holds
// ownership (plan 022). It reads, writes and creates nothing else.
func hold(stateDir string, stdout, stderr io.Writer) int {
	lock, err := control.Hold(stateDir)
	switch {
	case errors.Is(err, control.ErrHoldBusy):
		fmt.Fprintln(stdout, "busy")
		return 1
	case errors.Is(err, control.ErrHoldMissing):
		fmt.Fprintln(stdout, "missing")
		return 3
	case err != nil:
		fmt.Fprintln(stderr, "aid-control:", err)
		return 2
	}
	defer lock.Close()
	fmt.Fprintln(stdout, "held")
	io.Copy(io.Discard, holdInput)
	return 0
}

// anchor and serve are variables so that tests can observe a dispatch
// without starting anything.
var (
	anchor         = control.AnchorMain
	serve          = serveSupervisor
	reconcileBound = func(ctx context.Context, stateDir, expected, id string) (control.Envelope, string, error) {
		return control.NewOperator(stateDir).ReconcileBound(ctx, expected, id)
	}
)

func serveSupervisor(stateDir, catalogue string, stderr io.Writer, manifest *Manifest) int {
	log := func(line string) { fmt.Fprintln(stderr, time.Now().UTC().Format(time.RFC3339), line) }
	production.CheckStartupPath(log)
	config, err := control.SystemConfig(stateDir, log)
	if err != nil {
		fmt.Fprintln(stderr, "aid-control:", err)
		return 1
	}
	if manifest != nil {
		if err := config.UseExtensionManifest(manifest.Filename, manifest.Decode); err != nil {
			fmt.Fprintln(stderr, "aid-control:", err)
			return 1
		}
	}
	if catalogue != "" {
		if err = config.UseCatalogue(catalogue); err != nil {
			fmt.Fprintln(stderr, "aid-control:", err)
			return 1
		}
	} else {
		config.UseWorkspaceSource()
	}
	supervisor, err := control.NewSupervisor(config)
	if err != nil {
		fmt.Fprintln(stderr, "aid-control:", err)
		return 1
	}
	// A signal never ends the supervisor while it owns runs: managed
	// servers must not lose their owner by accident.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		for {
			select {
			case <-supervisor.Done():
				return
			case <-signals:
				if err := supervisor.Close(); err != nil {
					log("signal ignored: " + err.Error())
				}
			}
		}
	}()
	log("supervisor serving")
	if err = supervisor.Serve(); err != nil {
		fmt.Fprintln(stderr, "aid-control:", err)
		supervisor.Close()
		return 1
	}
	<-supervisor.Done()
	log("supervisor stopped")
	return 0
}
