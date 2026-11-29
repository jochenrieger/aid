// Package setupguide is the attended `aid setup` guide. Each run starts from
// the current verified evidence, not from a saved step, so stopping at any
// point and running it again resumes where the Mac actually is. It stores
// nothing, never reads or prints the token, and changes the Mac only through
// the explicit Operator after the user confirmed the reviewed effects.
package setupguide

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/prerequisites"
	"github.com/jochenrieger/aid/internal/production"
)

// URL is the production page address.
const URL = "http://127.0.0.1:3140/"

// answerLimit bounds one confirmation line.
const answerLimit = 64

// InstallRequest is the reviewed installation the user confirmed. Bundle is
// the --bundle directory, or empty for the explicit contributor source path.
// Path overrides the calling shell's PATH when a sanitized PATH was confirmed.
// Port overrides the default dashboard port (3140) when non-zero.
type InstallRequest struct {
	Bundle string
	Path   string
	Port   int
}

// Operator performs current-user installation. The guide only calls it after
// an explicit confirmation.
type Operator interface {
	// Available returns nil when Install can run, else the reason it cannot.
	Available() error
	Install(ctx context.Context, request InstallRequest) error
}

// RepairOperator removes incomplete LaunchAgent definitions before a fresh
// installation when a partial installation is detected.
type RepairOperator interface {
	Remove(ctx context.Context) error
}

// RepairInstaller atomically preflights replacement installation before
// removing an incomplete LaunchAgent definition and restores the captured
// definition if activation fails.
type RepairInstaller interface {
	RepairInstall(ctx context.Context, request InstallRequest) error
}

// SetupOperator observes actual staged state on each attempt. The guide never
// reads credentials; ApplySetup owns the authenticated readiness exchange.
type SetupOperator interface {
	ObserveSetup(context.Context) (production.SetupChoice, error)
	ApplySetup(context.Context, uint64) error
}

var ErrOperatorUnavailable = errors.New("native installation is not available in this build")

type unavailable struct{}

// Unavailable is the fallback when no native operator is attached.
func Unavailable() Operator { return unavailable{} }

func (unavailable) Available() error { return ErrOperatorUnavailable }

func (unavailable) Install(context.Context, InstallRequest) error { return ErrOperatorUnavailable }

// Guide holds its injected dependencies. Opener is nil when no browser can be
// opened; NoOpen suppresses it. CheckPath optionally pre-checks the calling
// shell's PATH against declaredPath rules before invoking installation.
type Guide struct {
	Host               prerequisites.Host
	Operator           Operator
	Opener             func(ctx context.Context, url string) error
	Bootstrap          func(ctx context.Context, port int) (string, error)
	Workspace          string
	Verbose            bool
	ConfigureWorkspace func(context.Context, string) error
	CheckPath          func(rawPath string) production.PathInspection
	Input              io.Reader
	Interactive        bool
	Yes                bool
	Apply              bool
	Out                io.Writer
	Bundle             string
	Port               int
	NoOpen             bool
	answers            *bufio.Reader
}

func (g Guide) effectivePort() int {
	if g.Port > 0 {
		return g.Port
	}
	return production.Port
}

func (g Guide) pageURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/", g.effectivePort())
}

// Stopped is a deliberate end before setup is complete. Its message names what
// changed (nothing, unless it says otherwise) and the next action.
type Stopped struct{ Message string }

func (s *Stopped) Error() string { return s.Message }

func stop(format string, args ...any) error {
	return &Stopped{Message: prerequisites.HumanText(fmt.Sprintf(format, args...))}
}

// Run walks the stages: check this Mac, install, log in, then hand over to the
// page. A nil result means every stage this build offers is complete.
func (g Guide) Run(ctx context.Context) error {
	if g.Apply && (g.Yes || !g.Interactive) {
		return stop("--apply requires interactive confirmation of the exact revision. Run aid setup --apply in Terminal.")
	}
	g.answers = bufio.NewReader(g.Input)
	fmt.Fprintln(g.Out, "AID setup. Step 1 of 3: check this Mac (read-only).")
	report := prerequisites.Run(ctx, g.Host, nil)
	prerequisites.WriteText(g.Out, report)
	installation, err := prerequisites.Inspect(g.Host)
	if err != nil {
		return stop("this Mac cannot run AID: %v. Nothing was changed.", err)
	}
	_, canRepairRemove := g.Operator.(RepairOperator)
	_, canRepairInstall := g.Operator.(RepairInstaller)
	canRepair := canRepairRemove || canRepairInstall
	if blocked := blockers(report, installation, canRepair); blocked != "" {
		return stop("setup stops at the checks: %s. Nothing was changed; follow the Next lines above, then run aid setup again.", blocked)
	}
	fmt.Fprintln(g.Out, "\nOptional capabilities that need setup do not block core Services; they can be completed later.")

	fmt.Fprintln(g.Out, "\nStep 2 of 3: install AID for this account.")
	installedNow := !installation.Installed()
	if !installedNow {
		fmt.Fprintln(g.Out, "Already installed: both LaunchAgents definitions are present. Whether the jobs run is not checked here.")
	} else {
		installation, err = g.install(ctx, installation)
		if err != nil {
			return err
		}
	}

	if g.Workspace != "" {
		if g.ConfigureWorkspace == nil {
			return stop("AID is installed. Workspace setup is unavailable. Retry with aid workspace add <dir>.")
		}
		if err := g.ConfigureWorkspace(ctx, g.Workspace); err != nil {
			return stop("AID is installed. Workspace setup failed: %v. Retry with aid workspace add <dir>.", err)
		}
	}
	fmt.Fprintln(g.Out, "\nStep 3 of 3: open AID and log in.")
	opened := g.login(ctx, installation, installedNow)
	if g.Apply {
		return g.apply(ctx)
	}
	switch {
	case g.Workspace != "" && opened:
		fmt.Fprintln(g.Out, "Work is configured and ready in the browser. Services and Artifacts are optional. You can close this terminal.")
	case g.Workspace != "":
		fmt.Fprintln(g.Out, "Work is configured. Services and Artifacts are optional. You can close this terminal.")
	case installedNow && opened:
		fmt.Fprintln(g.Out, "AID opened the Setup walkthrough in Work. Choose your project folder there.")
	default:
		fmt.Fprintln(g.Out, "Open Work and choose Setup walkthrough to add or manage project folders.")
	}
	return nil
}

func (g Guide) apply(ctx context.Context) error {
	op, ok := g.Operator.(SetupOperator)
	if !ok {
		fmt.Fprintln(g.Out, "This operator has no attached catalogue setup support; run the current aid setup --apply to continue.")
		return nil
	}
	fmt.Fprintln(g.Out, "\nCatalogue setup: keep this terminal open.")
	fmt.Fprintln(g.Out, "In Work settings, choose your workspace folder and pick a bundled catalogue, an external catalogue or none, then confirm the revision here.")
	fmt.Fprintln(g.Out, "After reloading and logging in, you can select projects and optionally review shared metadata in Work settings.")
	fmt.Fprintln(g.Out, "Metadata has its own confirmation; external catalogues offer a patch for their owner.")
	fmt.Fprintln(g.Out, "Saving shared metadata is separate from requesting a catalogue refresh.")
	for {
		continueSetup, err := g.confirm(ctx, "Read your saved catalogue choice now? [y/N] ")
		if err != nil {
			return err
		}
		if !continueSetup {
			return stop("catalogue setup declined. No further changes; earlier confirmed installation or apply operations remain. Run aid setup --apply again to resume.")
		}
		choice, err := op.ObserveSetup(ctx)
		if err != nil {
			fmt.Fprintln(g.Out, "No saved catalogue choice could be read:", prerequisites.HumanText(err.Error()))
			fmt.Fprintln(g.Out, "Choose and save a catalogue in Work settings first, or run aid service status if a previous apply only partially finished. Retrying reads the current state.")
			continue
		}
		fmt.Fprintf(g.Out, "Setup revision %d: catalogue mode %s.\n", choice.Revision, prerequisites.HumanText(choice.Mode))
		if choice.Producer != "" {
			fmt.Fprintln(g.Out, "Producer:", prerequisites.HumanText(choice.Producer))
		}
		if choice.WorkspaceRoot != "" {
			fmt.Fprintln(g.Out, "Registered workspace root:", prerequisites.HumanText(choice.WorkspaceRoot))
		}
		if choice.Catalogue != "" {
			fmt.Fprintln(g.Out, "Catalogue directory:", prerequisites.HumanText(choice.Catalogue))
		}
		fmt.Fprintln(g.Out, "Applying updates both AID job definitions and restarts AID while keeping your PATH and Tailscale settings.")
		fmt.Fprintln(g.Out, "Bundled mode prepares its private catalogue folder and starts the built-in catalogue worker; external and none start no worker, and none creates no catalogue folder.")
		fmt.Fprintln(g.Out, "Running project servers are not restarted, though open project runs or a busy catalogue worker can block the update.")
		fmt.Fprintln(g.Out, "The two jobs update one at a time; if only one job updates, each keeps its current setting until you recover and retry.")
		confirmed, err := g.confirm(ctx, fmt.Sprintf("Apply exactly setup revision %d now? [y/N] ", choice.Revision))
		if err != nil {
			return err
		}
		if !confirmed {
			return stop("apply declined. No further changes; earlier confirmed operations remain. Run aid setup --apply again to resume.")
		}
		if err := op.ApplySetup(ctx, choice.Revision); err != nil {
			fmt.Fprintln(g.Out, "Apply did not complete:", prerequisites.HumanText(err.Error()))
			fmt.Fprintln(g.Out, "Run aid service status to inspect both jobs. Work actions stay unavailable while the two jobs use different catalogues.")
			fmt.Fprintln(g.Out, "To clear an unresolved run, use aid-control reconcile ID --state-dir STATE [--work-catalogue DIR] with DIR from the control job definition. Do not delete receipt or lock files by hand. Retrying rereads and confirms the current revision.")
			continue
		}
		fmt.Fprintln(g.Out, "Both AID jobs are now running with your confirmed catalogue choice.")
		fmt.Fprintf(g.Out, "Reload %s (or run `aid open`), then verify the active catalogue in Work settings. If the first catalogue refresh reports an error, the worker is still active and Work settings will show the details.\n", g.pageURL())
		verified, err := g.confirm(ctx, "Have you reloaded, logged in and verified the active catalogue? [y/N] ")
		if err != nil {
			return err
		}
		if !verified {
			return stop("browser verification remains pending. The confirmed apply remains; reload and log in, then run aid setup --apply again if recovery is needed.")
		}
		return nil
	}
}

// blockers names core checks that installation cannot resolve. A missing state
// directory, a first installation, or a repairable partial installation is what
// installation itself resolves.
func blockers(report prerequisites.Report, installation prerequisites.Installation, canRepair bool) string {
	partialRepairable := canRepair && !installation.Installed() && !installation.Clean() &&
		(installation.Dashboard == prerequisites.Present || installation.Dashboard == prerequisites.Absent) &&
		(installation.Control == prerequisites.Present || installation.Control == prerequisites.Absent)
	var names []string
	for _, check := range report.Blocking() {
		if check.ID == "core.installation" && (installation.Clean() || partialRepairable) {
			continue
		}
		if check.ID == "core.state" && installation.State == prerequisites.Absent {
			continue
		}
		names = append(names, check.ID)
	}
	return strings.Join(names, ", ")
}

func (g Guide) install(ctx context.Context, installation prerequisites.Installation) (prerequisites.Installation, error) {
	if err := g.Operator.Available(); err != nil {
		return prerequisites.Installation{}, stop("AID is not installed, and %v. Nothing was changed. Use a trusted prebuilt bundle's bin/aid setup --bundle /absolute/bundle (README, Prerequisites and setup checks).", err)
	}
	partial := !installation.Clean()
	repairInstaller, hasRepairInstaller := g.Operator.(RepairInstaller)
	repairOp, hasRepairOp := g.Operator.(RepairOperator)
	if partial && !hasRepairInstaller && !hasRepairOp {
		return prerequisites.Installation{}, stop("a partial AID installation was found and cannot be repaired automatically; run `aid service remove` first.")
	}
	paths := installation.Paths
	fmt.Fprintf(g.Out, `Installing changes this account only:
  - two LaunchAgents start at login: %s serves %s, %s supervises explicit project Start and Stop
  - settings, names and the token stay in %s (created as 0700 if missing)
  - immutable releases, retained native operator and logs go to %s
  - a user aid link points to the retained operator if its entry is unoccupied or already owned by AID
Details: definitions in %s; no root, no global PATH change, no project command or dependency installation.
Work starts unconfigured. The operator validates this terminal's PATH for both jobs.
`, prerequisites.DashboardLabel, g.pageURL(), prerequisites.ControlLabel, prerequisites.HumanText(paths.State), prerequisites.HumanText(paths.Runtime), prerequisites.HumanText(paths.Agents))
	if g.Bundle != "" {
		fmt.Fprintf(g.Out, "Source: the bundle in %s, verified by the operator before any change.\n", prerequisites.HumanText(g.Bundle))
	}
	rawPath := g.Host.Getenv("PATH")
	declaredPath := rawPath
	selectedPath := ""
	sanitize := false
	if g.CheckPath != nil {
		inspection := g.CheckPath(rawPath)
		if n := len(inspection.Skipped); n > 0 && !g.Verbose {
			noun := "entries"
			if n == 1 {
				noun = "entry"
			}
			fmt.Fprintf(g.Out, "Skipped %d missing or empty PATH %s (pass --verbose to list them).\n", n, noun)
		} else if n > 0 {
			fmt.Fprintln(g.Out, "Skipping missing or empty PATH entries:")
			for _, skipped := range inspection.Skipped {
				entry := skipped.Entry
				if entry == "" {
					entry = "(empty)"
				}
				fmt.Fprintf(g.Out, "  - %s: %s\n", prerequisites.HumanText(entry), prerequisites.HumanText(skipped.Reason))
			}
		}
		if len(inspection.Issues) > 0 || inspection.Overflow || inspection.Sanitized == "" {
			fmt.Fprintln(g.Out, "Some entries in this terminal's PATH cannot be passed to the AID background jobs:")
			for _, issue := range inspection.Issues {
				entry := issue.Entry
				if entry == "" {
					entry = "(empty)"
				}
				fmt.Fprintf(g.Out, "  - %s: %s\n", prerequisites.HumanText(entry), prerequisites.HumanText(issue.Reason))
			}
			if inspection.Sanitized == "" {
				return prerequisites.Installation{}, stop("no usable PATH entries remain after removing unsafe or missing entries. Nothing was changed; run aid setup with a clean PATH (for example PATH=/usr/bin:/bin:/usr/sbin:/sbin).")
			}
			if inspection.Overflow {
				return prerequisites.Installation{}, stop("even after removing unsafe entries, PATH exceeds 64 entries or 4096 bytes. Nothing was changed; shorten PATH and run aid setup again.")
			}
			fmt.Fprintln(g.Out, "Safe sanitized PATH:", prerequisites.HumanText(inspection.Sanitized))
			sanitize = true
			declaredPath = inspection.Sanitized
			selectedPath = inspection.Sanitized
		} else if len(inspection.Skipped) > 0 {
			declaredPath = inspection.Sanitized
			selectedPath = inspection.Sanitized
		}
	}
	if g.Verbose {
		fmt.Fprintln(g.Out, "Declared PATH:", prerequisites.HumanText(declaredPath))
	}
	if partial {
		fmt.Fprintln(g.Out, "A partial AID installation was detected (one LaunchAgent definition is missing).")
		fmt.Fprintln(g.Out, "Replacing the incomplete LaunchAgent definition retains private state and installs both jobs cleanly.")
	}
	prompt := "Install AID now?"
	switch {
	case sanitize && partial:
		prompt = "Use this sanitized PATH, replace the incomplete LaunchAgent definition, and install AID now?"
	case sanitize:
		prompt = "Use this sanitized PATH and install AID now?"
	case partial:
		prompt = "Replace the incomplete LaunchAgent definition and install AID now?"
	}
	confirmed, err := g.confirm(ctx, prompt+" [y/N] ")
	if err != nil {
		return prerequisites.Installation{}, err
	}
	if !confirmed {
		return prerequisites.Installation{}, stop("installation declined. Nothing was changed; run aid setup again to continue.")
	}
	if partial {
		req := InstallRequest{Bundle: g.Bundle, Path: selectedPath, Port: g.Port}
		if hasRepairInstaller {
			if err := repairInstaller.RepairInstall(ctx, req); err != nil {
				return prerequisites.Installation{}, stop("installation failed: %v. The operator's message above says what changed; run aid doctor to see the current state.", err)
			}
		} else {
			if err := repairOp.Remove(ctx); err != nil {
				return prerequisites.Installation{}, stop("partial installation cleanup failed: %v. Run `aid service status` to inspect.", err)
			}
			refreshed, err := prerequisites.Inspect(g.Host)
			if err != nil || !refreshed.Clean() {
				return prerequisites.Installation{}, stop("partial installation definitions still remain after removal. Run `aid doctor` to inspect.")
			}
			if err := g.Operator.Install(ctx, req); err != nil {
				return prerequisites.Installation{}, stop("installation failed: %v. The operator's message above says what changed; run aid doctor to see the current state.", err)
			}
		}
	} else {
		if err := g.Operator.Install(ctx, InstallRequest{Bundle: g.Bundle, Path: selectedPath, Port: g.Port}); err != nil {
			return prerequisites.Installation{}, stop("installation failed: %v. The operator's message above says what changed; run aid doctor to see the current state.", err)
		}
	}
	after, err := prerequisites.Inspect(g.Host)
	if err != nil || !after.Installed() {
		return prerequisites.Installation{}, stop("the operator finished, but both definitions are not present. Run aid doctor to see the current state.")
	}
	if after.State != prerequisites.Present || (after.Token != prerequisites.Absent && after.Token != prerequisites.Present) {
		return prerequisites.Installation{}, stop("the operator finished, but private state or token metadata is unsafe or unreadable. Run aid doctor to see the current state.")
	}
	fmt.Fprintln(g.Out, "Installed: both definitions are present.")
	return after, nil
}

// login names the page and the token file, and opens the browser via a one-time
// loopback bootstrap URL when available. The permanent token is never printed.
func (g Guide) login(ctx context.Context, installation prerequisites.Installation, installedNow bool) bool {
	pageURL := g.pageURL()
	fmt.Fprintln(g.Out, "Page:", pageURL)
	if installation.Token == prerequisites.Present {
		fmt.Fprintln(g.Out, "Token file:", prerequisites.HumanText(installation.Paths.Token))
	} else {
		fmt.Fprintln(g.Out, "Token file (created at the dashboard's first start):", prerequisites.HumanText(installation.Paths.Token))
	}
	if g.NoOpen {
		fmt.Fprintln(g.Out, "Run `aid open` when you are ready to sign in.")
		return false
	}
	openTarget := pageURL
	bootstrapped := false
	if g.Bootstrap != nil {
		bootstrapURL, err := g.Bootstrap(ctx, g.effectivePort())
		if err != nil || bootstrapURL == "" {
			reason := "listener verification failed"
			if err != nil {
				reason = prerequisites.HumanText(err.Error())
			}
			fmt.Fprintf(g.Out, "Automatic sign-in could not verify the dashboard listener (%s). Not opening the browser; inspect `aid service status` before entering your token.\n", reason)
			return false
		}
		openTarget = bootstrapURL
		bootstrapped = true
	}
	if installedNow && g.Workspace == "" {
		if bootstrapped {
			if strings.Contains(openTarget, "?") {
				openTarget += "&walkthrough=1"
			} else {
				openTarget += "?walkthrough=1"
			}
		} else {
			openTarget += "#walkthrough"
		}
	}
	if bootstrapped {
		fmt.Fprintln(g.Out, "Opening AID with a one-time local sign-in link (or run `aid open` anytime).")
	} else {
		fmt.Fprintln(g.Out, "Run `aid open` to sign in automatically, or paste the token from the token file into the login field. AID never prints the permanent token.")
	}
	switch {
	case g.Opener == nil:
		fmt.Fprintln(g.Out, "Open the page in your browser.")
	case g.Opener(ctx, openTarget) != nil:
		fmt.Fprintln(g.Out, "The browser could not be opened; run `aid open` to sign in.")
	default:
		return true
	}
	return false
}

// confirm reads one bounded line; only y or yes agrees. End of input, an
// over-long line, a cancelled ctx and a non-terminal input stop the guide,
// unless Yes is set for non-interactive operation.
func (g Guide) confirm(ctx context.Context, question string) (bool, error) {
	if g.Yes {
		if ctx.Err() != nil {
			return false, stop("interrupted. No further changes; earlier confirmed operations remain.")
		}
		fmt.Fprintf(g.Out, "%sy (--yes)\n", question)
		return true, nil
	}
	if !g.Interactive {
		return false, stop("aid setup is attended and standard input is not a terminal, so it cannot ask before installing. Nothing was changed; run it in Terminal, pass --yes for non-interactive setup, or run aid doctor for the checks only.")
	}
	if ctx.Err() != nil {
		return false, stop("interrupted. No further changes; earlier confirmed operations remain.")
	}
	fmt.Fprint(g.Out, question)
	reader := g.answers
	if reader == nil {
		reader = bufio.NewReader(g.Input)
	}
	prefix := ""
	if file, ok := g.Input.(*os.File); ok {
		line, handled, err := readLineFromFile(ctx, file, reader)
		if handled {
			return g.finishConfirm(ctx, line, err)
		}
		prefix = line
	}
	type answer struct {
		line string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		line, err := readBoundedLine(reader, prefix)
		answered <- answer{line, err}
	}()
	select {
	case <-ctx.Done():
		unblockReader(ctx, g.Input, answered)
		fmt.Fprintln(g.Out)
		return false, stop("interrupted. No further changes; earlier confirmed operations remain.")
	case got := <-answered:
		return g.finishConfirm(ctx, got.line, got.err)
	}
}

func (g Guide) finishConfirm(ctx context.Context, line string, err error) (bool, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintln(g.Out)
		return false, stop("interrupted. No further changes; earlier confirmed operations remain.")
	}
	if err != nil {
		fmt.Fprintln(g.Out)
		if len(line) >= answerLimit {
			return false, stop("the answer was too long. No further changes; earlier confirmed operations remain.")
		}
		return false, stop("input ended without an answer. No further changes; earlier confirmed operations remain.")
	}
	reply := strings.ToLower(strings.TrimSpace(line))
	return ctx.Err() == nil && (reply == "y" || reply == "yes"), nil
}

func readBoundedLine(reader *bufio.Reader, prefix string) (string, error) {
	var line strings.Builder
	line.WriteString(prefix)
	for line.Len() < answerLimit {
		b, err := reader.ReadByte()
		if err != nil {
			return line.String(), err
		}
		line.WriteByte(b)
		if b == '\n' {
			return line.String(), nil
		}
	}
	return line.String(), errors.New("answer too long")
}

func readLineFromFile(ctx context.Context, file *os.File, reader *bufio.Reader) (string, bool, error) {
	var line strings.Builder
	for line.Len() < answerLimit {
		if reader.Buffered() == 0 {
			handled, err := waitFileReadable(ctx, file)
			if !handled {
				return line.String(), false, nil
			}
			if err != nil {
				return line.String(), true, err
			}
		}
		b, err := reader.ReadByte()
		if err != nil {
			return line.String(), true, err
		}
		line.WriteByte(b)
		if b == '\n' {
			return line.String(), true, nil
		}
	}
	return line.String(), true, errors.New("answer too long")
}

func unblockReader[T any](ctx context.Context, input io.Reader, answered <-chan T) {
	if deadline, ok := input.(interface{ SetReadDeadline(time.Time) error }); ok {
		if deadline.SetReadDeadline(time.Now()) == nil {
			<-answered
			return
		}
	}
	if pr, ok := input.(*io.PipeReader); ok {
		_ = pr.CloseWithError(ctx.Err())
		<-answered
	}
}
