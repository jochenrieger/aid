package toolavailability

import (
	"io/fs"
	"path/filepath"
	"testing"
)

func synthetic(entries map[string]fs.FileMode, links map[string]string) Metadata {
	stat := func(path string) (fs.FileMode, error) {
		if target, ok := links[path]; ok {
			path = target
		}
		if mode, ok := entries[path]; ok {
			return mode, nil
		}
		return 0, fs.ErrNotExist
	}
	return Metadata{Stat: stat, Lstat: func(path string) (fs.FileMode, error) {
		if _, ok := links[path]; ok {
			return fs.ModeSymlink | 0755, nil
		}
		return stat(path)
	}, Readlink: func(path string) (string, error) {
		if target, ok := links[path]; ok {
			return target, nil
		}
		return "", fs.ErrNotExist
	}}
}

func TestDeveloperFrontendsRequireMatchingSelectedExecutable(t *testing.T) {
	for _, name := range []string{"git", "python3"} {
		for _, selection := range []string{"absent", "empty", "missing", "wrong-tool", "not-executable", "complete", "xcode", "override", "override-app", "override-missing", "back-to-shim"} {
			t.Run(name+"/"+selection, func(t *testing.T) {
				frontend := "/usr/bin/" + name
				fallback := "/Library/Developer/CommandLineTools"
				entries := map[string]fs.FileMode{frontend: 0755}
				links := map[string]string{}
				override := ""
				if selection != "absent" {
					entries[fallback] = fs.ModeDir | 0755
				}
				selected := fallback
				switch selection {
				case "missing", "xcode":
					links["/var/db/xcode_select_link"] = "/selected"
					selected = "/selected"
					entries[filepath.Join(fallback, "usr/bin", name)] = 0755
				case "override", "override-app", "override-missing":
					override = "/override"
					selected = override
					if selection == "override-app" {
						override = "/Xcode.app"
						selected = override + "/Contents/Developer"
					}
					entries[filepath.Join(fallback, "usr/bin", name)] = 0755
				}
				switch selection {
				case "complete", "override", "override-app", "back-to-shim":
					entries[selected] = fs.ModeDir | 0755
					entries[filepath.Join(selected, "usr/bin", name)] = 0755
				case "xcode":
					entries[selected] = fs.ModeDir | 0755
					entries[filepath.Join(selected, "Toolchains/XcodeDefault.xctoolchain/usr/bin", name)] = 0755
				case "wrong-tool":
					entries[filepath.Join(selected, "usr/bin", "clang")] = 0755
				case "not-executable":
					entries[filepath.Join(selected, "usr/bin", name)] = 0644
				}
				if selection == "back-to-shim" {
					links[filepath.Join(selected, "usr/bin", name)] = frontend
				}
				m := synthetic(entries, links)
				want := selection == "complete" || selection == "xcode" || selection == "override" || selection == "override-app"
				if got := m.Available(frontend, override); got != want {
					t.Fatalf("available=%t, want %t", got, want)
				}
			})
		}
	}
}

func TestAliasesCannotBypassDeveloperFrontendGuard(t *testing.T) {
	for _, alias := range []string{"file", "parent", "relative", "cycle"} {
		t.Run(alias, func(t *testing.T) {
			entries := map[string]fs.FileMode{"/usr/bin/git": 0755, "/alias/git": 0755}
			links := map[string]string{}
			switch alias {
			case "file":
				links["/alias/git"] = "/usr/bin/git"
			case "parent":
				links["/alias"] = "/usr/bin"
			case "relative":
				links["/alias/git"] = "../usr/bin/git"
			case "cycle":
				links["/alias/git"] = "/alias/git"
			}
			m := synthetic(entries, links)
			if m.Available("/alias/git", "") {
				t.Fatal("unbacked frontend alias accepted")
			}
		})
	}
	entries := map[string]fs.FileMode{"/tools/git": 0755}
	if !synthetic(entries, nil).Available("/tools/git", "") {
		t.Fatal("ordinary executable depends on developer tools")
	}
}
