package dashboard

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	// How far a browser may fall behind before it is cut off. It reconnects and asks for the current
	// state, which is quicker than working through a backlog.
	maxBehind = 512
	// Proxies and browsers drop connections that look dead.
	heartbeat    = 15 * time.Second
	writeTimeout = 10 * time.Second
)

// Same field names and defaults as Twirp's JSON, so the page has one set of types.
var asJSON = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

// hub sends every event to every open page.
type hub struct {
	mu    sync.Mutex
	pages map[chan []byte]struct{}
	done  bool
}

func newHub() *hub { return &hub{pages: map[chan []byte]struct{}{}} }

func (h *hub) join() chan []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := make(chan []byte, maxBehind)
	if h.done {
		close(c)
		return c
	}
	h.pages[c] = struct{}{}
	return c
}

func (h *hub) leave(c chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.pages[c]; ok {
		delete(h.pages, c)
		close(c)
	}
}

// send never waits for a page. m may be nil for an event that is only a signal.
func (h *hub) send(event string, m proto.Message) {
	data := []byte("{}")
	if m != nil {
		var err error
		if data, err = asJSON.Marshal(m); err != nil {
			return
		}
	}
	frame := fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, data)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.pages {
		select {
		case c <- frame:
		default:
			delete(h.pages, c)
			close(c)
		}
	}
}

// close ends every open connection. Without it, shutting down would wait for them forever.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.done = true
	for c := range h.pages {
		delete(h.pages, c)
		close(c)
	}
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Joined before the headers go out: once the page sees the connection open, nothing is missed.
	events := h.join()
	defer h.leave(events)

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	write := func(b []byte) bool {
		// A page that stopped reading would otherwise hold this goroutine until TCP gives up.
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write([]byte("retry: 1000\n\n")) {
		return
	}
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-events:
			if !ok || !write(b) {
				return
			}
		case <-beat.C:
			if !write([]byte(": still here\n\n")) {
				return
			}
		}
	}
}
