package covers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// messageLimit bounds one DevTools message. The largest is a screenshot,
// which is refused above ImageLimit after decoding.
const messageLimit = 32 << 20

// eventLimit bounds the events that wait for the capture. A page that sends
// more loses the newest, which can only make the capture wait for its deadline.
const eventLimit = 4096

var errBrowserGone = errors.New("browser-ended")

type devtoolsEvent struct {
	Method  string
	Session string
	Params  json.RawMessage
}

type devtoolsReply struct {
	result json.RawMessage
	err    error
}

// devtools speaks Chrome's DevTools protocol over the private pipe pair of
// --remote-debugging-pipe: JSON messages that each end in a zero byte. Nothing
// listens on a port, and Chrome ends when the pipe closes.
type devtools struct {
	out     io.Writer
	events  chan devtoolsEvent
	done    chan struct{}
	mu      sync.Mutex
	next    int
	waiting map[int]chan devtoolsReply
	ended   bool
}

func newDevtools(in io.Reader, out io.Writer) *devtools {
	d := &devtools{out: out, events: make(chan devtoolsEvent, eventLimit), done: make(chan struct{}), waiting: map[int]chan devtoolsReply{}}
	go d.read(in)
	return d
}

func (d *devtools) read(in io.Reader) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), messageLimit)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		return 0, nil, nil
	})
	for scanner.Scan() {
		var message struct {
			ID      int             `json:"id"`
			Method  string          `json:"method"`
			Session string          `json:"sessionId"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *struct{}       `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			continue
		}
		if message.ID == 0 {
			select {
			case d.events <- devtoolsEvent{Method: message.Method, Session: message.Session, Params: message.Params}:
			default:
			}
			continue
		}
		d.mu.Lock()
		reply := d.waiting[message.ID]
		delete(d.waiting, message.ID)
		d.mu.Unlock()
		if reply == nil {
			continue
		}
		if message.Error != nil {
			// The browser's words can hold page content and are dropped.
			reply <- devtoolsReply{err: errors.New("browser-refused")}
			continue
		}
		reply <- devtoolsReply{result: message.Result}
	}
	d.mu.Lock()
	d.ended = true
	for id, reply := range d.waiting {
		delete(d.waiting, id)
		reply <- devtoolsReply{err: errBrowserGone}
	}
	d.mu.Unlock()
	close(d.events)
	close(d.done)
}

// call sends one command and waits for its answer. session is empty for the
// browser itself. out may be nil.
func (d *devtools) call(ctx context.Context, session, method string, params, out any) error {
	if params == nil {
		params = struct{}{}
	}
	reply := make(chan devtoolsReply, 1)
	d.mu.Lock()
	if d.ended {
		d.mu.Unlock()
		return errBrowserGone
	}
	d.next++
	id := d.next
	data, err := json.Marshal(struct {
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Session string `json:"sessionId,omitempty"`
		Params  any    `json:"params"`
	}{id, method, session, params})
	if err == nil {
		d.waiting[id] = reply
		_, err = d.out.Write(append(data, 0))
	}
	if err != nil {
		delete(d.waiting, id)
		d.mu.Unlock()
		return errBrowserGone
	}
	d.mu.Unlock()
	select {
	case <-ctx.Done():
		d.mu.Lock()
		delete(d.waiting, id)
		d.mu.Unlock()
		return ctx.Err()
	case answer := <-reply:
		if answer.err != nil || out == nil {
			return answer.err
		}
		return json.Unmarshal(answer.result, out)
	}
}
