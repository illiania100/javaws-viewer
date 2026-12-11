package web

import "sync"

// Hub keeps the most recent encoded frame and fans it out to streaming
// clients. Slow clients always receive the newest frame and never block the
// producer.
type Hub struct {
	mu     sync.Mutex
	latest []byte
	seq    uint64
	width  int
	height int
	subs   map[chan []byte]struct{}
}

// NewHub creates an empty frame hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[chan []byte]struct{})}
}

// Publish stores the newest JPEG frame and notifies subscribers.
func (h *Hub) Publish(jpeg []byte, width, height int) {
	h.mu.Lock()
	h.latest = jpeg
	h.seq++
	h.width, h.height = width, height
	for ch := range h.subs {
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- jpeg:
		default:
		}
	}
	h.mu.Unlock()
}

// Subscribe returns a channel of frames and a cancel function.
func (h *Hub) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	if h.latest != nil {
		ch <- h.latest
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// Latest returns the newest frame and its size.
func (h *Hub) Latest() ([]byte, int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latest, h.width, h.height
}

// Seq returns the number of frames published so far.
func (h *Hub) Seq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seq
}

// Subscribers returns the number of clients currently streaming.
// Producers can skip JPEG encoding and fan-out when nobody is watching,
// but must still decode every frame: SOC frames are differential (see
// the video decoder).
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}
