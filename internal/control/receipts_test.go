//go:build unix

package control

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jochenrieger/aid/internal/adapters"
)

func TestReceiptPurposeIsBackwardCompatible(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(filepath.Join(directory, receiptsName), 0700); err != nil {
		t.Fatal(err)
	}
	// A receipt written before the purpose and the DDEV name existed.
	old := `{"schema":"aid.control.receipt/v1","id":"en-old","run_id":"r-1","epoch":"e-1","next_revision":2,"stage":"owned","manager":"ddev","started_at":"2026-10-13T12:00:00Z","children":[],"root":"/synthetic/checkout","kind":"manager","record_key":"project:site@site","surface_id":"web"}`
	if err := os.WriteFile(receiptPath(directory, "en-old"), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	stored, err := readReceipt(directory, "en-old")
	if err != nil || stored.Purpose != purposeStart || stored.Name != "" || stored.Kind != kindManager {
		t.Fatalf("old receipt: %+v %v", stored, err)
	}
	// The manager decides the kind, whatever the origin.
	declared := Installed{ID: "en-new", Enrollment: Enrollment{Manager: ManagerDDEV, Root: "/synthetic/checkout", DDEV: &DDEVRecipe{Name: "synthetic-project"}}, source: &sourceSpec{ddev: &ddevSource{}}}
	if r := receiptOf(declared); r.Kind != kindManager || r.Name != "synthetic-project" || r.Purpose != purposeStart {
		t.Fatalf("declared DDEV receipt: %+v", r)
	}
	command := Installed{ID: "en-cmd", Enrollment: Enrollment{Manager: ManagerCommand}, source: &sourceSpec{}}
	if r := receiptOf(command); r.Kind != kindSession || r.Name != "" {
		t.Fatalf("declared command receipt: %+v", r)
	}
	if r := receiptOf(Installed{ID: "en-enrolled", Enrollment: Enrollment{Manager: ManagerCommand}}); r.Kind != kindGroup {
		t.Fatalf("enrolled command receipt: %+v", r)
	}
}

func TestReceiptIdentityMustAgreeWithItself(t *testing.T) {
	base := func() receipt {
		return receipt{ID: "en-a", RunID: "r-1", Epoch: "e-1", Stage: stageUnresolved, Manager: ManagerDDEV, Kind: kindManager, Root: "/synthetic/checkout",
			RecordKey: "project:site@site", SurfaceID: "web", Name: "synthetic-project", Engine: "engine-a", Containers: []string{strings.Repeat("a", 64)}}
	}
	if !base().consistent() {
		t.Fatal("a current manager receipt is inconsistent")
	}
	legacy := receipt{ID: "en-a", Stage: stageOwned, Manager: ManagerCommand}
	if !legacy.consistent() {
		t.Fatal("an earlier command receipt is inconsistent")
	}
	for label, change := range map[string]func(r *receipt){
		"unknown stage":                 func(r *receipt) { r.Stage = "done" },
		"unknown manager":               func(r *receipt) { r.Manager = "docker" },
		"manager as session":            func(r *receipt) { r.Kind = kindSession },
		"command with a name":           func(r *receipt) { r.Manager, r.Kind = ManagerCommand, kindGroup },
		"command with an engine":        func(r *receipt) { r.Manager, r.Kind, r.Name = ManagerCommand, kindGroup, "" },
		"unknown purpose":               func(r *receipt) { r.Purpose = "adopt" },
		"external without engine":       func(r *receipt) { r.Purpose, r.Engine = purposeExternalStop, "" },
		"external without a name":       func(r *receipt) { r.Purpose, r.Name = purposeExternalStop, "" },
		"external without a root":       func(r *receipt) { r.Purpose, r.Root = purposeExternalStop, "" },
		"relative root":                 func(r *receipt) { r.Root = "checkout" },
		"invalid name":                  func(r *receipt) { r.Name = "-x" },
		"control text":                  func(r *receipt) { r.Engine = "engine\x00a" },
		"empty container":               func(r *receipt) { r.Containers = []string{""} },
		"short container":               func(r *receipt) { r.Containers = []string{"abc"} },
		"uppercase container":           func(r *receipt) { r.Containers = []string{strings.Repeat("A", 64)} },
		"more containers than admitted": func(r *receipt) { r.Containers = containerSet(adapters.MaxContainers + 1) },
		"session child of manager":      func(r *receipt) { r.Children = []childReceipt{{Phase: "stop", PID: 1, Session: true}} },
		"child without process":         func(r *receipt) { r.Children = []childReceipt{{Phase: "stop"}} },
	} {
		r := base()
		change(&r)
		if r.consistent() {
			t.Errorf("%s: consistent", label)
		}
	}
}

func containerSet(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%064x", i)
	}
	return out
}

// Every container set the adapter admits is stored whole and read back; one
// larger than that is refused by the writer before it replaces anything, and
// is unreadable if it is found on disk.
func TestReceiptKeepsEveryAdmittedContainerSet(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(filepath.Join(directory, receiptsName), 0700); err != nil {
		t.Fatal(err)
	}
	stored := func(n int) receipt {
		return receipt{ID: "en-a", RunID: "x-1", Epoch: "e-1", Stage: stageAccepted, Manager: ManagerDDEV, Kind: kindManager, Root: "/synthetic/checkout",
			RecordKey: "project:site@site", SurfaceID: "web", Name: "synthetic-project", Purpose: purposeExternalStop, Engine: "engine-a", Containers: containerSet(n)}
	}
	for _, n := range []int{257, adapters.MaxContainers} {
		if err := writeReceipt(directory, stored(n)); err != nil {
			t.Fatalf("%d containers: write: %v", n, err)
		}
		back, err := readReceipt(directory, "en-a")
		if err != nil || len(back.Containers) != n || back.Containers[n-1] != fmt.Sprintf("%064x", n-1) {
			t.Fatalf("%d containers: read back %d: %v", n, len(back.Containers), err)
		}
	}
	if err := writeReceipt(directory, stored(adapters.MaxContainers+1)); err == nil {
		t.Fatal("a receipt beyond the admission bound was written")
	}
	if back, err := readReceipt(directory, "en-a"); err != nil || len(back.Containers) != adapters.MaxContainers {
		t.Fatalf("the refused write replaced the receipt: %v", err)
	}
	over := stored(adapters.MaxContainers + 1)
	over.Schema = receiptSchema
	data, _ := json.Marshal(over)
	if err := os.WriteFile(receiptPath(directory, "en-a"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readReceipt(directory, "en-a"); err == nil {
		t.Fatal("a receipt beyond the admission bound was read")
	}
}

// The byte bound holds every consistent receipt: each other field at its
// own limit and in its widest encoding, beside the largest container set.
func TestReceiptByteBoundHoldsEveryConsistentReceipt(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(filepath.Join(directory, receiptsName), 0700); err != nil {
		t.Fatal(err)
	}
	wide := func(n int) string { return strings.Repeat("<", n) }
	children := make([]childReceipt, maxReceiptChildren)
	for i := range children {
		children[i] = childReceipt{Phase: wide(64), PID: 1 << 30, Start: 1 << 62, Group: true}
	}
	widest := receipt{ID: "en-a", RunID: "x-0123456789abcdef", Epoch: "e-0123456789abcdef", Revision: 1 << 62, Stage: stageUnresolved, Manager: ManagerDDEV, Kind: kindManager,
		StartedAt: "2026-10-14T12:00:00Z", Root: "/" + wide(1023), RecordKey: wide(200), SurfaceID: wide(100), Name: "synthetic-project", Purpose: purposeExternalStop,
		Engine: wide(128), Reason: wide(64), Pending: wide(64), Children: children, Containers: containerSet(adapters.MaxContainers)}
	if err := writeReceipt(directory, widest); err != nil {
		t.Fatalf("widest consistent receipt: %v", err)
	}
	if _, err := readReceipt(directory, "en-a"); err != nil {
		t.Fatalf("widest consistent receipt read: %v", err)
	}
}

func leafReceipt() receipt {
	return receipt{ID: "en-a", RunID: "x-1", Epoch: "e-1", Stage: stageAccepted, Manager: ManagerCommand, Kind: kindLeaf, Purpose: purposeExternalStop,
		Root: "/synthetic/checkout", RecordKey: "project:gallery@gallery", SurfaceID: "dev",
		Process: &processReceipt{PID: 4100, UID: 501, Start: 1700000000000001000, Version: 7, Unique: 41},
		Endpoints: []endpointReceipt{
			{URL: "http://localhost:39160", Key: "localhost:39160", Occupied: true, Family: "IPv4", Address: "127.0.0.1", Port: 39160},
			{URL: "http://[::1]:39162/ready", Key: "[::1]:39162", Port: 39162},
		}}
}

// An explicit command Stop stores exactly its process and endpoints, reads
// them back and agrees with itself; nothing else may carry them.
func TestLeafReceiptIsExactAndSelfConsistent(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(filepath.Join(directory, receiptsName), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(directory, leafReceipt()); err != nil {
		t.Fatalf("write: %v", err)
	}
	back, err := readReceipt(directory, "en-a")
	if err != nil || *back.Process != *leafReceipt().Process || len(back.Endpoints) != 2 || back.Endpoints[0] != leafReceipt().Endpoints[0] || back.Kind != kindLeaf {
		t.Fatalf("read back: %+v %v", back, err)
	}
	for label, change := range map[string]func(r *receipt){
		"leaf as a start":            func(r *receipt) { r.Purpose = purposeStart },
		"leaf of DDEV":               func(r *receipt) { r.Manager = ManagerDDEV },
		"session as external":        func(r *receipt) { r.Kind = kindSession },
		"no process":                 func(r *receipt) { r.Process = nil },
		"process 1":                  func(r *receipt) { r.Process.PID = 1 },
		"no unique identity":         func(r *receipt) { r.Process.Unique = 0 },
		"no start":                   func(r *receipt) { r.Process.Start = 0 },
		"no endpoints":               func(r *receipt) { r.Endpoints = nil },
		"no occupied endpoint":       func(r *receipt) { r.Endpoints = r.Endpoints[1:] },
		"too many endpoints":         func(r *receipt) { r.Endpoints = append(r.Endpoints, make([]endpointReceipt, maxReceiptEndpoints)...) },
		"no root":                    func(r *receipt) { r.Root = "" },
		"a child":                    func(r *receipt) { r.Children = []childReceipt{{Phase: "command", PID: 4100}} },
		"a pending spawn":            func(r *receipt) { r.Pending = "command" },
		"remote address":             func(r *receipt) { r.Endpoints[0].URL, r.Endpoints[0].Key = "http://192.0.2.1:39160", "192.0.2.1:39160" },
		"port disagrees":             func(r *receipt) { r.Endpoints[0].Port = 39161 },
		"padded port disagrees":      func(r *receipt) { r.Endpoints[0].URL, r.Endpoints[0].Port = "http://localhost:039160", 39161 },
		"padded port out of range":   func(r *receipt) { r.Endpoints[0].URL, r.Endpoints[0].Port = "http://localhost:065536", 65536 },
		"default port disagrees":     func(r *receipt) { r.Endpoints[0].URL, r.Endpoints[0].Port = "http://localhost/", 8080 },
		"pinned to a remote address": func(r *receipt) { r.Endpoints[0].Address = "192.0.2.1" },
		"family disagrees":           func(r *receipt) { r.Endpoints[0].Family = "IPv6" },
		"mapped address":             func(r *receipt) { r.Endpoints[0].Family, r.Endpoints[0].Address = "IPv6", "::ffff:127.0.0.1" },
		"vacant with a listener":     func(r *receipt) { r.Endpoints[1].Address = "::1" },
		"control text in a key":      func(r *receipt) { r.Endpoints[0].Key = "localhost\x00" },
		"process on a session": func(r *receipt) {
			r.Purpose, r.Kind = purposeStart, kindSession
		},
		"endpoints on a manager run": func(r *receipt) {
			r.Manager, r.Kind, r.Purpose, r.Name, r.Engine, r.Process = ManagerDDEV, kindManager, purposeExternalStop, "synthetic-project", "engine-a", nil
		},
	} {
		r := leafReceipt()
		r.Process = &processReceipt{}
		*r.Process = *leafReceipt().Process
		change(&r)
		if r.consistent() {
			t.Errorf("%s: consistent", label)
		}
		if writeReceipt(directory, r) == nil {
			t.Errorf("%s: written", label)
		}
	}
	// A port is compared by its number: a padded spelling and the scheme
	// defaults name the listener, and the URL stays as declared.
	for url, port := range map[string]int{"http://localhost:039160": 39160, "http://127.0.0.1:00080/": 80, "http://localhost/": 80, "https://[::1]/ready": 443} {
		r := leafReceipt()
		r.Endpoints[0].URL, r.Endpoints[0].Port = url, port
		if !r.consistent() {
			t.Errorf("%s with port %d: inconsistent", url, port)
		}
	}
	// The earlier command receipts stay readable.
	for _, kind := range []string{"", kindGroup, kindSession} {
		if r := (receipt{ID: "en-a", Stage: stageOwned, Manager: ManagerCommand, Kind: kind, Root: "/synthetic/checkout"}); !r.consistent() {
			t.Errorf("command receipt of kind %q is inconsistent", kind)
		}
	}
}

// The byte bound also holds the widest consistent leaf receipt.
func TestReceiptByteBoundHoldsTheWidestLeafReceipt(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(filepath.Join(directory, receiptsName), 0700); err != nil {
		t.Fatal(err)
	}
	wide := func(n int) string { return strings.Repeat("<", n) }
	widest := leafReceipt()
	widest.Revision, widest.Stage, widest.StartedAt = 1<<62, stageUnresolved, "2026-10-14T12:00:00Z"
	widest.Root, widest.RecordKey, widest.SurfaceID, widest.Reason = "/"+wide(1023), wide(200), wide(100), wide(64)
	widest.Process = &processReceipt{PID: 1 << 30, UID: 1 << 31, Start: -1 << 62, Version: -1 << 31, Unique: 1<<64 - 1}
	path := "/" + strings.Repeat("%3C", 160)
	widest.Endpoints = nil
	for i := 0; i < maxReceiptEndpoints; i++ {
		url := fmt.Sprintf("http://localhost:6553%d%s", i%6, path)
		widest.Endpoints = append(widest.Endpoints, endpointReceipt{URL: url, Key: wide(300), Occupied: true, Family: "IPv6", Address: "::1", Port: 65530 + i%6})
	}
	if err := writeReceipt(directory, widest); err != nil {
		t.Fatalf("widest leaf receipt: %v", err)
	}
	if _, err := readReceipt(directory, "en-a"); err != nil {
		t.Fatalf("widest leaf receipt read: %v", err)
	}
}
