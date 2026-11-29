package artifactscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGitFixedCommandsBatchCacheAndNUL(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	addFakeGitRepo(f, "/synthetic", 501)
	for _, p := range []string{"/synthetic/tracked\nλ.sql", "/synthetic/ignored\tname.log", "/synthetic/new\xff.sql"} {
		addFakeFile(f, p, metadata{UID: 501, Size: 1})
	}
	calls := [][]string{}
	var received []byte
	s.git.run = func(ctx context.Context, repo string, args []string, input []byte) (gitResult, error) {
		if repo != "/synthetic" {
			t.Fatal(repo)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 10*time.Second {
			t.Fatal("unbounded Git deadline")
		}
		calls = append(calls, args)
		switch args[0] {
		case "ls-files":
			return gitResult{output: []byte("tracked\nλ.sql\x00"), code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte("/synthetic\n"), code: 0}, nil
			}
			return gitResult{output: []byte("/synthetic/.git\n"), code: 0}, nil
		case "check-ignore":
			received = append([]byte{}, input...)
			return gitResult{output: []byte("ignored\tname.log\x00"), code: 0}, nil
		}
		return gitResult{}, fmt.Errorf("unexpected command")
	}
	inv, e := s.run("/state")
	if e != nil {
		t.Fatal(e)
	}
	want := [][]string{{"rev-parse", "--show-toplevel"}, {"ls-files", "--cached", "-z"}, {"rev-parse", "--absolute-git-dir"}, {"rev-parse", "--path-format=absolute", "--git-common-dir"}, {"check-ignore", "-z", "--stdin"}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
	if !bytes.Contains(received, []byte("new\xff.sql\x00")) || !bytes.Contains(received, []byte("tracked\nλ.sql\x00")) {
		t.Fatalf("%q", received)
	}
	counts := map[string]int{}
	for _, v := range arr(inv["bundles"]) {
		for _, k := range gitKinds {
			counts[k] += intValue(obj(obj(v)["git"])[k])
		}
	}
	if counts["tracked"] != 1 || counts["ignored"] != 1 || counts["untracked"] != 1 || counts["unknown"] != 0 {
		t.Fatal(counts)
	}
}
func TestGitUnknownOnEveryFailureAndLinkedWorktree(t *testing.T) {
	for _, failure := range []string{"ls-files", "directory", "common", "ignore", "nonzero", "malformed", "malformed-directory", "timeout", "linked", "symlink", "foreign-uid", "empty-git-dir", "bad-git-file", "toplevel-mismatch"} {
		t.Run(failure, func(t *testing.T) {
			s, f := fakeScanner(t, "bundles")
			switch failure {
			case "symlink":
				f.nodes["/synthetic/.git"] = metadata{Mode: os.ModeSymlink, UID: 501}
			case "foreign-uid":
				addFakeGitRepo(f, "/synthetic", 502)
			case "empty-git-dir":
				f.nodes["/synthetic/.git"] = metadata{Mode: os.ModeDir | 0700, UID: 501}
			case "bad-git-file":
				f.nodes["/synthetic/.git"] = metadata{Mode: 0600, UID: 501, Size: 16}
				f.contents["/synthetic/.git"] = "not-a-gitdir"
			default:
				addFakeGitRepo(f, "/synthetic", 501)
			}
			f.nodes["/enclosing"] = metadata{Mode: os.ModeDir | 0700, UID: 501, Dev: 99, Ino: 99}
			addFakeFile(f, "/synthetic/result.sql", metadata{UID: 501})
			calls := 0
			s.git.run = func(ctx context.Context, repo string, args []string, input []byte) (gitResult, error) {
				if args[0] == "rev-parse" && len(args) > 1 && args[1] == "--show-toplevel" {
					if failure == "toplevel-mismatch" {
						return gitResult{output: []byte("/enclosing\n"), code: 0}, nil
					}
					if failure == "timeout" {
						return gitResult{}, context.DeadlineExceeded
					}
					return gitResult{output: []byte("/synthetic\n"), code: 0}, nil
				}
				calls++
				phase := map[int]string{1: "ls-files", 2: "directory", 3: "common", 4: "ignore"}[calls]
				if phase == failure {
					return gitResult{}, errors.New("synthetic Git failure")
				}
				if failure == "timeout" {
					return gitResult{}, context.DeadlineExceeded
				}
				if failure == "nonzero" {
					return gitResult{output: nil, code: 128}, nil
				}
				if args[0] == "ls-files" {
					if failure == "malformed" {
						return gitResult{output: []byte("missing-nul"), code: 0}, nil
					}
					return gitResult{output: nil, code: 0}, nil
				}
				if args[0] == "rev-parse" {
					if failure == "malformed-directory" {
						return gitResult{output: []byte("relative"), code: 0}, nil
					}
					if failure == "linked" && calls == 3 {
						return gitResult{output: []byte("/common/.git\n"), code: 0}, nil
					}
					return gitResult{output: []byte("/synthetic/.git\n"), code: 0}, nil
				}
				return gitResult{output: nil, code: 1}, nil
			}
			inv, e := s.run("/state")
			if e != nil {
				t.Fatal(e)
			}
			b := onlyBundle(t, inv)
			if failure == "linked" {
				if !flag(b["protected"]) || !flag(b["complete"]) || !strings.Contains(encoded(t, b["protection_reasons"]), "Git linked worktree") {
					t.Fatal(encoded(t, b))
				}
			} else {
				if zero(obj(b["git"])["unknown"]) || flag(b["complete"]) || !zero(obj(b["git"])["untracked"]) {
					t.Fatal(encoded(t, b))
				}
				if (failure == "symlink" || failure == "foreign-uid" || failure == "empty-git-dir" || failure == "bad-git-file") && calls != 0 {
					t.Fatal("unsafe Git spawned")
				}
			}
		})
	}
}
func TestGitNestedNearestAndRemainingBudget(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	addFakeGitRepo(f, "/synthetic", 501)
	addFakeGitRepo(f, "/synthetic/nested", 501)
	for p, want := range map[string]string{"/synthetic/task/sub": "/synthetic", "/synthetic/nested/task": "/synthetic/nested", "/outside": ""} {
		repo, e := s.git.nearest(p)
		if e != nil || repo != want {
			t.Fatal(p, repo, e)
		}
	}
	s.git.now = func() time.Time { return s.begin.Add(89900 * time.Millisecond) }
	s.git.run = func(ctx context.Context, repo string, args []string, b []byte) (gitResult, error) {
		d, _ := ctx.Deadline()
		if time.Until(d) > 110*time.Millisecond {
			t.Fatal("remaining budget ignored")
		}
		return gitResult{}, nil
	}
	if _, e := s.git.command("/synthetic", []string{"ls-files", "--cached", "-z"}, nil); e != nil {
		t.Fatal(e)
	}
	s.git.now = func() time.Time { return s.begin.Add(90 * time.Second) }
	s.git.run = func(context.Context, string, []string, []byte) (gitResult, error) {
		t.Fatal("spawned past budget")
		return gitResult{}, nil
	}
	if _, e := s.git.command("/synthetic", nil, nil); e == nil {
		t.Fatal("deadline ignored")
	}
}
func TestGitCancellationPropagatesNotUnknown(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	addFakeGitRepo(f, "/synthetic", 501)
	addFakeFile(f, "/synthetic/output.sql", metadata{UID: 501})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.ctx = ctx
	s.git.ctx = ctx
	s.git.run = func(child context.Context, _ string, _ []string, _ []byte) (gitResult, error) {
		cancel()
		<-child.Done()
		return gitResult{}, child.Err()
	}
	if inv, e := s.run("/state"); !errors.Is(e, context.Canceled) || inv != nil {
		t.Fatal(inv, e)
	}
}

func TestSystemGitRejectsOversizedStdout(t *testing.T) {
	f := newFixture(t)
	payload := filepath.Join(f.base, "output")
	f.write(payload, "ok")
	git := filepath.Join(f.base, "git")
	f.write(git, "#!/bin/sh\nexec /bin/cat \"$AID_TEST_GIT_OUTPUT\"\n")
	if err := os.Chmod(git, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.base)
	t.Setenv("AID_TEST_GIT_OUTPUT", payload)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if got, err := systemGit(ctx, f.root, nil, nil); err != nil || got.code != 0 || string(got.output) != "ok" {
		t.Fatal("small fixture output was refused", err)
	}
	if err := os.Truncate(payload, gitOutputLimit+1); err != nil {
		t.Fatal(err)
	}
	if got, err := systemGit(ctx, f.root, nil, nil); !errors.Is(err, errGitOutputLimit) || len(got.output) != 0 {
		t.Fatalf("oversized Git output delivered %d bytes, error %v", len(got.output), err)
	}
}

func TestSystemGitStripsOverrideEnvVars(t *testing.T) {
	f := newFixture(t)
	git := filepath.Join(f.base, "git")
	f.write(git, "#!/bin/sh\nenv\n")
	if err := os.Chmod(git, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.base+":/usr/bin:/bin")
	t.Setenv("GIT_DIR", "/poison/git-dir")
	t.Setenv("GIT_WORK_TREE", "/poison/work-tree")
	t.Setenv("GIT_INDEX_FILE", "/poison/index")
	t.Setenv("GIT_COMMON_DIR", "/poison/common")
	t.Setenv("GIT_OBJECT_DIRECTORY", "/poison/objects")
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", "/poison/alt")
	t.Setenv("GIT_NAMESPACE", "poison")
	t.Setenv("GIT_SUPER_PREFIX", "poison/")
	t.Setenv("GIT_CEILING_DIRECTORIES", "/poison")
	t.Setenv("GIT_DISCOVERY_ACROSS_FILESYSTEM", "1")
	t.Setenv("GIT_CONFIG", "/poison/config")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.fsmonitor=true'")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.editor")
	t.Setenv("GIT_CONFIG_VALUE_0", "evil")
	t.Setenv("GIT_CONFIG_GLOBAL", "/poison/gitconfig")
	t.Setenv("GIT_CONFIG_SYSTEM", "/poison/systemconfig")
	t.Setenv("GIT_TRACE", "1")
	t.Setenv("GIT_SSH_COMMAND", "/poison/ssh")
	t.Setenv("GIT_ASKPASS", "/poison/askpass")
	t.Setenv("GIT_EXEC_PATH", "/poison/exec")
	t.Setenv("GIT_OPTIONAL_LOCKS", "1")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := systemGit(ctx, f.root, []string{"status"}, nil)
	if err != nil || res.code != 0 {
		t.Fatalf("systemGit failed: %v %d", err, res.code)
	}
	out := string(res.output)
	for _, forbidden := range []string{
		"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_COMMON_DIR=",
		"GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=", "GIT_NAMESPACE=",
		"GIT_SUPER_PREFIX=", "GIT_CEILING_DIRECTORIES=/poison", "GIT_DISCOVERY_ACROSS_FILESYSTEM=",
		"GIT_CONFIG=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT=",
		"GIT_CONFIG_KEY_0=", "GIT_CONFIG_VALUE_0=", "GIT_CONFIG_GLOBAL=", "GIT_CONFIG_SYSTEM=",
		"GIT_TRACE=", "GIT_SSH_COMMAND=", "GIT_ASKPASS=", "GIT_EXEC_PATH=", "GIT_OPTIONAL_LOCKS=1",
	} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("leaked Git override env %q in:\n%s", forbidden, out)
		}
	}
	if !strings.Contains(out, "GIT_OPTIONAL_LOCKS=0") {
		t.Fatalf("missing GIT_OPTIONAL_LOCKS=0 in:\n%s", out)
	}
	wantCeiling := "GIT_CEILING_DIRECTORIES=" + filepath.Dir(f.root)
	if !strings.Contains(out, wantCeiling) {
		t.Fatalf("missing %q in:\n%s", wantCeiling, out)
	}
}

func TestGitCumulativePerRepoBudget(t *testing.T) {
	s, f := fakeScanner(t, "bundles")
	addFakeGitRepo(f, "/synthetic", 501)
	now := s.begin
	s.git.now = func() time.Time { return now }
	calls := 0
	s.git.run = func(ctx context.Context, repo string, args []string, input []byte) (gitResult, error) {
		calls++
		if calls == 1 {
			now = now.Add(6 * time.Second)
		} else {
			now = now.Add(4 * time.Second)
		}
		return gitResult{output: nil, code: 0}, nil
	}
	if _, err := s.git.command("/synthetic", []string{"ls-files", "--others", "-z"}, nil); err != nil {
		t.Fatalf("first call failed: %v", err)
	}
	if _, err := s.git.command("/synthetic", []string{"ls-files", "--cached", "-z"}, nil); err != nil {
		t.Fatalf("second call failed: %v", err)
	}
	if _, err := s.git.command("/synthetic", []string{"rev-parse", "--absolute-git-dir"}, nil); err == nil || !strings.Contains(err.Error(), "per-repository time budget") {
		t.Fatalf("expected cumulative per-repo budget refusal, got: %v", err)
	}
	if calls != 2 {
		t.Fatalf("third call should not have spawned git, got %d calls", calls)
	}
}
