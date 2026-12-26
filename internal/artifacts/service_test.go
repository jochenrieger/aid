package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/artifactscan"
	"github.com/jochenrieger/aid/internal/toolavailability"
)

func syntheticDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fullInventory(t *testing.T) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(fixtureInventory("healthy")))
	d.UseNumber()
	var inv object
	if d.Decode(&inv) != nil {
		t.Fatal("fixture JSON invalid")
	}
	for _, value := range inv["bundles"].([]any) {
		b := value.(map[string]any)
		members := b["members"].([]any)
		// Restore the collector's full on-disk member shape. Fixtures use the
		// compact HTTP shape, which omits private filesystem identifiers.
		for i, value := range members {
			m := value.(map[string]any)
			m["path"], m["dev"], m["ino"], m["mtime_ns"] = b["path"].(string)+"/"+m["relative_path"].(string), json.Number("1"), json.Number(fmt.Sprint(i+1)), json.Number("1791363600000000000")
		}
		for len(members) < 26 {
			members = append(members, members[0])
		}
		b["members"] = members
	}
	data, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeInventory(t *testing.T, dir string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "inventory.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func syntheticConfig(t *testing.T) Config {
	t.Helper()
	dir := syntheticDirectory(t)
	tool := filepath.Join(dir, "agent-artifacts")
	for _, file := range []string{"agent-artifacts", "roots.json"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("synthetic test placeholder"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	metadata := toolavailability.Metadata{
		Stat: func(path string) (fs.FileMode, error) {
			if path == "/synthetic/tools/git" {
				return 0755, nil
			}
			return 0, fs.ErrNotExist
		},
		Lstat:    func(string) (fs.FileMode, error) { return 0, fs.ErrNotExist },
		Readlink: func(string) (string, error) { return "", fs.ErrNotExist },
	}
	return Config{StateDirectory: dir, ConfigFile: filepath.Join(dir, "roots.json"), Tool: tool,
		lookup:   func(name string) (string, error) { return "/synthetic/tools/" + name, nil },
		metadata: metadata, environment: []string{"PATH=/synthetic/tools"}}
}

func TestInventoryMetadataCompactAndAtomicReplacement(t *testing.T) {
	dir := syntheticDirectory(t)
	data := fullInventory(t)
	writeInventory(t, dir, data)
	s := New(Config{StateDirectory: dir, ConfigFile: filepath.Join(dir, "absent"), Tool: "/synthetic/absent/tool"})
	defer s.Close()
	view := s.View()
	if view.Status != "ok" || view.Reason != nil || view.CanScan {
		t.Fatal("saved inventory unavailable")
	}
	var inv object
	if json.Unmarshal(view.Inventory, &inv) != nil {
		t.Fatal("compact response invalid")
	}
	b := inv["bundles"].([]any)[1].(map[string]any)
	if len(b["members"].([]any)) != 20 || b["members_total"] != float64(26) || b["complete"] != false || b["assessment"].(map[string]any)["stale"] != true || b["decision"].(map[string]any)["stale"] != true {
		t.Fatal("metadata or stale review evidence lost")
	}
	for _, value := range b["members"].([]any) {
		member := value.(map[string]any)
		if len(member) != 3 || member["relative_path"] == nil || member["type"] == nil || member["size"] == nil {
			t.Fatal("member projection includes private metadata or omits UI metadata")
		}
	}
	if bytes.Equal(data, view.Inventory) || !bytes.Equal(s.View().Inventory, view.Inventory) {
		t.Fatal("compaction or cache unstable")
	}
	// Callers receive a detached response and cannot mutate the cached bytes.
	view.Inventory[0] = '!'
	if s.View().Inventory[0] != '{' {
		t.Fatal("cached inventory mutable through response")
	}
	name := filepath.Join(dir, "inventory.json")
	old, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	replacement := bytes.Replace(data, []byte("screenshot-round"), []byte("replacement-name"), -1)
	temp := filepath.Join(dir, "replacement.json")
	if err = os.WriteFile(temp, replacement, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(temp, old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(temp, name); err != nil {
		t.Fatal(err)
	}
	if next := s.View(); next.Status != "ok" || !bytes.Contains(next.Inventory, []byte("replacement-name")) {
		t.Fatal("external atomic replacement was not detected")
	}
}

func TestInventorySafetyStatesAndRecovery(t *testing.T) {
	for _, name := range []string{"missing", "malformed", "public-file", "public-directory", "symlink-file", "symlink-ancestor", "oversize"} {
		t.Run(name, func(t *testing.T) {
			dir := syntheticDirectory(t)
			writeInventory(t, dir, fullInventory(t))
			stateDir := dir
			inventory := filepath.Join(dir, "inventory.json")
			want := "inventory-unsafe"
			switch name {
			case "missing":
				os.Remove(inventory)
				want = "inventory-missing"
			case "malformed":
				writeInventory(t, dir, []byte(`{"schema":"unsupported"}`))
				want = "inventory-invalid"
			case "public-file":
				os.Chmod(inventory, 0644)
			case "public-directory":
				os.Chmod(dir, 0755)
			case "symlink-file":
				target := filepath.Join(dir, "private-target")
				os.Rename(inventory, target)
				if err := os.Symlink(target, inventory); err != nil {
					t.Fatal(err)
				}
			case "symlink-ancestor":
				parent := syntheticDirectory(t)
				link := filepath.Join(parent, "alias")
				if err := os.Symlink(dir, link); err != nil {
					t.Fatal(err)
				}
				stateDir = link
			case "oversize":
				file, err := os.OpenFile(inventory, os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err = file.Truncate(FileLimit + 1); err != nil {
					t.Fatal(err)
				}
				file.Close()
				want = "inventory-size-limit"
			}
			s := New(Config{StateDirectory: stateDir, ConfigFile: filepath.Join(dir, "absent"), Tool: "/synthetic/absent/tool"})
			defer s.Close()
			v := s.View()
			if v.Reason == nil || *v.Reason != want || v.Inventory != nil || (name != "missing" && v.Status != "unavailable") {
				t.Fatalf("%s: %+v", name, v)
			}
			// No loader creates, repairs or removes the caller's state.
			if name == "missing" {
				if _, err := os.Lstat(inventory); !os.IsNotExist(err) {
					t.Fatal("missing inventory created")
				}
			}
			if name == "malformed" {
				temp := filepath.Join(dir, "replacement.json")
				if err := os.WriteFile(temp, fullInventory(t), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(temp, inventory); err != nil {
					t.Fatal(err)
				}
				if s.View().Status != "ok" {
					t.Fatal("valid external repair not detected")
				}
			}
		})
	}
}

func TestCompactRejectsMalformedMetadataAndDropsUnknownContents(t *testing.T) {
	data := fullInventory(t)
	for _, change := range []func(object){
		func(v object) { v["bundles"] = "invalid" },
		func(v object) {
			bundles := v["bundles"].([]any)
			bundles[1].(map[string]any)["id"] = bundles[0].(map[string]any)["id"]
		},
		func(v object) { v["bundles"].([]any)[0].(map[string]any)["files"] = -1 },
		func(v object) { v["bundles"].([]any)[0].(map[string]any)["files"] = 0 },
		func(v object) { v["bundles"].([]any)[0].(map[string]any)["protected"] = "false" },
		func(v object) {
			v["bundles"].([]any)[0].(map[string]any)["members"].([]any)[25].(map[string]any)["size"] = "invalid"
		},
		func(v object) {
			v["bundles"].([]any)[1].(map[string]any)["assessment"].(map[string]any)["stale"] = "false"
		},
	} {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		var inv object
		d.Decode(&inv)
		change(inv)
		bad, _ := json.Marshal(inv)
		if _, err := compact(bad); err == nil {
			t.Fatal("malformed metadata accepted")
		}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var inv object
	d.Decode(&inv)
	inv["raw_html"] = "forbidden-contents"
	inv["bundles"].([]any)[0].(map[string]any)["file_contents"] = "forbidden-contents"
	inv["bundles"].([]any)[0].(map[string]any)["members"].([]any)[0].(map[string]any)["content"] = "forbidden-contents"
	extra, _ := json.Marshal(inv)
	out, err := compact(extra)
	if err != nil || bytes.Contains(out, []byte("forbidden-contents")) {
		t.Fatal("unrecognized contents served", err)
	}
	if _, err := compact(append(data, []byte(` {}`)...)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
	// This is valid JSON syntax with an invalid UTF-8 byte inside a string.
	// encoding/json replaces that byte unless the raw encoding is checked.
	invalidUTF8 := bytes.Replace(data, []byte("screenshot-round"), []byte{'s', 0xff, 'n'}, 1)
	if !json.Valid(invalidUTF8) {
		t.Fatal("UTF-8 boundary fixture is not otherwise valid JSON")
	}
	if _, err := compact(invalidUTF8); err == nil {
		t.Fatal("invalid UTF8 accepted")
	}
}

func TestScanAsyncOneAtATimeAndCloseCancels(t *testing.T) {
	config := syntheticConfig(t)
	writeInventory(t, config.StateDirectory, fullInventory(t))
	var calls atomic.Int32
	entered := make(chan struct{})
	exited := make(chan struct{})
	config.run = func(ctx context.Context, tool string, args []string) error {
		calls.Add(1)
		if tool != config.Tool || !reflect.DeepEqual(args, []string{"--config", config.ConfigFile, "--state-dir", config.StateDirectory, "scan"}) {
			t.Error("fixed scanner arguments changed")
		}
		close(entered)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}
	s := New(config)
	if s.View().Scan.State != "idle" || calls.Load() != 0 {
		t.Fatal("GET invoked scan")
	}
	view, err := s.StartScan()
	if err != nil || view.Scan.State != "running" || view.Scan.StartedAt == nil || view.Scan.FinishedAt != nil {
		t.Fatal("scan did not start asynchronously", err)
	}
	<-entered
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			_, err := s.StartScan()
			if !errors.Is(err, ErrRunning) {
				t.Error("concurrent scan accepted")
			}
			if s.View().Status != "ok" {
				t.Error("running scan interrupted inventory read")
			}
		})
	}
	wg.Wait()
	s.Close()
	<-exited
	if calls.Load() != 1 || s.View().CanScan || s.View().Scan.Error == nil || *s.View().Scan.Error != "scan-cancelled" {
		t.Fatal("scan lifecycle did not cancel and wait")
	}
	if _, err := s.StartScan(); !errors.Is(err, ErrUnavailable) {
		t.Fatal("closed service accepted scan")
	}
}

func TestScanFailureTimeoutAndRetry(t *testing.T) {
	for _, timedOut := range []bool{false, true} {
		config := syntheticConfig(t)
		config.timeout = 5 * time.Millisecond
		config.run = func(ctx context.Context, _ string, _ []string) error {
			if timedOut {
				<-ctx.Done()
			}
			return errors.New("synthetic private raw stderr never served")
		}
		s := New(config)
		defer s.Close()
		for range 2 {
			if _, err := s.StartScan(); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			done := s.done
			s.mu.Unlock()
			<-done
			v := s.View()
			want := "scan-failed"
			if timedOut {
				want = "scan-timeout"
			}
			if v.Scan.State != "failed" || v.Scan.Error == nil || *v.Scan.Error != want || v.Scan.FinishedAt == nil {
				t.Fatal("failure not safely reported")
			}
			encoded, _ := json.Marshal(v)
			if strings.Contains(string(encoded), "raw stderr") {
				t.Fatal("private subprocess output leaked")
			}
		}
	}
}

func TestFixtureIgnoresArtifactPathsAndScanner(t *testing.T) {
	config := syntheticConfig(t)
	writeInventory(t, config.StateDirectory, []byte("private decoy never opened"))
	before, _ := os.Stat(filepath.Join(config.StateDirectory, "inventory.json"))
	config.Fixture = "healthy"
	config.run = func(context.Context, string, []string) error { t.Fatal("fixture launched scanner"); return nil }
	s := New(config)
	defer s.Close()
	v := s.View()
	if v.Status != "ok" || v.CanScan || !bytes.Contains(v.Inventory, []byte("/synthetic/")) || bytes.Contains(v.Inventory, []byte("private decoy")) {
		t.Fatal("fixture read host state")
	}
	if _, err := s.StartScan(); !errors.Is(err, ErrUnavailable) {
		t.Fatal("fixture accepted scan")
	}
	after, _ := os.Stat(filepath.Join(config.StateDirectory, "inventory.json"))
	if !os.SameFile(before, after) || before.ModTime() != after.ModTime() || before.Size() != after.Size() {
		t.Fatal("fixture modified decoy")
	}
}

func TestCompactStringAndResponseBounds(t *testing.T) {
	decode := func() object {
		d := json.NewDecoder(bytes.NewReader(fullInventory(t)))
		d.UseNumber()
		var v object
		if d.Decode(&v) != nil {
			t.Fatal("synthetic inventory invalid")
		}
		return v
	}
	v := decode()
	v["bundles"].([]any)[0].(map[string]any)["path"] = strings.Repeat("x", (64<<10)+1)
	data, _ := json.Marshal(v)
	if _, err := compact(data); !errors.Is(err, errInvalid) {
		t.Fatal("oversized metadata string accepted")
	}
	v = decode()
	first := v["bundles"].([]any)[0].(map[string]any)
	bundles := []any{}
	for i := range 150 {
		row := object{}
		for k, value := range first {
			row[k] = value
		}
		row["id"], row["path"] = fmt.Sprintf("aa-%016x", i), strings.Repeat("x", 64<<10)
		bundles = append(bundles, row)
	}
	v["bundles"] = bundles
	data, _ = json.Marshal(v)
	if len(data) >= FileLimit {
		t.Fatal("response-limit fixture exceeds input bound")
	}
	if _, err := compact(data); err == nil || err.Error() != "inventory-response-limit" {
		t.Fatal("compact response limit not enforced")
	}

	// Many bundles with long paths still fit once their file previews are dropped.
	v = decode()
	bundles = bundles[:0]
	member := first["members"].([]any)[0].(map[string]any)
	member["relative_path"] = strings.Repeat("x", 4<<10)
	for i := range 200 {
		row := maps.Clone(first)
		row["id"], row["files"], row["members"] = fmt.Sprintf("aa-%016x", i), json.Number("20"), slices.Repeat([]any{member}, 20)
		bundles = append(bundles, row)
	}
	v["bundles"] = bundles
	data, _ = json.Marshal(v)
	out, err := compact(data)
	if err != nil {
		t.Fatal(err)
	}
	var served struct {
		Bundles []struct {
			Members []any `json:"members"`
			Total   int   `json:"members_total"`
		} `json:"bundles"`
	}
	if json.Unmarshal(out, &served) != nil || len(served.Bundles) != 200 || len(served.Bundles[0].Members) != 5 || served.Bundles[0].Total != 20 {
		t.Fatal("file previews were not shortened to fit")
	}
}

func TestShortenedMemberListIsProjectedWithExactTotals(t *testing.T) {
	d := json.NewDecoder(bytes.NewReader(fullInventory(t)))
	d.UseNumber()
	var v object
	if err := d.Decode(&v); err != nil {
		t.Fatal(err)
	}
	b := v["bundles"].([]any)[0].(map[string]any)
	stored := len(b["members"].([]any))
	b["files"], b["members_truncated"] = json.Number("12000"), true
	data, _ := json.Marshal(v)
	top, _, index, _, _, err := compactAtWithIndex(data, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row := top["bundles"].([]any)[0].(object)
	if row["members_truncated"] != true || row["members_total"] != int64(12000) || len(index[row["id"].(string)]) != stored {
		t.Fatalf("shortened list not projected: %v of %v", len(index[row["id"].(string)]), row["members_total"])
	}
	for _, claim := range []any{false, "yes"} {
		b["members_truncated"] = claim
		data, _ = json.Marshal(v)
		if _, err := compact(data); !errors.Is(err, errInvalid) {
			t.Fatalf("members_truncated %v accepted", claim)
		}
	}
}

func TestScanTimeoutLeavesTimeToSave(t *testing.T) {
	if !configFileSupported {
		t.Skip("settings cannot be read on this platform")
	}
	config := syntheticConfig(t)
	config.environment = append(config.environment, "HOME="+config.StateDirectory)
	service := New(config)
	defer service.Close()
	for configured, want := range map[string]time.Duration{"30": 120 * time.Second, "600": 660 * time.Second} {
		profile := fmt.Sprintf(`{"schema":"agent-artifacts.roots/v1","roots":[{"path":%q,"mode":"bundles","max_depth":8}],"limits":{"max_files":1000,"max_seconds":%s}}`, config.StateDirectory, configured)
		if err := os.WriteFile(service.currentConfigFile(), []byte(profile), 0600); err != nil {
			t.Fatal(err)
		}
		if got := service.scanTimeout(); got != want {
			t.Fatalf("%s seconds: collector gets %v, want %v", configured, got, want)
		}
	}
}

func TestMissingGitDisablesScanningButKeepsInventory(t *testing.T) {
	for _, missing := range []string{"git"} {
		t.Run(missing, func(t *testing.T) {
			config := syntheticConfig(t)
			writeInventory(t, config.StateDirectory, fullInventory(t))
			config.lookup = func(name string) (string, error) {
				if name == missing {
					return "", errors.New("synthetic missing executable")
				}
				return "/synthetic/tools/" + name, nil
			}
			called := false
			config.run = func(context.Context, string, []string) error { called = true; return nil }
			service := New(config)
			defer service.Close()
			view := service.View()
			if view.Status != "ok" || len(view.Inventory) == 0 || view.CanScan {
				t.Fatal("optional tool absence hid inventory or advertised scan", view)
			}
			if _, err := service.StartScan(); !errors.Is(err, ErrUnavailable) || called {
				t.Fatal("unavailable scan ran", err)
			}
		})
	}
}

func TestDeveloperFrontendAvailabilityKeepsInventoryWithoutRunningTools(t *testing.T) {
	for _, backing := range []string{"absent", "empty", "wrong-tool", "complete", "override-missing", "alias"} {
		t.Run(backing, func(t *testing.T) {
			config := syntheticConfig(t)
			writeInventory(t, config.StateDirectory, fullInventory(t))
			config.environment = []string{"PATH=/usr/bin"}
			if backing == "override-missing" {
				config.environment = append(config.environment, "DEVELOPER_DIR=/missing-selection")
			}
			config.lookup = nil // Exercise the captured PATH used by the runner.
			config.metadata.Stat = func(path string) (fs.FileMode, error) {
				if path == "/usr/bin/git" {
					return 0755, nil
				}
				if backing == "complete" || backing == "override-missing" {
					if path == "/Library/Developer/CommandLineTools/usr/bin/git" {
						return 0755, nil
					}
				}
				if backing == "wrong-tool" && path == "/Library/Developer/CommandLineTools/usr/bin/clang" {
					return 0755, nil
				}
				return 0, fs.ErrNotExist
			}
			config.metadata.Lstat = func(path string) (fs.FileMode, error) {
				if backing != "absent" && path == "/Library/Developer/CommandLineTools" {
					return fs.ModeDir | 0755, nil
				}
				return 0, fs.ErrNotExist
			}
			if backing == "alias" {
				config.environment = []string{"PATH=/alias"}
				stat := config.metadata.Stat
				config.metadata.Stat = func(path string) (fs.FileMode, error) {
					return stat(strings.Replace(path, "/alias/", "/usr/bin/", 1))
				}
				config.metadata.Readlink = func(path string) (string, error) {
					if path == "/alias" {
						return "/usr/bin", nil
					}
					return "", fs.ErrNotExist
				}
			}
			called := false
			config.run = func(context.Context, string, []string) error { called = true; return nil }
			service := New(config)
			defer service.Close()
			view := service.View()
			if view.Status != "ok" || len(view.Inventory) == 0 || view.CanScan != (backing == "complete") {
				t.Fatal("wrong optional availability or saved inventory lost", view)
			}
			if backing != "complete" {
				if _, err := service.StartScan(); !errors.Is(err, ErrUnavailable) || called {
					t.Fatal("unbacked developer frontend ran", err)
				}
			}
		})
	}
}

func TestScanAvailabilityDoesNotSkipEarlierRelativePathEntries(t *testing.T) {
	for _, search := range []string{".:/synthetic/tools", ":/synthetic/tools", "relative:/synthetic/tools", "/synthetic/tools:."} {
		t.Run(search, func(t *testing.T) {
			config := syntheticConfig(t)
			writeInventory(t, config.StateDirectory, fullInventory(t))
			config.lookup = nil
			config.environment = []string{"PATH=" + search}
			called := false
			config.run = func(context.Context, string, []string) error { called = true; return nil }
			service := New(config)
			defer service.Close()
			view := service.View()
			want := search == "/synthetic/tools:."
			if view.Status != "ok" || len(view.Inventory) == 0 || view.CanScan != want {
				t.Fatal("availability skipped a possible earlier executable or lost inventory", view)
			}
			if !want {
				if _, err := service.StartScan(); !errors.Is(err, ErrUnavailable) || called {
					t.Fatal("collector ran with unproven PATH resolution", err)
				}
			}
		})
	}
}

func TestDefaultRunnerUsesTheEnvironmentCheckedForAvailability(t *testing.T) {
	config := syntheticConfig(t)
	config.environment = append(config.environment, "DEVELOPER_DIR=/synthetic/selection")
	if err := os.WriteFile(config.Tool, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$PATH\" \"$DEVELOPER_DIR\" > \"$2\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	service := New(config)
	defer service.Close()
	if _, err := service.StartScan(); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	done := service.done
	service.mu.Unlock()
	<-done
	data, err := os.ReadFile(config.ConfigFile)
	if err != nil || string(data) != "/synthetic/tools\n/synthetic/selection\n" || service.View().Scan.State != "idle" || service.View().Scan.Error != nil {
		t.Fatal("collector environment differed from its availability evidence", string(data), err, service.View().Scan)
	}
}

func TestCancelledScanCannotSucceedWhenRunnerReturnsNil(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			config := syntheticConfig(t)
			if timeout {
				config.timeout = 5 * time.Millisecond
			}
			entered := make(chan struct{})
			config.run = func(ctx context.Context, _ string, _ []string) error {
				close(entered)
				<-ctx.Done()
				return nil // A gracefully interrupted collector can exit zero.
			}
			service := New(config)
			defer service.Close()
			if service.config.timeout != 120*time.Second && !timeout {
				t.Fatal("default scan deadline changed")
			}
			if _, err := service.StartScan(); err != nil {
				t.Fatal(err)
			}
			<-entered
			service.mu.Lock()
			done := service.done
			service.mu.Unlock()
			want := "scan-timeout"
			if !timeout {
				service.Close()
				want = "scan-cancelled"
			}
			<-done
			if scan := service.View().Scan; scan.State != "failed" || scan.Error == nil || *scan.Error != want {
				t.Fatal("cancelled runner reported success", scan)
			}
		})
	}
}

func TestNativeScanAvailabilityNeverLooksUpPython(t *testing.T) {
	config := syntheticConfig(t)
	config.lookup = func(name string) (string, error) {
		if name != "git" {
			t.Fatalf("native availability looked up %q", name)
		}
		return "/synthetic/tools/git", nil
	}
	service := New(config)
	defer service.Close()
	if !service.View().CanScan {
		t.Fatal("native scan requires an interpreter")
	}
}

func TestCompactAcceptsV1AndV2SignalsAndProjectScans(t *testing.T) {
	v2 := fullInventory(t)
	d := json.NewDecoder(bytes.NewReader(v2))
	d.UseNumber()
	var inv object
	if err := d.Decode(&inv); err != nil {
		t.Fatal(err)
	}
	// Verify v2 with file-group, signals, and project_scans compacts cleanly and strips unknown signal fields.
	inv["scan"].(map[string]any)["project_scans"] = map[string]any{"/synthetic/projects/demo": "2026-11-22T10:00:00+00:00"}
	b0 := inv["bundles"].([]any)[0].(map[string]any)
	b0["kind"] = "file-group"
	b0["signals"].(map[string]any)["extra_secret"] = "must-not-leak"
	rawV2, _ := json.Marshal(inv)
	out, err := compact(rawV2)
	if err != nil {
		t.Fatalf("v2 compact failed: %v", err)
	}
	if bytes.Contains(out, []byte("must-not-leak")) || !bytes.Contains(out, []byte(`"project_scans"`)) || !bytes.Contains(out, []byte(`"file-group"`)) {
		t.Fatalf("unexpected v2 compact output: %s", string(out))
	}

	// Verify v1 inventory without signals still compacts cleanly.
	inv["schema"] = InventorySchemaV1
	delete(inv["scan"].(map[string]any), "project_scans")
	for _, bv := range inv["bundles"].([]any) {
		bm := bv.(map[string]any)
		delete(bm, "signals")
		if bm["kind"] == "file-group" {
			bm["kind"] = "directory"
		}
	}
	rawV1, _ := json.Marshal(inv)
	if _, err := compact(rawV1); err != nil {
		t.Fatalf("v1 backwards-compatible compact failed: %v", err)
	}

	// Reject malformed signals and unsupported v3 schema.
	inv["schema"] = "agent-artifacts.inventory/v3"
	rawV3, _ := json.Marshal(inv)
	if _, err := compact(rawV3); !errors.Is(err, errInvalid) {
		t.Fatalf("expected v3 rejection, got %v", err)
	}
	inv["schema"] = InventorySchema
	inv["bundles"].([]any)[0].(map[string]any)["signals"] = map[string]any{
		"category": "invalid-cat", "git_summary": "all-ignored", "age_days": 0, "suggested_lifespan": "ephemeral", "suggestion_reasons": []any{},
	}
	rawBadSig, _ := json.Marshal(inv)
	if _, err := compact(rawBadSig); !errors.Is(err, errInvalid) {
		t.Fatalf("expected invalid signals rejection, got %v", err)
	}
}

func TestServiceDynamicLifecycleStateTransitionWithoutRescan(t *testing.T) {
	dir := syntheticDirectory(t)
	baseTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	d := json.NewDecoder(bytes.NewReader(fullInventory(t)))
	d.UseNumber()
	var inv object
	if err := d.Decode(&inv); err != nil {
		t.Fatal(err)
	}
	bundles := inv["bundles"].([]any)
	// Bundle 0: task with expires_at = baseTime + 72h.
	b0 := bundles[0].(map[string]any)
	b0["review_state"] = "decided"
	b0["lifecycle_state"] = "active_task"
	b0["decision"] = object{
		"choice":     "task",
		"reason":     "Active feature branch",
		"date":       baseTime.Format(time.RFC3339),
		"digest":     b0["metadata_digest"],
		"expires_at": baseTime.Add(72 * time.Hour).Format(time.RFC3339),
		"branch":     object{"repo": "/synthetic/projects/demo", "branch_name": "feat/demo", "head_oid": "0123456789abcdef"},
	}
	// Bundle 3: defer with revisit_at = baseTime + 48h.
	b3 := bundles[3].(map[string]any)
	b3["review_state"] = "decided"
	b3["lifecycle_state"] = "deferred"
	b3["decision"] = object{
		"choice":     "defer",
		"reason":     "Revisit soon",
		"date":       baseTime.Format(time.RFC3339),
		"digest":     b3["metadata_digest"],
		"revisit_at": baseTime.Add(48 * time.Hour).Format(time.RFC3339),
	}
	// Bundle 1: crafted non-protected tracked bundle with legacy cleanup-candidate must NEVER become purge_ready.
	b1 := bundles[1].(map[string]any)
	b1["complete"] = true
	b1["protected"] = false
	b1["review_state"] = "decided"
	b1["git"] = object{"tracked": 1, "ignored": 25, "untracked": 0, "not_repo": 0, "unknown": 0}
	b1["decision"] = object{
		"choice": "cleanup-candidate",
		"reason": "Legacy",
		"date":   baseTime.Format(time.RFC3339),
		"digest": b1["metadata_digest"],
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	writeInventory(t, dir, raw)

	var clockMu sync.Mutex
	clock := baseTime
	s := New(Config{
		StateDirectory: dir,
		ConfigFile:     filepath.Join(dir, "absent"),
		Tool:           "/synthetic/absent/tool",
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return clock
		},
	})
	defer s.Close()

	lifecycleAt := func(idx int) string {
		t.Helper()
		view := s.View()
		var parsed object
		if err := json.Unmarshal(view.Inventory, &parsed); err != nil {
			t.Fatal(err)
		}
		return parsed["bundles"].([]any)[idx].(map[string]any)["lifecycle_state"].(string)
	}

	// T0: active_task, needs_review (tracked safety invariant), protected, deferred.
	if got := lifecycleAt(0); got != "active_task" {
		t.Fatalf("T0 task lifecycle=%q want active_task", got)
	}
	if got := lifecycleAt(1); got != "needs_review" {
		t.Fatalf("T0 tracked+cleanup-candidate lifecycle=%q want needs_review", got)
	}
	if got := lifecycleAt(3); got != "deferred" {
		t.Fatalf("T0 defer lifecycle=%q want deferred", got)
	}

	// Advance to T0 + 30h (42h left <= 48h): task -> expiring_soon without rescanning.
	clockMu.Lock()
	clock = baseTime.Add(30 * time.Hour)
	clockMu.Unlock()
	if got := lifecycleAt(0); got != "expiring_soon" {
		t.Fatalf("T0+30h task lifecycle=%q want expiring_soon", got)
	}
	if got := lifecycleAt(3); got != "deferred" {
		t.Fatalf("T0+30h defer lifecycle=%q want deferred", got)
	}

	// Advance to T0 + 48h: defer -> needs_review.
	clockMu.Lock()
	clock = baseTime.Add(48 * time.Hour)
	clockMu.Unlock()
	if got := lifecycleAt(3); got != "needs_review" {
		t.Fatalf("T0+48h defer lifecycle=%q want needs_review", got)
	}

	// Advance to T0 + 72h: task -> purge_ready.
	clockMu.Lock()
	clock = baseTime.Add(72 * time.Hour)
	clockMu.Unlock()
	if got := lifecycleAt(0); got != "purge_ready" {
		t.Fatalf("T0+72h task lifecycle=%q want purge_ready", got)
	}
}

func TestServiceDecideAndScopedScan(t *testing.T) {
	// Fixture mode refuses Decide without touching disk.
	fix := New(Config{Fixture: "healthy"})
	defer fix.Close()
	if _, err := fix.Decide(t.Context(), []DecisionItem{{ID: "aa-1", Digest: "d", Choice: "ephemeral"}}); !errors.Is(err, ErrDecisionsUnavailable) {
		t.Fatalf("fixture mode Decide returned %v want ErrDecisionsUnavailable", err)
	}

	// Real private state dir with real roots.json and inventory.json.
	cfg := syntheticConfig(t)
	testHome := filepath.Join(filepath.Dir(cfg.StateDirectory), "synthetic-home")
	cfg.environment = append(cfg.environment, "HOME="+testHome)
	devRoot := filepath.Join(filepath.Dir(cfg.StateDirectory), "dev-scan-root")
	repo := filepath.Join(devRoot, "demo")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rootsJSON, _ := json.Marshal(map[string]any{
		"schema": "agent-artifacts.roots/v1",
		"roots":  []any{map[string]any{"path": devRoot, "mode": "discover", "max_depth": 6}},
	})
	if err := os.WriteFile(cfg.ConfigFile, rootsJSON, 0600); err != nil {
		t.Fatal(err)
	}
	writeInventory(t, cfg.StateDirectory, fullInventory(t))

	var gotArgs []string
	var argsMu sync.Mutex
	scanDone := make(chan struct{})
	cfg.run = func(ctx context.Context, _ string, args []string) error {
		argsMu.Lock()
		gotArgs = append([]string{}, args...)
		argsMu.Unlock()
		close(scanDone)
		return nil
	}
	s := New(cfg)
	defer s.Close()

	// Scoped scan rejects invalid project before launching runner.
	if _, err := s.StartScanProject("/outside/unknown/repo"); !errors.Is(err, ErrInvalidProject) {
		t.Fatalf("invalid project returned %v want ErrInvalidProject", err)
	}
	// Valid scoped scan passes --project <canonicalRepo>.
	if _, err := s.StartScanProject(repo); err != nil {
		t.Fatalf("valid scoped scan failed: %v", err)
	}
	<-scanDone
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	<-done
	argsMu.Lock()
	wantArgs := []string{"--config", cfg.ConfigFile, "--state-dir", cfg.StateDirectory, "scan", "--project", repo}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("scoped scan args=%v want %v", gotArgs, wantArgs)
	}
	argsMu.Unlock()

	// Decide commits atomically and refreshes cached view immediately.
	view := s.View()
	var parsed object
	if err := json.Unmarshal(view.Inventory, &parsed); err != nil {
		t.Fatal(err)
	}
	b0 := parsed["bundles"].([]any)[0].(map[string]any)
	b2 := parsed["bundles"].([]any)[2].(map[string]any) // protected
	id0, dig0 := b0["id"].(string), b0["metadata_digest"].(string)
	id2, dig2 := b2["id"].(string), b2["metadata_digest"].(string)

	if _, err := s.Decide(t.Context(), []DecisionItem{{ID: id2, Digest: dig2, Choice: "ephemeral"}}); !errors.Is(err, ErrDecisionNotAllowed) {
		t.Fatalf("protected bundle returned %v want ErrDecisionNotAllowed", err)
	}
	if _, err := s.Decide(t.Context(), []DecisionItem{{ID: id0, Digest: "bad-digest", Choice: "ephemeral"}}); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("bad digest returned %v want ErrDigestMismatch", err)
	}
	updated, err := s.Decide(t.Context(), []DecisionItem{{ID: id0, Digest: dig0, Choice: "ephemeral", Reason: "One-off verification"}})
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	var updatedInv object
	if err := json.Unmarshal(updated.Inventory, &updatedInv); err != nil {
		t.Fatal(err)
	}
	ub0 := updatedInv["bundles"].([]any)[0].(map[string]any)
	if ub0["lifecycle_state"] != "purge_ready" || ub0["decision"].(map[string]any)["choice"] != "ephemeral" {
		t.Fatalf("Decide response did not reflect updated lifecycle_state: %v", ub0)
	}

	// The served decision carries the write ID, and Undo through the service
	// with that ID returns the bundle to review with no decision.
	writeID, _ := ub0["decision"].(map[string]any)["write_id"].(string)
	if !strings.HasPrefix(writeID, "dw-") {
		t.Fatalf("served decision lacks write_id: %v", ub0["decision"])
	}
	if _, err := s.Decide(t.Context(), []DecisionItem{{ID: id0, Digest: dig0, Choice: "undo", UndoOf: "dw-other"}}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatalf("undo of another write returned %v want ErrUndoUnavailable", err)
	}
	undone, err := s.Decide(t.Context(), []DecisionItem{{ID: id0, Digest: dig0, Choice: "undo", UndoOf: writeID}})
	if err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	var undoneInv object
	if err := json.Unmarshal(undone.Inventory, &undoneInv); err != nil {
		t.Fatal(err)
	}
	if b := undoneInv["bundles"].([]any)[0].(map[string]any); b["decision"] != nil || b["lifecycle_state"] != "needs_review" {
		t.Fatalf("undo did not restore review state: %v", b)
	}
}

func TestServiceIncompleteCoverageSuspendsPurgeAndAllowsKeepDefer(t *testing.T) {
	dir := syntheticDirectory(t)
	baseTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	d := json.NewDecoder(bytes.NewReader(fullInventory(t)))
	d.UseNumber()
	var inv object
	if err := d.Decode(&inv); err != nil {
		t.Fatal(err)
	}
	bundles := inv["bundles"].([]any)
	// Bundle 0: incomplete coverage with saved ephemeral decision must NEVER become purge_ready.
	b0 := bundles[0].(map[string]any)
	b0["complete"] = false
	b0["review_state"] = "decided"
	b0["lifecycle_state"] = "purge_ready" // stale/crafted value must be corrected on read
	b0["decision"] = object{
		"choice": "ephemeral",
		"reason": "Prior ephemeral",
		"date":   baseTime.Format(time.RFC3339),
		"digest": b0["metadata_digest"],
	}
	// Bundle 3: incomplete coverage with allowed keep decision stays kept.
	b3 := bundles[3].(map[string]any)
	b3["complete"] = false
	b3["review_state"] = "decided"
	b3["decision"] = object{
		"choice": "keep",
		"reason": "Keep even when partial",
		"date":   baseTime.Format(time.RFC3339),
		"digest": b3["metadata_digest"],
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	writeInventory(t, dir, raw)

	s := New(Config{
		StateDirectory: dir,
		ConfigFile:     filepath.Join(dir, "absent"),
		Tool:           "/synthetic/absent/tool",
		now:            func() time.Time { return baseTime },
	})
	defer s.Close()

	var parsed object
	if err := json.Unmarshal(s.View().Inventory, &parsed); err != nil {
		t.Fatal(err)
	}
	outBundles := parsed["bundles"].([]any)
	if got := outBundles[0].(map[string]any)["lifecycle_state"]; got != "needs_review" {
		t.Fatalf("incomplete ephemeral bundle lifecycle=%v want needs_review", got)
	}
	if got := outBundles[3].(map[string]any)["lifecycle_state"]; got != "kept" {
		t.Fatalf("incomplete keep bundle lifecycle=%v want kept", got)
	}
}

func TestServiceDecidePartialPublicationMapsDistinctErrorAndReloadsCache(t *testing.T) {
	cfg := syntheticConfig(t)
	writeInventory(t, cfg.StateDirectory, fullInventory(t))
	invFile := filepath.Join(cfg.StateDirectory, "inventory.json")
	updatedData := bytes.Replace(fullInventory(t), []byte("screenshot-round"), []byte("reloaded-after-partial"), -1)
	cfg.applyDecisions = func(ctx context.Context, req artifactscan.ApplyDecisionsRequest, o artifactscan.Options) error {
		// Simulate decisions.json already committed and inventory.json replaced before report.html failed.
		if err := os.WriteFile(invFile, updatedData, 0600); err != nil {
			return err
		}
		return &artifactscan.PublicationError{
			DecisionsCommitted: true,
			InventoryCommitted: true,
			Written:            []string{"decisions.previous.json", "decisions.json", "inventory.json"},
			Failed:             "report.html",
			Err:                errors.New("synthetic report write failure"),
		}
	}
	s := New(cfg)
	defer s.Close()
	// Prime cache with original inventory.
	if !bytes.Contains(s.View().Inventory, []byte("screenshot-round")) {
		t.Fatal("initial cache not primed")
	}
	_, err := s.Decide(t.Context(), []DecisionItem{{ID: "aa-0000000000000001", Digest: "d", Choice: "keep"}})
	if !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("got %v want ErrDecisionsPartiallyPublished", err)
	}
	// Cache must have been invalidated and reloaded.
	if !bytes.Contains(s.View().Inventory, []byte("reloaded-after-partial")) {
		t.Fatal("cached view was not invalidated and reloaded after partial publication")
	}
}

func TestServiceDecidePartialPublicationAtInventoryRefusesStaleInventoryUntilReplaced(t *testing.T) {
	cfg := syntheticConfig(t)
	baseTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cfg.now = func() time.Time { return baseTime }

	// Build an initial inventory where bundle 0 is purge_ready (ephemeral).
	d := json.NewDecoder(bytes.NewReader(fullInventory(t)))
	d.UseNumber()
	var inv object
	if err := d.Decode(&inv); err != nil {
		t.Fatal(err)
	}
	b0 := inv["bundles"].([]any)[0].(map[string]any)
	b0["review_state"] = "decided"
	b0["lifecycle_state"] = "purge_ready"
	b0["decision"] = object{
		"choice": "ephemeral",
		"reason": "Old ephemeral decision",
		"date":   baseTime.Format(time.RFC3339),
		"digest": b0["metadata_digest"],
	}
	oldRaw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	writeInventory(t, cfg.StateDirectory, oldRaw)

	cfg.applyDecisions = func(ctx context.Context, req artifactscan.ApplyDecisionsRequest, o artifactscan.Options) error {
		// Simulate decisions.json already committed with "keep", followed by
		// failure writing inventory.json (so the old purge_ready inventory.json
		// remains untouched on disk).
		return &artifactscan.PublicationError{
			DecisionsCommitted: true,
			Written:            []string{"decisions.previous.json", "decisions.json"},
			Failed:             "inventory.json",
			Err:                errors.New("synthetic inventory rename failure"),
		}
	}

	s := New(cfg)
	defer s.Close()

	// Prime cache with the old purge_ready inventory.
	initial := s.View()
	if initial.Status != "ok" || !bytes.Contains(initial.Inventory, []byte(`"purge_ready"`)) {
		t.Fatalf("expected initial purge_ready inventory, got status=%q", initial.Status)
	}

	// Commit "keep" -> fails at inventory.json after decisions.json committed.
	_, err = s.Decide(t.Context(), []DecisionItem{{ID: b0["id"].(string), Digest: b0["metadata_digest"].(string), Choice: "keep", Reason: "Keep it"}})
	if !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("got %v want ErrDecisionsPartiallyPublished", err)
	}

	// Subsequent View() calls MUST NOT serve the stale purge_ready inventory.json.
	for attempt := 0; attempt < 2; attempt++ {
		view := s.View()
		if view.Status != "unavailable" || view.Reason == nil || *view.Reason != "decisions-partially-published" || len(view.Inventory) != 0 {
			t.Fatalf("attempt %d served stale or wrong view after partial inventory publication: status=%q reason=%v invLen=%d", attempt, view.Status, view.Reason, len(view.Inventory))
		}
	}

	// Once a fresh inventory.json replaces the superseded file, View() recovers to ok.
	b0["lifecycle_state"] = "kept"
	b0["decision"] = object{
		"choice": "keep",
		"reason": "Keep it",
		"date":   baseTime.Format(time.RFC3339),
		"digest": b0["metadata_digest"],
	}
	freshRaw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	writeInventory(t, cfg.StateDirectory, freshRaw)

	recovered := s.View()
	if recovered.Status != "ok" || recovered.Reason != nil || !bytes.Contains(recovered.Inventory, []byte(`"kept"`)) || bytes.Contains(recovered.Inventory, []byte(`"purge_ready"`)) {
		t.Fatalf("service did not recover after fresh inventory.json written: status=%q reason=%v", recovered.Status, recovered.Reason)
	}

	// Regression: if CLI replaces inventory A with B after dashboard cached A,
	// and Decide fails writing inventory.json after committing decisions.json
	// against B, View() must NOT serve B as ok.
	invB := bytes.Replace(oldRaw, []byte("screenshot-round"), []byte("snapshot-b-purge-ready"), -1)
	tempB := filepath.Join(cfg.StateDirectory, "inventory-b.tmp")
	if err := os.WriteFile(tempB, invB, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tempB, filepath.Join(cfg.StateDirectory, "inventory.json")); err != nil {
		t.Fatal(err)
	}
	infoB, err := os.Lstat(filepath.Join(cfg.StateDirectory, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Do NOT call s.View() yet so s.identity still points to snapshot A while disk has B.
	s.config.applyDecisions = func(ctx context.Context, req artifactscan.ApplyDecisionsRequest, o artifactscan.Options) error {
		return &artifactscan.PublicationError{
			DecisionsCommitted:  true,
			InventoryCommitted:  false,
			SupersededInventory: infoB,
			Written:             []string{"decisions.previous.json", "decisions.json"},
			Failed:              "inventory.json",
			Err:                 errors.New("synthetic inventory failure against B"),
		}
	}
	_, err = s.Decide(t.Context(), []DecisionItem{{ID: b0["id"].(string), Digest: b0["metadata_digest"].(string), Choice: "keep", Reason: "Keep B"}})
	if !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("got %v want ErrDecisionsPartiallyPublished", err)
	}
	if viewB := s.View(); viewB.Status != "unavailable" || viewB.Reason == nil || *viewB.Reason != "decisions-partially-published" || len(viewB.Inventory) != 0 {
		t.Fatalf("View() exposed superseded snapshot B as ok after partial inventory failure: status=%q reason=%v invLen=%d", viewB.Status, viewB.Reason, len(viewB.Inventory))
	}
}

func TestServiceDecideSerializesPublicationAndCacheOrdering(t *testing.T) {
	cfg := syntheticConfig(t)
	baseTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cfg.now = func() time.Time { return baseTime }
	writeInventory(t, cfg.StateDirectory, fullInventory(t))

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondEntered := make(chan struct{})
	var callMu sync.Mutex
	calls := 0
	cfg.applyDecisions = func(ctx context.Context, req artifactscan.ApplyDecisionsRequest, o artifactscan.Options) error {
		callMu.Lock()
		calls++
		n := calls
		callMu.Unlock()
		if n == 1 {
			close(firstEntered)
			<-releaseFirst
			// Request 1 commits a fresh inventory.json.
			updated := bytes.Replace(fullInventory(t), []byte("screenshot-round"), []byte("snapshot-after-req1"), -1)
			tmp := filepath.Join(cfg.StateDirectory, "inventory-r1.tmp")
			if err := os.WriteFile(tmp, updated, 0600); err != nil {
				return err
			}
			return os.Rename(tmp, filepath.Join(cfg.StateDirectory, "inventory.json"))
		}
		close(secondEntered)
		info, err := os.Lstat(filepath.Join(cfg.StateDirectory, "inventory.json"))
		if err != nil {
			return err
		}
		return &artifactscan.PublicationError{
			DecisionsCommitted:  true,
			InventoryCommitted:  false,
			SupersededInventory: info,
			Written:             []string{"decisions.previous.json", "decisions.json"},
			Failed:              "inventory.json",
			Err:                 errors.New("synthetic req2 inventory failure"),
		}
	}

	s := New(cfg)
	defer s.Close()

	err1Ch := make(chan error, 1)
	go func() {
		_, err := s.Decide(t.Context(), []DecisionItem{{ID: "aa-0000000000000001", Digest: "d1", Choice: "ephemeral", Reason: "First"}})
		err1Ch <- err
	}()
	<-firstEntered

	err2Ch := make(chan error, 1)
	go func() {
		_, err := s.Decide(t.Context(), []DecisionItem{{ID: "aa-0000000000000001", Digest: "d1", Choice: "keep", Reason: "Second"}})
		err2Ch <- err
	}()

	// Request 2 must wait on decideMu until Request 1 finishes BOTH disk
	// publication AND cache update, so Request 1 can never resume later and
	// wipe Request 2's supersededInventory marker.
	select {
	case <-secondEntered:
		t.Fatal("second Decide entered applyDecisions concurrently before first finished cache update")
	case <-time.After(40 * time.Millisecond):
	}
	close(releaseFirst)
	if err := <-err1Ch; err != nil {
		t.Fatalf("first Decide failed: %v", err)
	}
	<-secondEntered
	if err := <-err2Ch; !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("second Decide err=%v want ErrDecisionsPartiallyPublished", err)
	}
	if v := s.View(); v.Status != "unavailable" || v.Reason == nil || *v.Reason != "decisions-partially-published" || len(v.Inventory) != 0 {
		t.Fatalf("View() after serialized req1->req2 partial failure=%q reason=%v invLen=%d", v.Status, v.Reason, len(v.Inventory))
	}
}

func TestServicePurgeFixtureRefusalScanRunningStateLockAndPartialPublication(t *testing.T) {
	// 1. Fixture mode refuses Purge cleanly.
	fix := New(Config{Fixture: "healthy"})
	defer fix.Close()
	if _, err := fix.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrPurgeUnavailable) {
		t.Fatalf("fixture Purge got %v want ErrPurgeUnavailable", err)
	}

	// 2. Scan running refuses Purge cleanly with ErrScanRunning.
	cfg := syntheticConfig(t)
	writeInventory(t, cfg.StateDirectory, fullInventory(t))
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	cfg.run = func(ctx context.Context, tool string, args []string) error {
		close(scanStarted)
		<-releaseScan
		return nil
	}
	s := New(cfg)
	defer s.Close()
	if _, err := s.StartScan(); err != nil {
		t.Fatalf("StartScan failed: %v", err)
	}
	<-scanStarted
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrScanRunning) {
		t.Fatalf("Purge while scanning got %v want ErrScanRunning", err)
	}
	close(releaseScan)
	// Wait until scan settles.
	deadline := time.Now().Add(2 * time.Second)
	for s.View().Scan.State == "running" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// 3. State lock maps to ErrStateLocked.
	s.config.purge = func(context.Context, artifactscan.PurgeRequest, artifactscan.Options) (artifactscan.PurgeResult, error) {
		return artifactscan.PurgeResult{}, artifactscan.ErrStateLocked
	}
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrStateLocked) {
		t.Fatalf("locked Purge got %v want ErrStateLocked", err)
	}

	// 4. Partial publication sets supersededInventory and withdraws stale view.
	info, err := os.Lstat(filepath.Join(cfg.StateDirectory, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.config.purge = func(context.Context, artifactscan.PurgeRequest, artifactscan.Options) (artifactscan.PurgeResult, error) {
		return artifactscan.PurgeResult{}, &artifactscan.PublicationError{
			DecisionsCommitted:  true,
			InventoryCommitted:  false,
			SupersededInventory: info,
			Written:             []string{"decisions.json"},
			Failed:              "inventory.json",
			Err:                 errors.New("synthetic purge inventory write failure"),
		}
	}
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("partial pub Purge got %v want ErrDecisionsPartiallyPublished", err)
	}
	if v := s.View(); v.Status != "unavailable" || v.Reason == nil || *v.Reason != "decisions-partially-published" || len(v.Inventory) != 0 {
		t.Fatalf("View after purge partial pub served stale inventory: status=%q reason=%v invLen=%d", v.Status, v.Reason, len(v.Inventory))
	}

	// 5. While supersededInventory is active, subsequent Purge refuses immediately
	// with ErrDecisionsPartiallyPublished WITHOUT invoking artifactscan.Purge.
	calledWhileSuperseded := false
	s.config.purge = func(context.Context, artifactscan.PurgeRequest, artifactscan.Options) (artifactscan.PurgeResult, error) {
		calledWhileSuperseded = true
		return artifactscan.PurgeResult{}, nil
	}
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("Purge against superseded inventory got %v want ErrDecisionsPartiallyPublished", err)
	}
	if calledWhileSuperseded {
		t.Fatal("Purge must not invoke executor while inventory is superseded")
	}

	// 6. Publishing a replacement inventory clears superseded state; cold
	// overrideCooldown without challenge is refused; first-step recently-modified
	// refusal issues a single-use bound challenge; replay or mismatch fails.
	writeInventory(t, cfg.StateDirectory, fullInventory(t))
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets:          []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm:          true,
		OverrideCooldown: true,
	}); !errors.Is(err, ErrCooldownChallengeInvalid) {
		t.Fatalf("cold OverrideCooldown without challenge got %v want ErrCooldownChallengeInvalid", err)
	}

	s.config.purge = func(_ context.Context, req artifactscan.PurgeRequest, _ artifactscan.Options) (artifactscan.PurgeResult, error) {
		if !req.OverrideCooldown {
			return artifactscan.PurgeResult{
				Schema:       "agent-artifacts.purge/v1",
				BatchID:      "prg-cool-1",
				Timestamp:    "2026-11-22T16:00:00Z",
				Sink:         "trash",
				MovedCount:   0,
				RefusedCount: 1,
				Summary:      "Moved 0 items (0 B) to Trash",
				Results: []artifactscan.PurgeBundleOutcome{{
					ID:        req.Targets[0].ID,
					Digest:    req.Targets[0].Digest,
					Outcome:   "refused",
					ErrorCode: "recently-modified",
				}},
			}, nil
		}
		return artifactscan.PurgeResult{
			Schema:       "agent-artifacts.purge/v1",
			BatchID:      "prg-cool-2",
			Timestamp:    "2026-11-22T16:00:01Z",
			Sink:         "trash",
			MovedCount:   1,
			MovedBytes:   1024,
			RefusedCount: 0,
			Summary:      "Moved 1 item (1 KiB) to Trash",
			Results: []artifactscan.PurgeBundleOutcome{{
				ID:      req.Targets[0].ID,
				Digest:  req.Targets[0].Digest,
				Outcome: "moved",
			}},
		}, nil
	}
	firstRes, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	})
	if err != nil || firstRes.CooldownChallenge == "" {
		t.Fatalf("first recently-modified refusal must issue cooldownChallenge: err=%v res=%+v", err, firstRes)
	}
	// Wrong digest consumes/rejects challenge.
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets:           []PurgeTarget{{ID: "aa-0000000000000001", Digest: "wrong-digest"}},
		Confirm:           true,
		OverrideCooldown:  true,
		CooldownChallenge: firstRes.CooldownChallenge,
	}); !errors.Is(err, ErrCooldownChallengeInvalid) {
		t.Fatalf("mismatched digest challenge got %v want ErrCooldownChallengeInvalid", err)
	}
	// Re-issue challenge, succeed once, then verify single-use replay fails.
	firstRes2, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	})
	if err != nil || firstRes2.CooldownChallenge == "" {
		t.Fatalf("second challenge issuance failed: err=%v", err)
	}
	secondRes, err := s.Purge(t.Context(), PurgeRequest{
		Targets:           []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm:           true,
		OverrideCooldown:  true,
		CooldownChallenge: firstRes2.CooldownChallenge,
	})
	if err != nil || secondRes.MovedCount != 1 {
		t.Fatalf("valid second-step cooldown override failed: err=%v res=%+v", err, secondRes)
	}
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets:           []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm:           true,
		OverrideCooldown:  true,
		CooldownChallenge: firstRes2.CooldownChallenge,
	}); !errors.Is(err, ErrCooldownChallengeInvalid) {
		t.Fatalf("replayed cooldownChallenge must fail: got %v", err)
	}

	// 7. Post-move failure (FilesMoved=true, DecisionsCommitted=false) maps to
	// ErrDecisionsPartiallyPublished AND returns the populated partial PurgeResult!
	s.config.purge = func(context.Context, artifactscan.PurgeRequest, artifactscan.Options) (artifactscan.PurgeResult, error) {
		return artifactscan.PurgeResult{
			Schema:     "agent-artifacts.purge/v1",
			BatchID:    "prg-partial-post",
			Timestamp:  "2026-11-22T16:00:02Z",
			Sink:       "trash",
			MovedCount: 1,
			MovedBytes: 2048,
			Summary:    "Moved 1 item (2 KiB) to Trash",
			Results: []artifactscan.PurgeBundleOutcome{{
				ID: "aa-0000000000000001", Digest: "1111", Outcome: "moved", Destinations: []string{"item"},
			}},
		}, &artifactscan.PublicationError{
			FilesMoved: true,
			Failed:     "purge-log.jsonl",
			Err:        errors.New("audit disk full"),
		}
	}
	partialRes, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	})
	if !errors.Is(err, ErrDecisionsPartiallyPublished) || partialRes.MovedCount != 1 || partialRes.BatchID != "prg-partial-post" {
		t.Fatalf("post-move failure must return ErrDecisionsPartiallyPublished + populated result: err=%v res=%+v", err, partialRes)
	}

	// 8. Transient inventory inspection error MUST NOT clear supersededInventory!
	invPath := filepath.Join(cfg.StateDirectory, "inventory.json")
	origInvBytes, err := os.ReadFile(invPath)
	if err != nil {
		t.Fatal(err)
	}
	// Make inventory.json unreadable transiently (chmod 0000 -> inspectInventory/readInventory fails).
	if err := os.Chmod(invPath, 0000); err != nil {
		t.Fatal(err)
	}
	if v := s.View(); v.Status != "unavailable" || v.Reason == nil || *v.Reason != "decisions-partially-published" {
		_ = os.Chmod(invPath, 0600)
		t.Fatalf("transient inspection error cleared supersededInventory: status=%q reason=%v", v.Status, v.Reason)
	}
	// Restore permissions on the SAME superseded file -> must STILL refuse purge!
	if err := os.Chmod(invPath, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets: []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm: true,
	}); !errors.Is(err, ErrDecisionsPartiallyPublished) {
		t.Fatalf("after transient error, original superseded inventory must still refuse Purge: got %v", err)
	}
	// Also test corrupt replacement file does not clear supersededInventory.
	corruptTmp := filepath.Join(cfg.StateDirectory, ".corrupt-tmp")
	if err := os.WriteFile(corruptTmp, []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(corruptTmp, invPath); err != nil {
		t.Fatal(err)
	}
	if v := s.View(); v.Status != "unavailable" || v.Reason == nil || *v.Reason != "decisions-partially-published" {
		t.Fatalf("corrupt replacement cleared supersededInventory: status=%q reason=%v", v.Status, v.Reason)
	}
	// Now publish a genuine valid replacement inventory -> clears supersededInventory!
	writeInventory(t, cfg.StateDirectory, origInvBytes)
	if v := s.View(); v.Status != "ok" {
		t.Fatalf("valid replacement inventory should restore ok view, got %q (%v)", v.Status, v.Reason)
	}

	// 9. Cooldown challenge enforces exact set equality (rejects subsets and supersets!).
	s.config.purge = func(_ context.Context, req artifactscan.PurgeRequest, _ artifactscan.Options) (artifactscan.PurgeResult, error) {
		outcomes := make([]artifactscan.PurgeBundleOutcome, 0, len(req.Targets))
		for _, tgt := range req.Targets {
			if !req.OverrideCooldown {
				outcomes = append(outcomes, artifactscan.PurgeBundleOutcome{
					ID: tgt.ID, Digest: tgt.Digest, Outcome: "refused", ErrorCode: "recently-modified",
				})
			} else {
				outcomes = append(outcomes, artifactscan.PurgeBundleOutcome{
					ID: tgt.ID, Digest: tgt.Digest, Outcome: "moved",
				})
			}
		}
		moved := 0
		if req.OverrideCooldown {
			moved = len(req.Targets)
		}
		return artifactscan.PurgeResult{
			Schema: "agent-artifacts.purge/v1", BatchID: "prg-set-eq", Timestamp: "2026-11-22T16:00:03Z",
			Sink: "trash", MovedCount: moved, RefusedCount: len(req.Targets) - moved,
			Summary: "Moved to Trash", Results: outcomes,
		}, nil
	}
	twoTargets := []PurgeTarget{
		{ID: "aa-0000000000000001", Digest: "1111"},
		{ID: "aa-0000000000000002", Digest: "2222"},
	}
	pairRefusal, err := s.Purge(t.Context(), PurgeRequest{Targets: twoTargets, Confirm: true})
	if err != nil || pairRefusal.CooldownChallenge == "" {
		t.Fatalf("expected cooldown challenge for {A, B}, err=%v res=%+v", err, pairRefusal)
	}
	// Subset {A} MUST be refused!
	if _, err := s.Purge(t.Context(), PurgeRequest{
		Targets:           []PurgeTarget{{ID: "aa-0000000000000001", Digest: "1111"}},
		Confirm:           true,
		OverrideCooldown:  true,
		CooldownChallenge: pairRefusal.CooldownChallenge,
	}); !errors.Is(err, ErrCooldownChallengeInvalid) {
		t.Fatalf("subset {A} of challenge {A, B} MUST fail with ErrCooldownChallengeInvalid, got %v", err)
	}
	// Fresh challenge for {A, B} succeeds when submitted with exact set {A, B}.
	pairRefusal2, err := s.Purge(t.Context(), PurgeRequest{Targets: twoTargets, Confirm: true})
	if err != nil || pairRefusal2.CooldownChallenge == "" {
		t.Fatalf("expected second challenge for {A, B}, err=%v", err)
	}
	if okRes, err := s.Purge(t.Context(), PurgeRequest{
		Targets:           twoTargets,
		Confirm:           true,
		OverrideCooldown:  true,
		CooldownChallenge: pairRefusal2.CooldownChallenge,
	}); err != nil || okRes.MovedCount != 2 {
		t.Fatalf("exact set {A, B} override failed: err=%v res=%+v", err, okRes)
	}

	// 10. Fixture BundleMembers supports bounded pagination over all 26 indexed members.
	bm, err := fix.BundleMembers("aa-0000000000000001", 0, BundleMembersDefaultLimit)
	if err != nil || bm.MembersTotal != 26 || len(bm.Members) != 26 || bm.MetadataDigest == "" || bm.HasMore || bm.NextOffset != nil {
		t.Fatalf("fixture BundleMembers default page failed: err=%v res=%+v", err, bm)
	}
	p1, err := fix.BundleMembers("aa-0000000000000001", 0, 10)
	if err != nil || len(p1.Members) != 10 || !p1.HasMore || p1.NextOffset == nil || *p1.NextOffset != 10 {
		t.Fatalf("fixture BundleMembers page 1 failed: err=%v res=%+v", err, p1)
	}
	p2, err := fix.BundleMembers("aa-0000000000000001", *p1.NextOffset, 10)
	if err != nil || len(p2.Members) != 10 || !p2.HasMore || p2.NextOffset == nil || *p2.NextOffset != 20 {
		t.Fatalf("fixture BundleMembers page 2 failed: err=%v res=%+v", err, p2)
	}
	p3, err := fix.BundleMembers("aa-0000000000000001", *p2.NextOffset, 10)
	if err != nil || len(p3.Members) != 6 || p3.HasMore || p3.NextOffset != nil {
		t.Fatalf("fixture BundleMembers page 3 failed: err=%v res=%+v", err, p3)
	}
}

func TestBundleMembersEscapedJSONRespectsResponseLimit(t *testing.T) {
	// Build a bundle whose raw member path strings fit well under 8 MiB, while
	// their JSON-escaped form (control chars \u001b expand 6x, quotes/backslashes 2x)
	// exceeds 8 MiB. BundleMembers MUST split pages by actual json.Marshal length
	// so EVERY page's marshaled JSON + trailing newline is strictly <= ResponseLimit.
	const totalMembers = 1200
	escapedSeg := strings.Repeat("\x1b\"\\", 450) // 1350 raw bytes -> 4500 JSON-escaped bytes per path!
	indexed := make([]indexedMember, 0, totalMembers)
	var rawTotal int
	for i := 0; i < totalMembers; i++ {
		rel := fmt.Sprintf("m-%04d-%s.png", i, escapedSeg)
		full := "/synthetic/escaped/" + rel
		rawTotal += len(full) + len(rel)
		indexed = append(indexed, indexedMember{
			path:         full,
			relativePath: rel,
			fileType:     "png",
			size:         1024,
		})
	}
	if rawTotal >= ResponseLimit {
		t.Fatalf("test setup error: raw bytes %d should be < ResponseLimit %d", rawTotal, ResponseLimit)
	}

	svc := &Service{
		config: Config{Fixture: "healthy"},
		status: "ok",
		bundleMeta: map[string]bundleMemberMeta{
			"aa-escaped": {
				path:           "/synthetic/escaped/" + strings.Repeat("\x1b\"", 200),
				kind:           "file-group",
				metadataDigest: "d-escaped",
			},
		},
		memberIndex: map[string][]indexedMember{
			"aa-escaped": indexed,
		},
	}

	seen := make(map[string]bool, totalMembers)
	offset := 0
	pages := 0
	for {
		page, err := svc.BundleMembers("aa-escaped", offset, BundleMembersMaxLimit)
		if err != nil {
			t.Fatalf("page at offset=%d failed: %v", offset, err)
		}
		rawJSON, merr := json.Marshal(page)
		if merr != nil {
			t.Fatalf("marshal page failed: %v", merr)
		}
		if len(rawJSON)+1 > ResponseLimit {
			t.Fatalf("page %d at offset=%d exceeded ResponseLimit: encoded=%d limit=%d", pages, offset, len(rawJSON)+1, ResponseLimit)
		}
		pages++
		for _, m := range page.Members {
			if seen[m.Path] {
				t.Fatalf("duplicate member %q across pages", m.Path)
			}
			seen[m.Path] = true
		}
		if !page.HasMore {
			if page.NextOffset != nil {
				t.Fatalf("final page must have nil next_offset, got %+v", page.NextOffset)
			}
			break
		}
		if page.NextOffset == nil || *page.NextOffset <= offset {
			t.Fatalf("invalid next_offset %v at offset %d", page.NextOffset, offset)
		}
		offset = *page.NextOffset
	}
	if pages < 2 {
		t.Fatalf("expected heavily escaped payload to split into >= 2 pages, got %d", pages)
	}
	if len(seen) != totalMembers {
		t.Fatalf("expected all %d unique members across pages, got %d", totalMembers, len(seen))
	}
}

func TestFailureDetailExtractsFinalPrefixedLine(t *testing.T) {
	raw := []byte("unrelated startup log\nagent-artifacts: earlier warning\nstack line should be dropped\nagent-artifacts: inventory too large (65 MiB)\ntrailing unrelated line\n")
	if got, want := failureDetail(raw), "inventory too large (65 MiB)"; got != want {
		t.Fatalf("failureDetail = %q, want %q", got, want)
	}
	if got := failureDetail([]byte("panic: raw trace without prefix\n")); got != "" {
		t.Fatalf("failureDetail without prefix = %q, want empty", got)
	}
}
