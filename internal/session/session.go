// Package session owns the live KVM connection: it dials a board
// through the board.Driver, decodes every video frame (even with no
// viewers — codecs may be differential), publishes JPEG snapshots to
// the web hub, owns virtual media, and implements web.Input,
// web.Media and web.SessionManager. It contains no board-specific
// protocol code; all board-specific behavior is behind the Driver.
package session

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"javawsviewer/internal/board"
	"javawsviewer/internal/core"
	"javawsviewer/internal/jnlp"
	"javawsviewer/internal/web"
)

// quiet suppresses per-packet/per-frame diagnostics.
var quiet bool

// SetQuiet enables or disables diagnostic logging.
func SetQuiet(v bool) { quiet = v }

var errNotConnected = errors.New("no active KVM session")

// Session owns the live KVM connection for one board driver. It can be
// (re)connected at runtime from a JNLP descriptor or session token, and
// it implements web.Input, web.Media and web.SessionManager.
type Session struct {
	mu      sync.Mutex
	hub     *web.Hub
	drv     board.Driver
	client  core.KVMClient
	mm      core.MediaBackend
	cfg     *jnlp.Config
	gen     int
	lastErr string

	// Web-session auto-reconnect state: retained board web session
	// (cookie only, no password) used to fetch a fresh JNLP after an
	// unexpected drop.
	webLogin      core.WebLogin
	bmcCookie     string
	autoReconnect bool
	reconnecting  bool

	// dec is the live video decoder (may be stateful/differential);
	// decMu serializes frame decoding against snapshot encodes.
	dec   core.FrameDecoder
	decMu sync.Mutex

	done     chan struct{}
	doneOnce sync.Once
}

// New creates a Session for drv. hub may be nil (capture-only mode).
func New(hub *web.Hub, drv board.Driver) *Session {
	return &Session{hub: hub, drv: drv, done: make(chan struct{})}
}

// Done is closed when the current connection ends (or a capture-mode
// frame limit is reached).
func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) finish() { s.doneOnce.Do(func() { close(s.done) }) }

func (s *Session) current() core.KVMClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *Session) Close() { _ = s.Disconnect() }

type CLIMounts struct {
	CD, HD, FD       string
	CDRO, HDRO, FDRO bool
}

func (s *Session) Connect(cfg *jnlp.Config, capture bool, outDir string, maxFrames int, mounts *CLIMounts) error {
	if cfg == nil || cfg.Host == "" {
		return fmt.Errorf("jnlp: missing hostname")
	}
	if cfg.WebCookie == "" {
		return fmt.Errorf("jnlp: missing webcookie")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	gen := s.gen
	if s.client != nil {
		_ = s.client.Close()
		s.client = nil
	}
	if s.mm != nil {
		s.mm.EjectAll()
		s.mm = nil
	}

	client, err := s.drv.NewKVMClient(cfg)
	if err != nil {
		s.lastErr = err.Error()
		return err
	}
	dec := s.drv.NewFrameDecoder()
	mm := s.drv.NewMediaBackend(cfg)

	client.SetLogf(func(format string, args ...any) {
		fmt.Printf("[conn] "+format+"\n", args...)
	})
	var got int64
	client.SetHandlers(func(frame []byte) {
		// NOTE: every frame must be decoded even with no viewers — board
		// codecs may be differential (later frames depend on previous
		// frame state), so dropping a decode permanently loses those
		// updates and leaves stale patches on screen. Only the JPEG
		// encode + publish below are skipped when nobody is watching.
		n := atomic.AddInt64(&got, 1)
		s.decMu.Lock()
		defer s.decMu.Unlock()
		valid := false
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("frame %d: decoder panic: %v\n", n, r)
				}
			}()
			valid = dec.DecodeFrame(frame)
		}()
		if !valid {
			if !quiet {
				fmt.Printf("frame %d: undecodable frame (%d bytes)\n", n, len(frame))
			}
			return
		}
		rgb, w, h, ok := dec.Frame()
		if !ok {
			if !quiet {
				fmt.Printf("frame %d: invalid rgb %dx%d len=%d\n", n, w, h, len(rgb))
			}
			return
		}
		if s.hub != nil && s.hub.Subscribers() > 0 {
			if jpg, err := encodeJPEG(rgb, w, h); err == nil {
				s.hub.Publish(jpg, w, h)
			}
		}
		if capture && maxFrames > 0 {
			writePNG(outDir, n, rgb, w, h)
			if int(n) >= maxFrames {
				s.finish()
			}
		}
	}, func(h core.ControlEvent, body []byte) {
		if quiet {
			return
		}
		desc := s.drv.DescribeControl(h, body)
		if desc == "" && len(body) == 0 {
			return // header-only control with nothing to describe (e.g. blank-screen notices)
		}
		if desc == "" && len(body) <= 16 {
			desc = fmt.Sprintf("hex=% x", body)
		}
		fmt.Printf("[ctrl] type=%d size=%d status=%d body=%d %s\n",
			h.Type, h.Size, h.Status, len(body), desc)
	})

	s.client = client
	s.mm = mm
	s.cfg = cfg
	s.dec = dec
	s.lastErr = ""

	if mounts != nil {
		go func() {
			<-client.ValidatedChan()
			if mounts.CD != "" {
				if err := mm.Mount("cdrom", mounts.CD, mounts.CDRO); err != nil {
					fmt.Printf("[media] CDROM mount failed: %v\n", err)
				}
			}
			if mounts.HD != "" {
				if err := mm.Mount("hd", mounts.HD, mounts.HDRO); err != nil {
					fmt.Printf("[media] HD mount failed: %v\n", err)
				}
			}
			if mounts.FD != "" {
				if err := mm.Mount("fd", mounts.FD, mounts.FDRO); err != nil {
					fmt.Printf("[media] FD mount failed: %v\n", err)
				}
			}
		}()
	}

	go func() {
		err := client.Run()
		if err != nil {
			fmt.Println("[conn] reader stopped:", err)
		}
		s.mu.Lock()
		isCur := s.gen == gen && s.client == client
		var oldMM core.MediaBackend
		shouldReconnect := false
		if isCur {
			s.client = nil
			s.dec = nil
			if err != nil {
				s.lastErr = err.Error()
			}
			oldMM = s.mm
			s.mm = nil
			if !capture && s.autoReconnect && s.webLogin != nil && s.bmcCookie != "" && !s.reconnecting {
				shouldReconnect = true
				s.reconnecting = true
			}
		}
		s.mu.Unlock()
		if oldMM != nil {
			oldMM.EjectAll()
		}
		s.finish()
		if shouldReconnect {
			go s.reconnectLoop()
		}
	}()
	return nil
}

func (s *Session) ConnectJNLP(data []byte) error {
	cfg, err := jnlp.ParseWithArgs(data, s.drv.Profile().JNLPArgs)
	if err != nil {
		return err
	}
	fmt.Printf("target %s kvmport=%d webSecPort=%d singlePort=%v\n",
		cfg.Host, cfg.KVMPort, cfg.WebSecurePort, cfg.SinglePort)
	return s.Connect(cfg, false, "", 0, nil)
}

// ConnectToken connects using a bare session token (webcookie) for a
// board host, without a JNLP descriptor. Ports/security/single-port
// defaults come from the board Profile; virtual-media auth reuses the
// same token.
func (s *Session) ConnectToken(host, token string) error {
	h := strings.TrimSpace(host)
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			h = u.Hostname()
		}
	} else if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	if h == "" {
		return fmt.Errorf("token login: missing BMC host")
	}
	if token == "" {
		return fmt.Errorf("token login: missing session token")
	}
	cfg := s.drv.Profile().TokenConfig(h, token)
	fmt.Printf("target %s kvmport=%d webSecPort=%d singlePort=%v (session token)\n",
		cfg.Host, cfg.KVMPort, cfg.WebSecurePort, cfg.SinglePort)
	return s.Connect(cfg, false, "", 0, nil)
}

func (s *Session) Disconnect() error {
	s.mu.Lock()
	s.gen++
	s.autoReconnect = false
	s.bmcCookie = ""
	s.dec = nil
	client := s.client
	mm := s.mm
	s.client = nil
	s.mm = nil
	s.mu.Unlock()
	if mm != nil {
		mm.EjectAll()
	}
	if client != nil {
		return client.Close()
	}
	return nil
}

// SetWebSession implements web.SessionManager: retain the board web
// login (cookie only, no password) so an unexpected drop can be healed
// by fetching a fresh JNLP.
func (s *Session) SetWebSession(login core.WebLogin, cookie string) {
	s.mu.Lock()
	s.webLogin = login
	s.bmcCookie = cookie
	s.autoReconnect = cookie != ""
	s.mu.Unlock()
}

func (s *Session) reconnectState() (core.WebLogin, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.webLogin, s.bmcCookie, s.autoReconnect && s.bmcCookie != ""
}

// snapshotJPEG encodes the decoder's current frame and publishes it, so a
// newly arrived viewer immediately sees the current screen instead of
// black until the host next changes a pixel (the BMC sends frames only on
// change, and ignores refresh requests).
func (s *Session) snapshotJPEG() error {
	if s.hub == nil {
		return errNotConnected
	}
	s.mu.Lock()
	dec := s.dec
	s.mu.Unlock()
	if dec == nil {
		return errNotConnected
	}
	s.decMu.Lock()
	defer s.decMu.Unlock()
	rgb, w, h, ok := dec.Frame()
	if !ok {
		return errNotConnected
	}
	jpg, err := encodeJPEG(rgb, w, h)
	if err != nil {
		return err
	}
	s.hub.Publish(jpg, w, h)
	return nil
}

// reconnectLoop re-establishes a dropped BMC-backed session with backoff.
// It stops when auto-reconnect is disabled (manual disconnect/logout) or
// when the BMC rejects the retained session cookie as expired.
func (s *Session) reconnectLoop() {
	defer func() {
		s.mu.Lock()
		s.reconnecting = false
		s.mu.Unlock()
	}()
	backoff := 2 * time.Second
	for {
		time.Sleep(backoff)
		login, cookie, ok := s.reconnectState()
		if !ok {
			return
		}
		data, err := login.FetchJNLP(cookie)
		if err != nil {
			if errors.Is(err, core.ErrWebSessionExpired) {
				fmt.Println("[conn] BMC session expired; sign in again to reconnect")
				s.mu.Lock()
				s.autoReconnect = false
				s.bmcCookie = ""
				s.lastErr = "BMC session expired — sign in again"
				s.mu.Unlock()
				return
			}
			fmt.Printf("[conn] reconnect: fetch JNLP: %v (retry in %s)\n", err, backoff)
		} else if err := s.ConnectJNLP(data); err != nil {
			fmt.Printf("[conn] reconnect: %v (retry in %s)\n", err, backoff)
		} else {
			fmt.Println("[conn] reconnected")
			return
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (s *Session) SessionStatus() web.SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := web.SessionStatus{Connected: s.client != nil}
	if st.Connected && s.cfg != nil {
		st.Host = s.cfg.Host
	}
	if !st.Connected && s.lastErr != "" {
		st.Error = s.lastErr
	}
	return st
}

// -- web.Media delegation --

func (s *Session) Mount(kind, path string, readOnly bool) error {
	s.mu.Lock()
	mm := s.mm
	s.mu.Unlock()
	if mm == nil {
		return errNotConnected
	}
	return mm.Mount(kind, path, readOnly)
}

func (s *Session) Eject(kind string) error {
	s.mu.Lock()
	mm := s.mm
	s.mu.Unlock()
	if mm == nil {
		return errNotConnected
	}
	return mm.Eject(kind)
}

func (s *Session) Status() []web.MediaStatus {
	s.mu.Lock()
	mm := s.mm
	s.mu.Unlock()
	if mm == nil {
		return []web.MediaStatus{}
	}
	return mm.Status()
}

// -- web.Input: delegate to the current live client --

func (s *Session) Keyboard(mod byte, keys []byte) error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.Keyboard(mod, keys)
}
func (s *Session) MouseRelative(b byte, dx, dy, wheel int8) error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.MouseRelative(b, dx, dy, wheel)
}
func (s *Session) MouseAbsolute(b byte, fx, fy float64, wheel int8) error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.MouseAbsolute(b, fx, fy, wheel)
}
func (s *Session) SetMouseMode(mode byte) error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.SetMouseMode(mode)
}
func (s *Session) PowerStatus() (int, error) {
	c := s.current()
	if c == nil {
		return -1, nil
	}
	return c.PowerStatus()
}
func (s *Session) PowerControl(cmd byte) error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.PowerControl(cmd)
}
func (s *Session) Refresh() error {
	c := s.current()
	if c == nil {
		return errNotConnected
	}
	return c.Refresh()
}

// SnapshotFrame publishes the decoder's current frame (see
// snapshotJPEG). Detected optionally by the web stream handler.
func (s *Session) SnapshotFrame() error { return s.snapshotJPEG() }

// Compile-time checks: Session is the web layer's input, media and
// session-manager sink.
var (
	_ web.Input          = (*Session)(nil)
	_ web.Media          = (*Session)(nil)
	_ web.SessionManager = (*Session)(nil)
)

func encodeJPEG(rgb []byte, w, h int) ([]byte, error) {
	img := &image.NRGBA{Pix: make([]byte, w*h*4), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for i := 0; i < w*h; i++ {
		img.Pix[i*4+0] = rgb[i*3+0]
		img.Pix[i*4+1] = rgb[i*3+1]
		img.Pix[i*4+2] = rgb[i*3+2]
		img.Pix[i*4+3] = 255
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writePNG(outDir string, n int64, rgb []byte, w, h int) {
	img := &image.NRGBA{Pix: make([]byte, w*h*4), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for i := 0; i < w*h; i++ {
		img.Pix[i*4+0] = rgb[i*3+0]
		img.Pix[i*4+1] = rgb[i*3+1]
		img.Pix[i*4+2] = rgb[i*3+2]
		img.Pix[i*4+3] = 255
	}
	name := filepath.Join(outDir, fmt.Sprintf("frame_%03d.png", n))
	f, err := os.Create(name)
	if err != nil {
		fmt.Printf("frame %d: create: %v\n", n, err)
		return
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		fmt.Printf("frame %d: encode: %v\n", n, err)
		return
	}
	fmt.Printf("frame %d: wrote %s (%dx%d)\n", n, name, w, h)
}
