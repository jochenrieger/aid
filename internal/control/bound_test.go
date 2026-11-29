//go:build unix

package control

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/jochenrieger/aid/internal/platform"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/work"
)

const boundTestContext = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const boundOtherContext = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type boundSource struct {
	mu        sync.Mutex
	proof     string
	reads     int
	records   []Installed
	onResolve func()
	refused   bool
}

func (s *boundSource) SourceContext() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proof, !s.refused && work.ValidContext(s.proof)
}
func (s *boundSource) Resolve() ([]Installed, error) {
	s.mu.Lock()
	s.reads++
	hook := s.onResolve
	records := append([]Installed{}, s.records...)
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return records, nil
}
func (s *boundSource) refuse()    { s.mu.Lock(); defer s.mu.Unlock(); s.refused = true }
func (s *boundSource) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.reads }

func TestBoundRequestsStrictExactMembers(t *testing.T) {
	action := `{"id":"en-one","action":"start","epoch":"e-one","revision":0,"run_id":""}`
	valid := []string{`{"v":1,"op":"view"}`, `{"v":1,"op":"shutdown","stop_runs":false}`, `{"v":1,"op":"view-bound","context":"` + boundTestContext + `"}`, `{"v":1,"op":"act-bound","context":"` + boundTestContext + `","action":` + action + `}`, `{"v":1,"op":"reconcile-bound","context":"` + boundTestContext + `","id":"en-one"}`}
	for _, raw := range valid {
		if _, ok := decodeRequest([]byte(raw)); !ok {
			t.Fatal("valid request refused", raw)
		}
	}
	invalid := []string{
		`{"v":1,"v":1,"op":"view"}`, `{"v":1,"op":"view"} {}`, `{"v":1,"op":"view","stop_runs":false}`, `{"v":1,"op":"view","id":""}`, `{"v":1,"op":"view","action":null}`, `{"v":1,"op":"view","context":"` + boundTestContext + `"}`,
		`{"v":1,"op":"view-bound"}`, `{"v":1,"op":"view-bound","context":null}`, `{"v":1,"op":"view-bound","context":"` + strings.ToUpper(boundTestContext) + `"}`, `{"v":1,"op":"view-bound","context":"` + boundTestContext + `","context":"` + boundTestContext + `"}`, `{"v":1,"op":"view-bound","context":"` + boundTestContext + `","stop_runs":false}`,
		`{"v":1,"op":"act-bound","context":"` + boundTestContext + `","action":` + strings.Replace(action, `"revision":0`, `"revision":0,"revision":1`, 1) + `}`,
		`{"v":1,"op":"act-bound","context":"` + boundTestContext + `","action":` + strings.Replace(action, `"run_id":""`, `"run_id":null`, 1) + `}`,
		`{"v":1,"op":"act-bound","context":"` + boundTestContext + `","action":` + strings.Replace(action, `"revision":0`, `"revision":0,"extra":false`, 1) + `}`,
		`{"v":1,"op":"reconcile-bound","context":"` + boundTestContext + `","id":"en-one","action":null}`,
		`{"v":null,"op":"view"}`, `{"v":1,"op":"shutdown","stop_runs":null}`,
	}
	for _, raw := range invalid {
		if _, ok := decodeRequest([]byte(raw)); ok {
			t.Fatal("malformed request accepted", raw)
		}
	}
}

func TestBoundSupervisorMismatchNonePacingAndMutationAdmission(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	s := h.supervise()
	if e, proof := s.ViewBound(t.Context(), work.NoneContext()); proof != work.NoneContext() || e.Epoch != s.epoch || len(e.Enrollments) != 0 {
		t.Fatal("none not proved empty", e, proof)
	}
	source := &boundSource{proof: boundTestContext, records: []Installed{s.entries[id].record}}
	s.config.Source = source
	if e, p := s.ViewBound(t.Context(), boundOtherContext); p != "" || e.Epoch != "" || len(e.Enrollments) != 0 || source.count() != 0 {
		t.Fatal("mismatch refreshed source", e, p)
	}
	e, p := s.ViewBound(t.Context(), boundTestContext)
	if p != boundTestContext || len(e.Enrollments) != 1 {
		t.Fatal(e, p)
	}
	reads := source.count()
	s.ViewBound(t.Context(), boundTestContext)
	if source.count() != reads {
		t.Fatal("paced view reread declarations")
	}
	item := e.Enrollments[0]
	action := Action{ID: id, Action: ActionStart, Epoch: e.Epoch, Revision: item.Revision, RunID: item.RunID}
	// Drift observed on the forced resolution must prevent reservation/spawn.
	source.onResolve = source.refuse
	if e, p, err := s.ActBound(t.Context(), boundTestContext, action); err == nil || p != "" || e.Epoch != "" || len(e.Enrollments) != 0 || h.processes.count() != 0 || h.receiptExists(id) {
		t.Fatal("start admitted after forced-read drift", e, p, err)
	}
	// The proof check must precede the pacing early return and invalidate current.
	s.refreshSource(false)
	s.mu.Lock()
	current := len(s.current)
	failure := s.sourceFailure
	s.mu.Unlock()
	if current != 0 || failure == "" {
		t.Fatal("paced refresh reused unproved enrollments")
	}
	if e, p, err := s.ReconcileBound(t.Context(), boundTestContext, id); err == nil || p != "" || e.Epoch != "" {
		t.Fatal("reconcile admitted drift", e, p, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if e, p := s.ViewBound(t.Context(), boundTestContext); p != "" || e.Epoch != "" {
		t.Fatal("closed peer proved source", e, p)
	}
	hold, err := Hold(h.stateDir)
	if err != nil {
		t.Fatal("source refusal broke Hold", err)
	}
	hold.Close()
}

func TestBoundStopRefusesDriftButOwnedMaintenanceSettles(t *testing.T) {
	h := newHarness(t)
	id := h.enroll(h.commandEnrollment())
	s := h.supervise()
	source := &boundSource{proof: boundTestContext, records: []Installed{s.entries[id].record}}
	s.config.Source = source
	s.refreshSource(true)
	h.processes.prepare = func(_ launch, c *fakeChild) { h.ready(commandURL) }
	h.act(id, ActionStart)
	running := h.await(id, "running", settled(StateRunning))
	h.processes.child(0).onSignal = func(c *fakeChild, _ syscall.Signal) { h.vacant(commandURL); c.exit(false, true) }
	source.refuse()
	e, p, err := s.ActBound(t.Context(), boundTestContext, Action{ID: id, Action: ActionStop, Epoch: s.epoch, Revision: running.Revision, RunID: running.RunID})
	if err == nil || p != "" || e.Epoch != "" || len(h.processes.child(0).sent()) != 0 || !h.receiptExists(id) {
		t.Fatal("bound stop used stale proof", e, p, err)
	}
	if s.Close() == nil {
		t.Fatal("Close forgot owned run")
	}
	s.StopAll()
	h.await(id, "settled", settled(StateStopped))
	if h.receiptExists(id) {
		t.Fatal("maintenance did not settle receipt")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A synthetic verified peer replies exactly once. It owns only this temp socket.
func answerBoundPeer(t *testing.T, h *harness, fn func([]byte) []byte) *Client {
	t.Helper()
	directory, err := ensureDirectories(h.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	record := epochReceipt{Schema: epochSchema, Epoch: "e-wire", PID: os.Getpid(), Start: h.peers.start.UnixNano(), Executable: h.peers.executable}
	bytes, _ := json.Marshal(record)
	if err = writePrivate(filepath.Join(directory, epochName), bytes); err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(directory, socketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(directory, socketName), 0600); err != nil {
		socket.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := socket.AcceptUnix()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		raw, _ := bufio.NewReader(conn).ReadBytes('\n')
		conn.Write(append(fn(raw), '\n'))
	}()
	t.Cleanup(func() { socket.Close(); <-done })
	return newClient(h.stateDir, h.peers)
}
func wireEnvelope() Envelope {
	return Envelope{Schema: Schema, Availability: AvailabilityOK, Epoch: "e-wire", ObservedAt: "2026-10-16T00:00:00Z", Enrollments: []Entry{}}
}
func TestBoundClientStrictRepliesAndVerifiedEpoch(t *testing.T) {
	good, _ := json.Marshal(response{Version: 1, Envelope: ptrEnvelope(wireEnvelope()), Context: boundTestContext})
	for name, mutate := range map[string]func([]byte) []byte{
		"good": func(b []byte) []byte { return b },
		"missing-context": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), `,"context":"`+boundTestContext+`"`, "", 1))
		},
		"wrong-context": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), boundTestContext, boundOtherContext, 1))
		},
		"duplicate-context": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), `"context":`, `"context":"`+boundTestContext+`","context":`, 1))
		},
		"nested-duplicate": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), `"epoch":"e-wire"`, `"epoch":"e-wire","epoch":"e-wire"`, 1))
		},
		"trailing":               func(b []byte) []byte { return append(b, []byte(` {}`)...) },
		"unknown":                func(b []byte) []byte { return []byte(strings.Replace(string(b), `"v":1`, `"v":1,"id":""`, 1)) },
		"missing-envelope-field": func(b []byte) []byte { return []byte(strings.Replace(string(b), `"enrollments":[]`, `"x":[]`, 1)) },
		"null-envelope-field": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), `"epoch":"e-wire"`, `"epoch":null`, 1))
		},
		"wrong-epoch": func(b []byte) []byte {
			return []byte(strings.Replace(string(b), `"epoch":"e-wire"`, `"epoch":"e-replacement"`, 1))
		},
		"protocol-old": func(b []byte) []byte {
			r, _ := json.Marshal(response{Version: 1, Error: refusal(CodeUnavailable, ReasonProtocolUnsupported)})
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			client := answerBoundPeer(t, h, func([]byte) []byte { return mutate(good) })
			e, p := client.ViewBound(t.Context(), boundTestContext)
			if name == "good" {
				if e.Epoch != "e-wire" || p != boundTestContext {
					t.Fatal(e, p)
				}
			} else if e.Availability != AvailabilityUnavailable || e.Epoch != "" || len(e.Enrollments) != 0 || p != "" {
				t.Fatal("malformed peer supplied authority", e, p)
			}
		})
	}
	t.Run("receipt-replaced-after-request", func(t *testing.T) {
		h := newHarness(t)
		calls := 0
		client := answerBoundPeer(t, h, func([]byte) []byte {
			calls++
			record := epochReceipt{Schema: epochSchema, Epoch: "e-replaced", PID: os.Getpid(), Start: h.peers.start.UnixNano(), Executable: h.peers.executable}
			data, _ := json.Marshal(record)
			writePrivate(filepath.Join(ControlDirectory(h.stateDir), epochName), data)
			return good
		})
		e, p, err := client.ActBound(context.Background(), boundTestContext, Action{ID: "en-one", Action: ActionStart, Epoch: "e-wire"})
		if err == nil || p != "" || e.Epoch != "" || calls != 1 {
			t.Fatal("mutation retried/replacement accepted", e, p, err, calls)
		}
	})
	t.Run("empty-unavailable-keeps-transport-epoch", func(t *testing.T) {
		h := newHarness(t)
		client := answerBoundPeer(t, h, func([]byte) []byte {
			e := unavailable(ReasonSupervisorError, "2026-10-16T00:00:00Z")
			data, _ := json.Marshal(response{Version: 1, Error: refusal(CodeUnavailable, ReasonSourceUnavailable), Envelope: &e, Context: boundTestContext})
			return data
		})
		e, p, err := client.ActBound(t.Context(), boundTestContext, Action{ID: "en-one", Action: ActionStart, Epoch: "e-wire"})
		if err == nil || e.Epoch != "" || e.Reason != ReasonSupervisorError || p != boundTestContext {
			t.Fatal(e, p, err)
		}
	})
}
func ptrEnvelope(e Envelope) *Envelope { return &e }

type changingExecutablePeer struct {
	fakePeers
	changed atomic.Bool
}

func (p *changingExecutablePeer) Executable(pid int) ([]byte, platform.Outcome) {
	if p.changed.Load() {
		return []byte("/synthetic/replaced-executable"), platform.Found
	}
	return p.fakePeers.Executable(pid)
}
func TestBoundReplyRechecksTheAnsweringExecutable(t *testing.T) {
	h := newHarness(t)
	peer := &changingExecutablePeer{fakePeers: h.peers}
	calls := 0
	client := answerBoundPeer(t, h, func([]byte) []byte {
		calls++
		peer.changed.Store(true)
		e := wireEnvelope()
		data, _ := json.Marshal(response{Version: 1, Envelope: &e, Context: boundTestContext})
		return data
	})
	client.peers = peer
	e, p, err := client.ActBound(t.Context(), boundTestContext, Action{ID: "en-one", Action: ActionStart, Epoch: "e-wire"})
	if err == nil || p != "" || e.Epoch != "" || e.Reason != ReasonSupervisorUnverified || calls != 1 {
		t.Fatal("replacement executable accepted or mutation retried", e, p, err, calls)
	}
}
