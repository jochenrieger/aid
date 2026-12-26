package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/jochenrieger/aid/internal/production"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/buildinfo"
	"github.com/jochenrieger/aid/internal/catalogueprovider"
	"github.com/jochenrieger/aid/internal/state"
)

func TestServeSelectedV3TopologyIsWiredBeforeStateEffects(t *testing.T) {
	producer := "pr_AAAAAAAAAAAAAAAAAAAAAA"
	stateDir := "/synthetic/state"
	catalogue, _ := catalogueprovider.CatalogueDirectory(stateDir, producer)
	config, err := serveConfig([]string{"--state-dir", stateDir, "--catalogue-mode", "bundled", "--work-catalogue", catalogue, "--workspace-root", "/synthetic/workspace", "--catalogue-producer", producer}, io.Discard)
	if err != nil || config.CatalogueMode != "bundled" || config.CatalogueProducer != producer || config.WorkspaceRoot != "/synthetic/workspace" || config.Work == nil || config.Work.Directory != catalogue {
		t.Fatal("selected config not wired", config, err)
	}
	config, err = serveConfig([]string{"--state-dir", stateDir, "--catalogue-mode", "external", "--work-catalogue", "/synthetic/external", "--catalogue-producer", producer}, io.Discard)
	if err != nil || config.CatalogueMode != "external" || config.CatalogueProducer != producer {
		t.Fatal(config, err)
	}
	// Relative --state-dir is normalized via filepath.Abs before comparing the bundled capsule path.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relState := "relative-state-dir"
	absCatalogue, err := catalogueprovider.CatalogueDirectory(filepath.Join(wd, relState), producer)
	if err != nil {
		t.Fatal(err)
	}
	config, err = serveConfig([]string{"--state-dir", relState, "--catalogue-mode", "bundled", "--work-catalogue", absCatalogue, "--workspace-root", "/synthetic/workspace", "--catalogue-producer", producer}, io.Discard)
	if err != nil || config.Work == nil || config.Work.Directory != absCatalogue {
		t.Fatalf("relative --state-dir was not normalized for bundled capsule check: %+v err=%v", config, err)
	}
	for _, extra := range [][]string{
		{"--catalogue-mode", "none", "--catalogue-producer", producer},
		{"--catalogue-producer", producer},
		{"--workspace-root", ""}, {"--catalogue-producer", ""},
		{"--catalogue-mode", "external", "--work-catalogue", "/synthetic/external", "--catalogue-producer", "pr_invalid"},
		{"--catalogue-mode", "external", "--work-catalogue", "/synthetic/external", "--workspace-root", "/synthetic/workspace"},
		{"--catalogue-mode", "bundled", "--work-catalogue", "/synthetic/wrong", "--workspace-root", "/synthetic/workspace", "--catalogue-producer", producer},
	} {
		if _, err := serveConfig(append([]string{"--state-dir", stateDir}, extra...), io.Discard); err == nil {
			t.Fatal("invalid selected config accepted", extra)
		}
	}
}

func TestVersionAndInvalidCLILeaveStateUntouched(t *testing.T) {
	var out, errout bytes.Buffer
	if err := run(context.Background(), []string{"version"}, &out, &errout); err != nil || out.String() != buildinfo.Read().Label()+"\n" {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "not-created")
	for _, extra := range [][]string{{"--fixture", "unknown"}, {"--port", "65536"}, {"--ddev-path", "/fixture/ddev"}, {"--docker-path", "/fixture/docker"}, {"--launchctl-path", "/fixture/launchctl"}, {"--launchd-label", "synthetic.label"}, {"--bind", "0.0.0.0"}, {"unexpected"}} {
		args := append([]string{"serve", "--state-dir", dir, "--fixture", "healthy"}, extra...)
		if err := run(context.Background(), args, &out, &errout); err == nil {
			t.Fatal("invalid arguments accepted", extra[0])
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("invalid CLI created state")
		}
	}
}

func TestDevelopmentCLIValidationAndStableDefault(t *testing.T) {
	var out, errout bytes.Buffer
	if err := run(context.Background(), []string{"serve", "--help"}, &out, &errout); err == nil {
		t.Fatal("help should return before startup")
	}
	if !strings.Contains(errout.String(), "(default 3140)") {
		t.Fatal("default port is not stable")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "not-created")
	if err := run(context.Background(), []string{"serve", "--fixture", "healthy", "--state-dir", dir, "--dev-reload", "invalid"}, &out, &errout); err == nil {
		t.Fatal("invalid reload identity accepted")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("invalid reload identity touched state")
	}
	config, err := serveConfig([]string{"--dev-reload", strings.Repeat("a", 32), "--state-dir", dir}, io.Discard)
	if err != nil || config.Artifacts == nil || config.Artifacts.ConfigFile != filepath.Join(dir, "artifacts.json") || config.Artifacts.StateDirectory != filepath.Join(dir, "artifacts") {
		t.Fatal("live development preview must keep Artifacts settings and inventory in its own state directory", err)
	}
}

func TestUsageNamesServeHistoryClearAndVersion(t *testing.T) {
	if usage != "usage: dashboard serve [options] | history clear [--state-dir DIR] [--yes] | version" {
		t.Fatal("the usage string changed", usage)
	}
	for _, args := range [][]string{nil, {"unknown"}, {"version", "extra"}, {"history"}, {"history", "prune"}, {"history", "--yes"}} {
		var out, errout bytes.Buffer
		if err := run(context.Background(), args, &out, &errout); err == nil || err.Error() != usage {
			t.Fatal("no usage for", args, err)
		}
		if out.Len() != 0 || errout.Len() != 0 {
			t.Fatal("a refused command printed", args)
		}
	}
}

func TestServeWorkCatalogueFlagTakesACleanAbsoluteDirectory(t *testing.T) {
	var out, errout bytes.Buffer
	if config, err := serveConfig(nil, &errout); err != nil || config.Work != nil {
		t.Fatal("Work is configured without the flag", err)
	}
	if config, err := serveConfig([]string{"--work-catalogue", ""}, &errout); err != nil || config.Work != nil {
		t.Fatal("an empty directory configured Work", err)
	}
	config, err := serveConfig([]string{"--work-catalogue", "/synthetic/catalogue"}, &errout)
	if err != nil || config.Work == nil || config.Work.Directory != "/synthetic/catalogue" || config.Work.Fixture != "" {
		t.Fatal("catalogue directory not taken", err)
	}
	for _, directory := range []string{"relative/catalogue", "./catalogue", "/synthetic/catalogue/", "/synthetic/../catalogue", "/synthetic//catalogue"} {
		if _, err := serveConfig([]string{"--work-catalogue", directory}, &errout); err == nil || err.Error() != "--work-catalogue must be a clean absolute directory path" {
			t.Fatal("unclean catalogue directory accepted", directory, err)
		}
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "not-created")
	if err = run(context.Background(), []string{"serve", "--fixture", "healthy", "--state-dir", dir, "--work-catalogue", "relative"}, &out, &errout); err == nil {
		t.Fatal("invalid catalogue directory reached the application")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("invalid catalogue directory touched state")
	}
}

func TestServeHistoryFlagDefaultsOnAndRejectsOtherValues(t *testing.T) {
	var out, errout bytes.Buffer
	for _, c := range []struct {
		args []string
		want string
	}{{nil, "on"}, {[]string{"--history", "on"}, "on"}, {[]string{"--history", "off"}, "off"}, {[]string{"--history=off"}, "off"}} {
		config, err := serveConfig(c.args, &errout)
		if err != nil || config.History != c.want {
			t.Fatal("history setting", c.args, config.History, err)
		}
	}
	// The application reads an empty value as on, so the CLI refuses it too.
	for _, args := range [][]string{{"--history", "sometimes"}, {"--history", ""}, {"--history", "OFF"}, {"--history=true"}, {"--history"}} {
		if _, err := serveConfig(args, &errout); err == nil {
			t.Fatal("invalid history setting accepted", args)
		}
	}
	errout.Reset()
	if _, err := serveConfig([]string{"--help"}, &errout); !errors.Is(err, flag.ErrHelp) {
		t.Fatal(err)
	}
	if !strings.Contains(errout.String(), "-history string") || !strings.Contains(errout.String(), `(default "on")`) {
		t.Fatal("help does not state the history default")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "not-created")
	err = run(context.Background(), []string{"serve", "--fixture", "healthy", "--state-dir", dir, "--history", "sometimes"}, &out, &errout)
	if err == nil || err.Error() != "--history must be on or off" {
		t.Fatal("invalid history setting reached the application", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("invalid history setting touched state")
	}
}

// historyLabel stands for a private label inside a retained entry.
const historyLabel = "synthetic-private-label"

// historyState names a private state directory that does not exist yet. The
// home of the test is temporary as well, so no test can reach real state.
func historyState(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink checks")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	return filepath.Join(base, "state")
}

// stoppedDashboard leaves the state of a dashboard that ran and stopped.
func stoppedDashboard(t *testing.T, dir string) {
	t.Helper()
	private, err := state.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = private.Close(); err != nil {
		t.Fatal(err)
	}
}

// historyFixture writes a ledger holding a label and a temp entry that is a
// symlink to a file outside the state directory. It returns what `history
// clear` may say about them, the count and the byte sizes, and the link target.
func historyFixture(t *testing.T, dir string) (description, target string) {
	t.Helper()
	content := `{"label":"` + historyLabel + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, state.LedgerName), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(filepath.Dir(dir), "elsewhere")
	if err := os.WriteFile(target, []byte(historyLabel), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, state.LedgerTempName)); err != nil {
		t.Fatal(err)
	}
	link, err := os.Lstat(filepath.Join(dir, state.LedgerTempName))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("2 retained history files (%d and %d bytes)", len(content), link.Size()), target
}

// historyEntries counts the ledger and its temp entry as far as they exist.
func historyEntries(t *testing.T, dir string) int {
	t.Helper()
	count := 0
	for _, name := range []string{state.LedgerName, state.LedgerTempName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			count++
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return count
}

// historyStdin stands in for standard input: a terminal or not, and what it
// would answer.
func historyStdin(t *testing.T, interactive bool, answer string) {
	t.Helper()
	input, check := historyInput, historyTerminal
	t.Cleanup(func() { historyInput, historyTerminal = input, check })
	historyInput, historyTerminal = strings.NewReader(answer), func() bool { return interactive }
}

func historyClear(args ...string) (string, string, error) {
	var out, errout bytes.Buffer
	err := run(context.Background(), append([]string{"history", "clear"}, args...), &out, &errout)
	return out.String(), errout.String(), err
}

func TestHistoryClearRefusesMissingDirectoryAndMissingLock(t *testing.T) {
	dir := historyState(t)
	historyStdin(t, false, "")
	out, errout, err := historyClear("--yes", "--state-dir", dir)
	if err == nil || err.Error() != "the state directory does not exist; nothing was removed" || out != "" || errout != "" {
		t.Fatal("a missing directory", out, errout, err)
	}
	if _, err = os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("history clear created the state directory")
	}

	// A private directory without instance.lock is not a dashboard's state.
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, state.LedgerName), []byte(historyLabel), 0600); err != nil {
		t.Fatal(err)
	}
	out, errout, err = historyClear("--yes", "--state-dir", dir)
	if err == nil || err.Error() != "the state directory holds no instance.lock, so it is not a dashboard state directory; nothing was removed" || out != "" || errout != "" {
		t.Fatal("a missing instance.lock", out, errout, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != state.LedgerName {
		t.Fatal("history clear created or removed something without the lock file")
	}
}

func TestHistoryClearRefusesWhileTheLockIsHeld(t *testing.T) {
	dir := historyState(t)
	running, err := state.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	_, target := historyFixture(t, dir)
	// The lock is asked for before the confirmation: neither --yes nor an
	// answer at a terminal gets past a running dashboard.
	for _, args := range [][]string{{"--yes", "--state-dir", dir}, {"--state-dir", dir}} {
		historyStdin(t, true, "y\n")
		out, errout, err := historyClear(args...)
		if err == nil || err.Error() != "a dashboard is running on this state directory; stop it first" || out != "" || errout != "" {
			t.Fatal("a held lock", args, out, errout, err)
		}
		if historyEntries(t, dir) != 2 {
			t.Fatal("history was removed while the lock was held")
		}
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != historyLabel {
		t.Fatal("the link target was touched")
	}
}

func TestHistoryClearNeedsYesWithoutATerminal(t *testing.T) {
	dir := historyState(t)
	stoppedDashboard(t, dir)
	historyFixture(t, dir)
	historyStdin(t, false, "y\n")
	out, errout, err := historyClear("--state-dir", dir)
	if err == nil || err.Error() != "history clear needs --yes when standard input is not a terminal" || out != "" || errout != "" {
		t.Fatal("no terminal and no --yes", out, errout, err)
	}
	if historyEntries(t, dir) != 2 {
		t.Fatal("history was removed without a confirmation")
	}
}

func TestHistoryClearAsksAtATerminal(t *testing.T) {
	dir := historyState(t)
	stoppedDashboard(t, dir)
	description, target := historyFixture(t, dir)
	question := "Remove " + description + "? [y/N] "
	// Only y or yes removes; the end of input and an overlong line do not.
	for _, answer := range []string{"", "\n", "n\n", "yes please\n", strings.Repeat("y", 2*historyAnswerLimit) + "\n"} {
		historyStdin(t, true, answer)
		out, errout, err := historyClear("--state-dir", dir)
		if err != nil || out != question+"Retained history: nothing removed\n" || errout != "" {
			t.Fatalf("answer %q: %q %q %v", answer, out, errout, err)
		}
		if historyEntries(t, dir) != 2 {
			t.Fatalf("answer %q removed history", answer)
		}
	}
	historyStdin(t, true, " Yes \n")
	out, errout, err := historyClear("--state-dir", dir)
	if err != nil || out != question+"Retained history: removed "+description+"\n" || errout != "" {
		t.Fatal("a confirmed clear", out, errout, err)
	}
	if historyEntries(t, dir) != 0 {
		t.Fatal("a confirmed clear left history")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != historyLabel {
		t.Fatal("removing the symlink touched its target")
	}
	// Nothing to remove needs no question.
	historyStdin(t, true, "")
	if out, errout, err = historyClear("--state-dir", dir); err != nil || out != "Retained history: no files to remove\n" || errout != "" {
		t.Fatal("an empty clear", out, errout, err)
	}
}

// promptWriter collects the output and reports when the confirmation question
// has been written.
type promptWriter struct {
	bytes.Buffer
	asked func()
}

func (w *promptWriter) Write(data []byte) (int, error) {
	n, err := w.Buffer.Write(data)
	if strings.HasSuffix(w.String(), "? [y/N] ") {
		w.asked()
	}
	return n, err
}

func TestHistoryClearTreatsAnInterruptAtTheConfirmationAsARefusal(t *testing.T) {
	dir := historyState(t)
	stoppedDashboard(t, dir)
	description, _ := historyFixture(t, dir)
	// The interrupt arrives while the question waits for an answer that never
	// comes, and together with an answer of y.
	pending, writer := io.Pipe()
	t.Cleanup(func() { writer.Close() })
	for _, c := range []struct {
		name  string
		input io.Reader
	}{{"no answer", pending}, {"an answer of y", strings.NewReader("y\n")}} {
		historyStdin(t, true, "")
		historyInput = c.input
		ctx, interrupt := context.WithCancel(context.Background())
		out := &promptWriter{asked: interrupt}
		var errout bytes.Buffer
		err := run(ctx, []string{"history", "clear", "--state-dir", dir}, out, &errout)
		interrupt()
		if err != nil || out.String() != "Remove "+description+"? [y/N] Retained history: nothing removed\n" || errout.Len() != 0 {
			t.Fatalf("%s: %q %q %v", c.name, out.String(), errout.String(), err)
		}
		if historyEntries(t, dir) != 2 {
			t.Fatalf("%s: an interrupted confirmation removed history", c.name)
		}
	}
	// The lock was released both times: a confirmed clear follows.
	historyStdin(t, true, "y\n")
	out, errout, err := historyClear("--state-dir", dir)
	if err != nil || !strings.HasSuffix(out, "Retained history: removed "+description+"\n") || errout != "" || historyEntries(t, dir) != 0 {
		t.Fatal("a clear after an interrupted one", out, errout, err)
	}
}

func TestHistoryClearWithYesRemovesOnlyTheHistoryEntries(t *testing.T) {
	dir := historyState(t)
	stoppedDashboard(t, dir)
	description, target := historyFixture(t, dir)
	historyStdin(t, false, "")
	if _, _, err := historyClear("--yes", "--state-dir", dir, "extra"); err == nil || err.Error() != "unexpected positional argument" || historyEntries(t, dir) != 2 {
		t.Fatal("a positional argument was accepted", err)
	}
	out, errout, err := historyClear("--yes", "--state-dir", dir)
	if err != nil || out != "Retained history: removed "+description+"\n" || errout != "" {
		t.Fatal("clear with --yes", out, errout, err)
	}
	// Counts and byte sizes only: no label, no path and no file name.
	for _, private := range []string{historyLabel, dir, target, "elsewhere", state.LedgerName} {
		if strings.Contains(out, private) {
			t.Fatal("history clear printed", private)
		}
	}
	if historyEntries(t, dir) != 0 {
		t.Fatal("clear with --yes left history")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != historyLabel {
		t.Fatal("removing the symlink touched its target")
	}
	for _, name := range []string{"instance.lock", "installation.json", "auth.token"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatal("history clear removed", name)
		}
	}
	if out, errout, err = historyClear("--yes", "--state-dir", dir); err != nil || out != "Retained history: no files to remove\n" || errout != "" {
		t.Fatal("a second clear", out, errout, err)
	}
	// The lock was released: a dashboard starts on the cleared directory.
	stoppedDashboard(t, dir)
}

func TestTerminalCheckRefusesFilesPipesAndTheNullDevice(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "input"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if terminal(file) || terminal(reader) {
		t.Fatal("a regular file or a pipe counts as a terminal")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the null device is not comparable here")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if info, err := null.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		t.Fatal("the null device is not a character device", err)
	}
	if terminal(null) {
		t.Fatal("the null device counts as a terminal")
	}
}

func TestCatalogueModesValidateBeforeOpeningState(t *testing.T) {
	for _, c := range []struct {
		args      []string
		directory string
	}{
		{[]string{"--catalogue-mode", "none"}, ""},
		{[]string{"--catalogue-mode", "external", "--work-catalogue", "/synthetic/catalogue"}, "/synthetic/catalogue"},
		{[]string{"--work-catalogue", "/synthetic/legacy"}, "/synthetic/legacy"},
	} {
		config, err := serveConfig(c.args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if c.directory == "" {
			if config.Work != nil {
				t.Fatal("none configured Work")
			}
		} else if config.Work == nil || config.Work.Directory != c.directory {
			t.Fatal("external topology not forwarded")
		}
	}
	base := historyState(t)
	for _, args := range [][]string{
		{"--catalogue-mode", "none", "--work-catalogue", "/synthetic/catalogue"},
		{"--catalogue-mode", "external"}, {"--catalogue-mode", ""},
		{"--catalogue-mode", "bundled", "--work-catalogue", "/synthetic/catalogue"},
		{"--workspace-root", "/synthetic"}, {"--catalogue-mode", "unknown"},
	} {
		directory := filepath.Join(base, "not-created")
		all := append([]string{"serve", "--fixture", "healthy", "--state-dir", directory}, args...)
		if err := run(context.Background(), all, io.Discard, io.Discard); err == nil {
			t.Fatal("invalid topology accepted", args)
		}
		if _, err := os.Lstat(directory); !os.IsNotExist(err) {
			t.Fatal("invalid topology opened state")
		}
	}
}
func TestCapabilitiesArePublicMetadataOnly(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"capabilities"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var c production.Capabilities
	if json.Unmarshal(out.Bytes(), &c) != nil || c.Schema != "aid.capabilities/1" || c.Binary != "dashboard" || strings.Join(c.CatalogueModes, ",") != "none,external,bundled" || !slices.Equal(c.DefinitionVersions, []int{1, 2, 3, 4}) || !c.OptionalTailscale {
		t.Fatal(out.String())
	}
	if err := run(context.Background(), []string{"capabilities", "--state-dir", "/must-not-open"}, io.Discard, io.Discard); err == nil {
		t.Fatal("capability flags accepted")
	}
}

func TestServeSocketNeverFallsBack(t *testing.T) {
	for _, name := range []string{"", "NotAnActivatedSocket"} {
		if _, err := serveConfig([]string{"--launchd-socket", name, "--port", "43140"}, io.Discard); err == nil {
			t.Fatal("accepted unavailable socket", name)
		}
	}
}

func TestServeConfigChecksToolsOnlyForAnActualRun(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the root account is not checked")
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0777); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(open, "tailscale")
	if err := os.WriteFile(tool, []byte("synthetic"), 0755); err != nil {
		t.Fatal(err)
	}
	path := open + ":/usr/bin"
	for name, tc := range map[string]struct {
		args    []string
		checked bool
	}{
		"job":        {nil, true},
		"fixture":    {[]string{"--fixture", "healthy"}, false},
		"dev reload": {[]string{"--dev-reload", strings.Repeat("a", 32)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", path)
			var errout bytes.Buffer
			config, err := serveConfig(append(tc.args, "--tailscale-path", tool), &errout)
			if err != nil {
				t.Fatal(err)
			}
			kept := config.TailscalePath == tool && os.Getenv("PATH") == path && errout.Len() == 0
			scrubbed := config.TailscalePath != tool && os.Getenv("PATH") == "/usr/bin" && strings.Contains(errout.String(), "Tailscale CLI")
			if tc.checked && !scrubbed || !tc.checked && !kept {
				t.Fatalf("path %q, tailscale %q, log %s", os.Getenv("PATH"), config.TailscalePath, errout.String())
			}
		})
	}
}
