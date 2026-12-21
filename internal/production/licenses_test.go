package production

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreparedBundleCarriesLicensesAndVerifiesForInstallation(t *testing.T) {
	nativeExportAvailable(t)
	w := newWorld(t)
	sourceFixture(t, w)
	output := filepath.Join(w.base, "licensed-export")
	if err := w.op.Prepare(t.Context(), output); err != nil {
		t.Fatal(err)
	}
	for _, name := range licenseFiles {
		info, err := os.Lstat(filepath.Join(output, name))
		if err != nil || info.Mode() != 0644 || !bytes.Equal(w.bytes(filepath.Join(output, name)), w.bytes(filepath.Join(w.h.Root, name))) {
			t.Fatalf("exported %s differs from the checkout: %v", name, err)
		}
	}
	// prepareRelease is what `aid setup --bundle` runs before any activation.
	mkdir(t, w.h.Paths.Runtime, 0700)
	mkdir(t, w.h.Paths.Releases(), 0700)
	release, _, err := w.op.prepareRelease(context.Background(), Options{Bundle: output})
	if err != nil {
		t.Fatal("bundle with license files was refused:", err)
	}
	if exists(filepath.Join(release, "THIRD_PARTY_LICENSES")) {
		t.Fatal("unlisted file was copied into the installed release")
	}

	put(t, filepath.Join(output, "bin", "THIRD_PARTY_LICENSES"), []byte("misplaced"), 0644)
	if _, err := w.op.verifyBundle(context.Background(), output); err == nil {
		t.Fatal("license file name was accepted outside the bundle root")
	}
}

func TestPrepareRefusesACheckoutWithoutLicenses(t *testing.T) {
	nativeExportAvailable(t)
	for _, name := range licenseFiles {
		w := newWorld(t)
		sourceFixture(t, w)
		if err := os.Remove(filepath.Join(w.h.Root, name)); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(w.base, "export")
		if err := w.op.Prepare(t.Context(), output); err == nil || !strings.Contains(err.Error(), name) || exists(output) {
			t.Fatalf("export without %s: %v", name, err)
		}
	}
}

// Every module in go.mod needs a section with its exact version and the license
// files it ships, and no section may outlive its module.
func TestThirdPartyLicensesMatchGoModules(t *testing.T) {
	data, err := os.ReadFile("../../THIRD_PARTY_LICENSES")
	if err != nil {
		t.Fatal(err)
	}
	normalize := func(s string) string {
		lines := strings.Split(s, "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " \t\r")
		}
		return strings.Trim(strings.Join(lines, "\n"), "\n")
	}
	const standard = "Go standard library and runtime"
	sections := map[string]string{}
	for _, part := range strings.Split("\n"+string(data), "\n## ")[1:] {
		heading, body, _ := strings.Cut(part, "\n")
		if _, duplicate := sections[heading]; duplicate {
			t.Errorf("duplicate section %q", heading)
		}
		sections[heading] = body
	}

	// go test puts its own toolchain first on PATH.
	list := exec.Command("go", "list", "-m", "-f", "{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}", "all")
	list.Dir = "../.."
	output, err := list.Output()
	if err != nil {
		t.Fatal("go list:", err)
	}
	directories := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		heading, directory, _ := strings.Cut(line, "\t")
		directories[heading] = directory
	}
	goMod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{standard: true}
	inRequire := false
	for _, line := range strings.Split(string(goMod), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == "require" && fields[1] == "(":
			inRequire = true
		case len(fields) == 1 && fields[0] == ")":
			inRequire = false
		case len(fields) == 3 && fields[0] == "require":
			want[fields[1]+" "+fields[2]] = true
		case inRequire && len(fields) == 2:
			want[fields[0]+" "+fields[1]] = true
		}
	}
	if len(want) < 2 {
		t.Fatal("no requirements found in go.mod")
	}
	for heading := range sections {
		if !want[heading] {
			t.Errorf("THIRD_PARTY_LICENSES section %q has no matching requirement in go.mod", heading)
		}
	}
	for heading := range want {
		body, ok := sections[heading]
		if !ok {
			t.Errorf("THIRD_PARTY_LICENSES has no section %q", heading)
			continue
		}
		if heading == standard {
			if !strings.Contains(body, "Copyright 2009 The Go Authors.") {
				t.Error("the Go license text is missing")
			}
			continue
		}
		if directories[heading] == "" {
			t.Errorf("module source of %s is unavailable", heading)
			continue
		}
		found := false
		for _, pattern := range []string{"LICENSE*", "LICENCE*", "COPYING*", "NOTICE*", "ATTRIB*", "PATENTS*"} {
			files, _ := filepath.Glob(filepath.Join(directories[heading], pattern))
			for _, file := range files {
				found = true
				text, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(normalize(body), normalize(string(text))) {
					t.Errorf("section %q does not contain the module's %s", heading, filepath.Base(file))
				}
			}
		}
		if !found {
			t.Errorf("%s ships no recognized license file", heading)
		}
	}
}
