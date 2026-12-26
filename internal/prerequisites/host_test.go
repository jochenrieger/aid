package prerequisites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const plistHeader = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
`

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadDefinitionReturnsOnlyProgramArgumentStrings(t *testing.T) {
	system := NewSystem()
	path := writeFile(t, "job.plist", plistHeader+`<dict>
	<key>Label</key><string>local.aid.dashboard</string>
	<key>ProgramArguments</key>
	<array><string>/usr/bin/env</string><string>-i</string><string>PATH=/a&amp;b</string></array>
	<key>RunAtLoad</key><true/>
</dict></plist>`)
	args, err := system.ReadDefinition(path)
	if err != nil || strings.Join(args, "|") != "/usr/bin/env|-i|PATH=/a&b" {
		t.Fatal(args, err)
	}
	for name, content := range map[string]string{
		"mixed.plist":     plistHeader + `<dict><key>ProgramArguments</key><array><string>a</string><integer>1</integer></array></dict></plist>`,
		"missing.plist":   plistHeader + `<dict><key>Label</key><string>x</string></dict></plist>`,
		"malformed.plist": plistHeader + `<dict><key>ProgramArguments</key><array><string>a</array>`,
		"large.plist":     plistHeader + strings.Repeat(" ", plistLimit),
	} {
		if _, err := system.ReadDefinition(writeFile(t, name, content)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	link := filepath.Join(t.TempDir(), "link.plist")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := system.ReadDefinition(link); err == nil {
		t.Fatal("a linked definition is followed")
	}
}

func TestReadDefinitionRejectsAmbiguousOrIncompletePlists(t *testing.T) {
	args := `<key>ProgramArguments</key><array><string>/usr/bin/env</string><string>-i</string><string>PATH=/tools</string></array>`
	for name, content := range map[string]string{
		"duplicate arguments":       plistHeader + `<dict>` + args + args + `</dict></plist>`,
		"duplicate other key":       plistHeader + `<dict>` + args + `<key>Label</key><string>a</string><key>Label</key><string>b</string></dict></plist>`,
		"nested shadow before root": plistHeader + `<dict><key>Other</key><dict>` + args + `</dict>` + args + `</dict></plist>`,
		"nested shadow only":        plistHeader + `<dict><key>Other</key><dict>` + args + `</dict></dict></plist>`,
		"string arguments":          plistHeader + `<dict><key>ProgramArguments</key><string>/usr/bin/env</string></dict></plist>`,
		"non plist root":            `<other><dict>` + args + `</dict></other>`,
		"non dict root":             plistHeader + `<array><dict>` + args + `</dict></array></plist>`,
		"malformed tail":            plistHeader + `<dict>` + args + `<key>Broken</key><string>x</dict></plist>`,
		"missing value":             plistHeader + `<dict>` + args + `<key>Broken</key></dict></plist>`,
		"extra root":                plistHeader + `<dict>` + args + `</dict></plist><plist><dict/></plist>`,
		"trailing text":             plistHeader + `<dict>` + args + `</dict></plist>unexpected`,
		"trailing directive":        plistHeader + `<dict>` + args + `</dict></plist><!DOCTYPE plist SYSTEM "file:///not-read">`,
		"internal entity":           `<!DOCTYPE plist [<!ENTITY path "PATH=/tools">]><plist><dict>` + args + `</dict></plist>`,
		"external entity":           `<!DOCTYPE plist SYSTEM "file:///not-read"><plist><dict><key>ProgramArguments</key><array><string>&path;</string></array></dict></plist>`,
		"nested string element":     plistHeader + `<dict><key>ProgramArguments</key><array><string><string>PATH=/tools</string></string></array></dict></plist>`,
		"namespaced key":            plistHeader + `<dict><key xmlns="urn:other">ProgramArguments</key><array><string>a</string></array></dict></plist>`,
		"deep unrelated value":      plistHeader + `<dict>` + args + `<key>Deep</key>` + strings.Repeat(`<array>`, 33) + strings.Repeat(`</array>`, 33) + `</dict></plist>`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewSystem().ReadDefinition(writeFile(t, "job.plist", content)); err == nil {
				t.Fatal("accepted an ambiguous or incomplete definition")
			}
		})
	}
}

func TestReadDefinitionAcceptsOrdinaryLaunchAgentShapes(t *testing.T) {
	content := plistHeader + `<dict>
	<key>ProgramArguments</key><array><string>/usr/bin/env</string><string>-i</string><string>PATH=/tools</string></array>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>RunAtLoad</key><true/><key>ThrottleInterval</key><integer>60</integer>
	<key>EnvironmentVariables</key><dict><key>LANG</key><string>en_US.UTF-8</string></dict>
	<key>WorkingDirectory</key><string>/runtime/release</string>
	</dict></plist><!-- a legal trailing comment -->`
	if args, err := NewSystem().ReadDefinition(writeFile(t, "job.plist", content)); err != nil || len(args) != 3 || args[2] != "PATH=/tools" {
		t.Fatal(args, err)
	}
}

func TestMacOSVersionReadsOnlyAWellFormedProductVersion(t *testing.T) {
	system := NewSystem()
	system.systemVersion = writeFile(t, "SystemVersion.plist", plistHeader+`<dict><key>ProductName</key><string>macOS</string><key>ProductVersion</key><string>26.0.1</string><key>BuildDate</key><date>2026-01-01T00:00:00Z</date><key>Extra</key><array><integer>1</integer><real>2.5</real><data>AA==</data><true/></array></dict></plist>`)
	if version, err := system.MacOSVersion(); err != nil || version != "26.0.1" {
		t.Fatal(version, err)
	}
	system.systemVersion = writeFile(t, "SystemVersion.plist", plistHeader+`<dict><key>ProductVersion</key><string>26; private</string></dict></plist>`)
	if _, err := system.MacOSVersion(); err == nil {
		t.Fatal("an odd version string is accepted")
	}
}

func TestMacOSVersionRequiresASingleRootString(t *testing.T) {
	for _, body := range []string{
		`<key>ProductVersion</key><array><string>26.0</string></array>`,
		`<key>ProductVersion</key><real>15.0</real>`,
		`<key>ProductVersion</key><integer>15</integer>`,
		`<key>ProductVersion</key><string>26.0</string><key>ProductVersion</key><string>27.0</string>`,
		`<key>Other</key><dict><key>ProductVersion</key><string>26.0</string></dict>`,
	} {
		system := NewSystem()
		system.systemVersion = writeFile(t, "SystemVersion.plist", plistHeader+`<dict>`+body+`</dict></plist>`)
		if _, err := system.MacOSVersion(); err == nil {
			t.Fatal("accepted non-root, duplicate or non-string ProductVersion", body)
		}
	}
}

func TestEntryOfReportsKindsAndOwner(t *testing.T) {
	system := NewSystem()
	base := t.TempDir()
	entry, err := system.Lstat(base)
	if err != nil || entry.Kind != Directory {
		t.Fatal(entry, err)
	}
	if runtime.GOOS != "windows" && (!entry.OwnerKnown || int(entry.Owner) != os.Getuid()) {
		t.Fatal("the owner is not read", entry)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if entry, _ := system.Lstat(link); entry.Kind != Symlink {
		t.Fatal("Lstat follows a link")
	}
	if entry, _ := system.Stat(link); entry.Kind != Directory {
		t.Fatal("Stat does not follow a link")
	}
}

// TestMain doubles as the child of the Probe tests. Probe passes no environment
// through, so the mode travels as an argument; a test may not call os.Exit.
func TestMain(m *testing.M) {
	probeHelper()
	os.Exit(m.Run())
}

func probeHelper() {
	mode := ""
	for i, arg := range os.Args {
		if arg == "--probe-helper" && i+1 < len(os.Args) {
			mode = os.Args[i+1]
		}
	}
	switch mode {
	case "":
		return
	case "chatty":
		wd, _ := os.Getwd()
		fmt.Printf("version 1.2.3 %s %d\n", wd, len(os.Environ()))
		fmt.Fprint(os.Stderr, "secret on stderr")
		fmt.Print(strings.Repeat("x", 1<<20))
	case "sleep":
		time.Sleep(time.Minute)
	case "fail":
		fmt.Println("version 9")
		os.Exit(3)
	}
	os.Exit(0)
}

func TestProbeIsBoundedAndSanitized(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the probe targets Unix executables")
	}
	system := NewSystem()
	system.timeout = 2 * time.Second
	helper := func(mode string) (string, error) {
		return system.Probe(context.Background(), os.Args[0], "--probe-helper", mode)
	}
	line, err := helper("chatty")
	if err != nil || !strings.HasPrefix(line, "version 1.2.3 / 3") || len(line) > probeLine || strings.Contains(line, "secret") {
		t.Fatal(line, err)
	}
	if _, err := helper("fail"); !errors.Is(err, ErrProbeFailed) {
		t.Fatal("a failing probe is accepted", err)
	}
	system.timeout = 200 * time.Millisecond
	started := time.Now()
	if _, err := helper("sleep"); !errors.Is(err, ErrProbeTimeout) || time.Since(started) > 5*time.Second {
		t.Fatal("the timeout does not bound the probe", err)
	}
	if _, err := system.Probe(context.Background(), "relative/tool", "--version"); !errors.Is(err, ErrProbeFailed) {
		t.Fatal("a relative executable is run")
	}
}

func TestProbeOutputStaysBoundedThroughCopy(t *testing.T) {
	output := &boundedBuffer{limit: 8}
	if n, err := io.Copy(output, strings.NewReader(strings.Repeat("x", 100))); err != nil || n != 100 || output.buffer.Len() != 8 {
		t.Fatal("io.Copy bypassed the limit", n, err, output.buffer.Len())
	}
}

func TestDoctorReadsV4DashboardArguments(t *testing.T) {
	content := plistHeader + `<dict>
    <key>AIDDefinitionVersion</key><integer>4</integer>
    <key>ProgramArguments</key><array><string>/usr/bin/env</string><string>-i</string><string>/runtime/definitions/dashboard</string><string>launch</string></array>
    <key>AIDArguments</key><array><string>/usr/bin/env</string><string>-i</string><string>PATH=/opt/tools/bin:/usr/bin</string><string>/release/bin/dashboard</string><string>serve</string><string>--port</string><string>43140</string><string>--launchd-socket</string><string>Listeners</string></array>
    </dict></plist>`
	args, err := NewSystem().ReadDefinition(writeFile(t, "job.plist", content))
	if err != nil || flagValue(args, "--port") != "43140" {
		t.Fatal(args, err)
	}
	host := installedMac()
	host.Definitions[home+"/Library/LaunchAgents/"+DashboardLabel+".plist"] = args
	in := inspection{host: host, ctx: t.Context()}
	paths, _ := in.searchPath()
	if strings.Join(paths, ":") != "/opt/tools/bin:/usr/bin" {
		t.Fatal(paths)
	}
}
