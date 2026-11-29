//go:build unix

package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

// The private protocol: one bounded JSON request line and one bounded JSON
// response line per connection on a Unix socket only the same user can
// reach. The supervisor validates every request itself and trusts no caller.
const (
	protocolVersion = 1
	maxRequest      = 4 << 10
	maxResponse     = 512 << 10
	exchangeTimeout = 2 * time.Second

	// A Unix socket address is at most 103 bytes on macOS.
	maxSocketPath = 103

	opView           = "view"
	opAct            = "act"
	opReconcile      = "reconcile"
	opShutdown       = "shutdown"
	opViewBound      = "view-bound"
	opActBound       = "act-bound"
	opReconcileBound = "reconcile-bound"
)

type request struct {
	Version  int     `json:"v"`
	Op       string  `json:"op"`
	Action   *Action `json:"action,omitempty"`
	ID       string  `json:"id,omitempty"`
	StopRuns bool    `json:"stop_runs,omitempty"`
	Context  string  `json:"context,omitempty"`
}

type response struct {
	Version  int       `json:"v"`
	Context  string    `json:"context,omitempty"`
	Error    *Error    `json:"error,omitempty"`
	Envelope *Envelope `json:"envelope,omitempty"`
}

type listener struct {
	socket        *net.UnixListener
	path          string
	device, inode uint64
	once          sync.Once
}

func (l *listener) close() {
	l.once.Do(func() {
		l.socket.Close()
		// Only this owner's socket is unlinked.
		if info, err := os.Lstat(l.path); err == nil {
			if device, number, ok := inode(info); ok && device == l.device && number == l.inode {
				os.Remove(l.path)
			}
		}
	})
}

// Serve publishes the epoch receipt, binds the socket and serves until the
// supervisor closes. The singleton lock is already held, so a stale socket
// of an earlier epoch is removed safely; anything else at the path stops the
// start.
func (s *Supervisor) Serve() error {
	path := filepath.Join(s.directory, socketName)
	if len(path) > maxSocketPath {
		return errors.New("control-socket-path-too-long")
	}
	self, outcome := s.config.Peers.Identity(os.Getpid())
	executable, pathOutcome := s.config.Peers.Executable(os.Getpid())
	if outcome != platform.Found || pathOutcome != platform.Found || self.Start.IsZero() || !cleanAbsolute(string(executable)) {
		return errors.New("control-supervisor-identity-unavailable")
	}
	socket, err := s.listen(path, self, executable)
	if err != nil || socket == nil {
		return err
	}
	for {
		conn, err := socket.AcceptUnix()
		if err != nil {
			if s.lifetime.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		s.work.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.work.Done()
			s.serve(conn)
		}()
	}
}

func (s *Supervisor) listen(path string, self platform.RawIdentity, executable []byte) (*net.UnixListener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, nil
	}
	if s.listener != nil {
		return nil, errors.New("control-supervisor-already-serving")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 || !ownedBy(info, os.Getuid()) {
			return nil, errUnsafe
		}
		if os.Remove(path) != nil {
			return nil, errUnsafe
		}
	} else if !os.IsNotExist(err) {
		return nil, errUnsafe
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("control-socket-listen-failed")
	}
	socket.SetUnlinkOnClose(false)
	info, statErr := os.Lstat(path)
	if statErr != nil {
		socket.Close()
		return nil, errUnsafe
	}
	device, number, _ := inode(info)
	listening := &listener{socket: socket, path: path, device: device, inode: number}
	if os.Chmod(path, 0600) != nil {
		listening.close()
		return nil, errUnsafe
	}
	s.listener = listening
	record, _ := json.Marshal(epochReceipt{Schema: epochSchema, Epoch: s.epoch, PID: os.Getpid(), Start: self.Start.UnixNano(), Executable: string(executable)})
	if err = writePrivate(filepath.Join(s.directory, epochName), record); err != nil {
		s.listener.close()
		s.listener = nil
		return nil, err
	}
	s.startLoop()
	return socket, nil
}

// serve answers one connection. The peer must be a process of the same user.
func (s *Supervisor) serve(conn *net.UnixConn) {
	defer conn.Close()
	started := time.Now()
	conn.SetDeadline(started.Add(exchangeTimeout))
	pid, outcome := s.config.Peers.PeerPID(conn)
	if outcome != platform.Found || pid <= 0 {
		return
	}
	if peer, outcome := s.config.Peers.Identity(pid); outcome != platform.Found || peer.UID != int64(os.Getuid()) {
		return
	}
	reply := func(r response) {
		r.Version = protocolVersion
		data, _ := json.Marshal(r)
		conn.Write(append(data, '\n'))
	}
	reader := bufio.NewReader(io.LimitReader(conn, maxRequest+1))
	line, err := reader.ReadBytes('\n')
	if err != nil || len(line) > maxRequest {
		reply(response{Error: refusal(CodeInvalid, ReasonInvalidRequest)})
		return
	}
	r, valid := decodeRequest(line)
	if !valid {
		reply(response{Error: refusal(CodeInvalid, ReasonInvalidRequest)})
		return
	}
	if r.Version != protocolVersion {
		reply(response{Error: refusal(CodeUnavailable, ReasonProtocolUnsupported)})
		return
	}
	var failure *Error
	envelope := Envelope{}
	answeringContext := ""
	var rows json.RawMessage
	switch {
	case r.Op == opViewBound:
		envelope, answeringContext, rows = s.viewBound(r.Context, true)
	case r.Op == opActBound:
		deadline := started.Add(ActionExchangeTimeout)
		conn.SetDeadline(deadline)
		ctx, cancel := context.WithDeadline(s.lifetime, deadline)
		// Old and new clients leave the read side open for the response.
		// A closed connection also cancels any shorter client deadline.
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			reader.ReadByte()
			cancel()
		}()
		defer func() {
			cancel()
			conn.SetReadDeadline(time.Unix(1, 0))
			conn.CloseRead()
			<-readDone
		}()
		var actErr error
		envelope, answeringContext, actErr = s.ActBound(ctx, r.Context, *r.Action)
		errors.As(actErr, &failure)
	case r.Op == opReconcileBound:
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		var actErr error
		envelope, answeringContext, actErr = s.ReconcileBound(context.Background(), r.Context, r.ID)
		errors.As(actErr, &failure)
	case r.Op == opView && r.Action == nil && r.ID == "" && !r.StopRuns:
		// A view shows current declarations; the read is paced.
		s.refreshSource(false)
		s.mu.Lock()
		envelope, rows = s.wireEnvelopeLocked(false)
		s.mu.Unlock()
	case r.Op == opAct || r.Op == opReconcile:
		envelope = s.View(context.Background())
		failure = refusal(CodeUnavailable, ReasonSourceUnavailable)
	case r.Op == opShutdown && r.Action == nil && r.ID == "":
		if r.StopRuns {
			s.StopAll()
		}
		envelope = s.View(context.Background())
		go s.shutdown(r.StopRuns)
	default:
		failure = refusal(CodeInvalid, ReasonInvalidRequest)
	}
	if rows != nil {
		// Marshal the small header normally and splice in our already
		// validated array without scanning or copying it through Marshal.
		const emptyRows = "null}}"
		header, err := json.Marshal(response{Version: protocolVersion, Envelope: &envelope, Context: answeringContext})
		if err == nil && bytes.HasSuffix(header, []byte(emptyRows)) {
			header = header[:len(header)-len(emptyRows)]
			message := net.Buffers{header, rows, []byte("}}\n")}
			message.WriteTo(conn)
			return
		}
		_ = json.Unmarshal(rows, &envelope.Enrollments)
	}
	reply(response{Error: failure, Envelope: &envelope, Context: answeringContext})
}

// shutdown ends the supervisor once nothing is owned. Without the explicit
// request to stop the runs first it ends only if none exist.
func (s *Supervisor) shutdown(waitForStops bool) {
	deadline := time.Now().Add(15 * time.Minute)
	for {
		if s.Close() == nil {
			return
		}
		if !waitForStops || time.Now().After(deadline) {
			s.config.Log("shutdown refused: owned runs remain")
			return
		}
		time.Sleep(s.config.Poll)
	}
}

// Client is the dashboard's side: a read-only user of the private socket. It
// creates nothing, spawns nothing and holds no lock.
type Client struct {
	directory string
	peers     platform.PeerInspector
	uid       int
	now       func() time.Time
}

func newClient(stateDir string, peers platform.PeerInspector) *Client {
	absolute, err := filepath.Abs(stateDir)
	if err != nil {
		absolute = stateDir
	}
	return &Client{directory: ControlDirectory(absolute), peers: peers, uid: os.Getuid(), now: time.Now}
}

// NewOperator returns the client with the operator's additional requests.
func NewOperator(stateDir string) *Client {
	peers, _ := platform.SystemPeerInspector()
	return newClient(stateDir, peers)
}

func newSystemClient(stateDir string) Provider { return NewOperator(stateDir) }

// exchange verifies the directory, the socket and the listening process
// against the current epoch's private receipt, then sends one request. The
// reason is an envelope unavailability reason, or "".
func (c *Client) exchange(ctx context.Context, r request, limit time.Duration) (response, string) {
	var out response
	if c.peers == nil {
		// Without peer verification there is no live control.
		return out, ReasonPeerUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	absent := func(err error) string {
		if errors.Is(err, errMissing) {
			return ReasonSupervisorAbsent
		}
		return ReasonSupervisorUnverified
	}
	if err := checkDirectory(c.directory); err != nil {
		return out, absent(err)
	}
	path := filepath.Join(c.directory, socketName)
	stat := func() (uint64, uint64, string) {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return 0, 0, ReasonSupervisorAbsent
		}
		device, number, ok := inode(info)
		if err != nil || !ok || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 || !ownedBy(info, c.uid) {
			return 0, 0, ReasonSupervisorUnverified
		}
		return device, number, ""
	}
	device, number, reason := stat()
	if reason != "" {
		return out, reason
	}
	epoch, err := readEpoch(c.directory)
	if err != nil {
		return out, absent(err)
	}
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
			return out, ReasonSupervisorAbsent
		}
		return out, ReasonSupervisorError
	}
	conn := raw.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	// The listener must be the process the receipt names: same process ID,
	// same native start, same user, same executable, read before and after.
	pid, outcome := c.peers.PeerPID(conn)
	if outcome != platform.Found || pid != epoch.PID {
		return out, ReasonSupervisorUnverified
	}
	matches := func() bool {
		identity, outcome := c.peers.Identity(pid)
		return outcome == platform.Found && identity.UID == int64(c.uid) && identity.Start.UnixNano() == epoch.Start
	}
	if !matches() {
		return out, ReasonSupervisorUnverified
	}
	if executable, outcome := c.peers.Executable(pid); outcome != platform.Found || string(executable) != epoch.Executable {
		return out, ReasonSupervisorUnverified
	}
	if !matches() {
		return out, ReasonSupervisorUnverified
	}
	// The socket file must still be the one that was examined.
	if again, numberAgain, reason := stat(); reason != "" || again != device || numberAgain != number {
		return out, ReasonSupervisorUnverified
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	r.Version = protocolVersion
	data, _ := json.Marshal(r)
	if len(data) > maxRequest-1 {
		return out, ReasonSupervisorError
	}
	if _, err = conn.Write(append(data, '\n')); err != nil {
		return out, ReasonSupervisorError
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxResponse+1)).ReadBytes('\n')
	if err != nil || len(line) > maxResponse {
		return out, ReasonSupervisorError
	}
	bound := r.Op == opViewBound || r.Op == opActBound || r.Op == opReconcileBound
	out, valid := decodeResponse(line, bound)
	if !valid {
		return response{}, ReasonSupervisorError
	}
	if out.Version != protocolVersion || (out.Error != nil && out.Error.Reason == ReasonProtocolUnsupported) {
		return out, ReasonProtocolUnsupported
	}
	if out.Error != nil {
		if out.Error.Code != CodeInvalid && out.Error.Code != CodeNotFound && out.Error.Code != CodeConflict && out.Error.Code != CodeUnavailable {
			return response{}, ReasonSupervisorError
		}
		if out.Error.Reason == "" || Message(out.Error.Reason) == "" || out.Error.Message != Message(out.Error.Reason) {
			return response{}, ReasonSupervisorError
		}
	}
	if out.Envelope == nil || !validWireEnvelope(*out.Envelope) {
		return response{}, ReasonSupervisorError
	}
	if bound && out.Envelope.Availability == AvailabilityUnavailable {
		if out.Envelope.Epoch != "" || len(out.Envelope.Enrollments) != 0 || (out.Error == nil && r.Op != opViewBound) {
			return response{}, ReasonSupervisorError
		}
	} else if out.Envelope.Epoch != epoch.Epoch || out.Envelope.Availability != AvailabilityOK {
		return response{}, ReasonSupervisorError
	}
	// The receipt, socket and verified native peer must still be this exchange's
	// epoch. Unavailable display envelopes deliberately carry an empty epoch.
	if bound {
		again, receiptErr := readEpoch(c.directory)
		if receiptErr != nil || again != epoch || !matches() {
			return response{}, ReasonSupervisorUnverified
		}
		if executable, outcome := c.peers.Executable(pid); outcome != platform.Found || string(executable) != epoch.Executable {
			return response{}, ReasonSupervisorUnverified
		}
		if dev, ino, why := stat(); why != "" || dev != device || ino != number {
			return response{}, ReasonSupervisorUnverified
		}
	}
	if bound && out.Context != r.Context {
		return response{}, ReasonSourceUnavailable
	}
	return out, ""
}

func (c *Client) stamp() string { return c.now().UTC().Format(time.RFC3339) }

func (c *Client) View(ctx context.Context) Envelope {
	answer, reason := c.exchange(ctx, request{Op: opView}, exchangeTimeout)
	if reason != "" || answer.Error != nil {
		if reason == "" {
			reason = ReasonSupervisorError
		}
		return unavailable(reason, c.stamp())
	}
	return *answer.Envelope
}

func (c *Client) Act(ctx context.Context, action Action) (Envelope, error) {
	// Refused here, a malformed action never reaches the socket.
	if err := ValidateAction(action); err != nil {
		return unavailable(ReasonSupervisorError, c.stamp()), err
	}
	answer, reason := c.exchange(ctx, request{Op: opAct, Action: &action}, exchangeTimeout)
	if reason != "" {
		return unavailable(reason, c.stamp()), refusal(CodeUnavailable, reason)
	}
	if answer.Error != nil {
		return *answer.Envelope, answer.Error
	}
	return *answer.Envelope, nil
}

func (c *Client) operate(ctx context.Context, r request, limit time.Duration) (Envelope, error) {
	answer, reason := c.exchange(ctx, r, limit)
	if reason != "" {
		return unavailable(reason, c.stamp()), refusal(CodeUnavailable, reason)
	}
	if answer.Error != nil {
		return *answer.Envelope, answer.Error
	}
	return *answer.Envelope, nil
}

// Reconcile asks the supervisor to clear an unresolved run after proving
// absence. It is an operator request and not part of Provider.
func (c *Client) Reconcile(ctx context.Context, id string) (Envelope, error) {
	return c.operate(ctx, request{Op: opReconcile, ID: id}, 30*time.Second)
}

// Shutdown asks the supervisor to end. With stopRuns it first stops every
// owned run; without, it ends only if none exists.
func (c *Client) Shutdown(ctx context.Context, stopRuns bool) (Envelope, error) {
	return c.operate(ctx, request{Op: opShutdown, StopRuns: stopRuns}, exchangeTimeout)
}
