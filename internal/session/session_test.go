package session_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"javawsviewer/internal/board"
	"javawsviewer/internal/core"
	"javawsviewer/internal/jnlp"
	"javawsviewer/internal/session"
	"javawsviewer/internal/web"
)

// A complete fake board: it proves the generic session/web core works
// against any board.Driver without AMI code. See docs/adding-a-board.md.

type fakeClient struct {
	mu        sync.Mutex
	validated chan struct{}
	stop      chan struct{}
	valOnce   sync.Once
	stopOnce  sync.Once
	onFrame   func(frame []byte)
	keys      int
	mounts    int
	power     int
}

func newFakeClient() *fakeClient {
	return &fakeClient{validated: make(chan struct{}), stop: make(chan struct{})}
}

func (f *fakeClient) Run() error {
	f.valOnce.Do(func() { close(f.validated) })
	<-f.stop
	return nil
}
func (f *fakeClient) Close() error {
	f.stopOnce.Do(func() { close(f.stop) })
	f.valOnce.Do(func() { close(f.validated) })
	return nil
}
func (f *fakeClient) ValidatedChan() <-chan struct{}  { return f.validated }
func (f *fakeClient) SetLogf(fn func(string, ...any)) {}
func (f *fakeClient) SetHandlers(onFrame func([]byte), onControl func(core.ControlEvent, []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onFrame = onFrame
}
func (f *fakeClient) Keyboard(mod byte, keys []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys++
	return nil
}
func (f *fakeClient) MouseRelative(b byte, dx, dy, wheel int8) error { return nil }
func (f *fakeClient) MouseAbsolute(b byte, fx, fy float64, wheel int8) error {
	return nil
}
func (f *fakeClient) SetMouseMode(mode byte) error { return nil }
func (f *fakeClient) Refresh() error               { return nil }
func (f *fakeClient) PowerStatus() (int, error)    { return 1, nil }
func (f *fakeClient) PowerControl(cmd byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.power = int(cmd)
	return nil
}
func (f *fakeClient) emit(frame []byte) {
	f.mu.Lock()
	fn := f.onFrame
	f.mu.Unlock()
	if fn != nil {
		fn(frame)
	}
}

type fakeDecoder struct{ frames int }

func (d *fakeDecoder) DecodeFrame(frame []byte) bool { d.frames++; return len(frame) > 0 }
func (d *fakeDecoder) Frame() ([]byte, int, int, bool) {
	// 2x2 RGB24: red, green, blue, white.
	return []byte{255, 0, 0, 0, 255, 0, 0, 0, 255, 255, 255, 255}, 2, 2, true
}

type fakeMedia struct{ mounted []core.MediaStatus }

func (m *fakeMedia) Mount(kind, path string, readOnly bool) error {
	m.mounted = append(m.mounted, core.MediaStatus{Kind: kind, Path: path, ReadOnly: readOnly})
	return nil
}
func (m *fakeMedia) Eject(kind string) error { return nil }
func (m *fakeMedia) EjectAll()               { m.mounted = nil }
func (m *fakeMedia) Status() []core.MediaStatus {
	return append([]core.MediaStatus(nil), m.mounted...)
}

type fakeLogin struct{ hostport string }

func (l fakeLogin) Login(u, p string) (string, string, error) {
	return "", "", errors.New("not implemented")
}
func (l fakeLogin) FetchJNLP(string) ([]byte, error) { return nil, errors.New("not implemented") }
func (l fakeLogin) Logout(string, string)            {}
func (l fakeLogin) HostPort() string                 { return l.hostport }

type fakeDriver struct {
	mu         sync.Mutex
	lastClient *fakeClient
	lastCfg    *jnlp.Config
	media      *fakeMedia
}

func (d *fakeDriver) Profile() board.Profile {
	return board.Profile{
		ID:   "fake",
		Name: "Fake Board",
		JNLPArgs: jnlp.ArgNames{
			Host: "myhost", WebCookie: "tok", KVMPort: "kvmport",
			WebSecurePort: "websecport", SinglePort: "singleportenabled",
		},
		DefaultKVMPort: 443, DefaultKVMSecure: true,
		DefaultWebSecurePort: 443, DefaultWebSecure: true, DefaultSinglePort: true,
		Video: "fake-video", Media: "fake-media", WebLogin: "fake-web",
	}
}
func (d *fakeDriver) NewKVMClient(cfg *jnlp.Config) (core.KVMClient, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastCfg = cfg
	d.lastClient = newFakeClient()
	return d.lastClient, nil
}
func (d *fakeDriver) NewFrameDecoder() core.FrameDecoder { return &fakeDecoder{} }
func (d *fakeDriver) NewMediaBackend(cfg *jnlp.Config) core.MediaBackend {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.media = &fakeMedia{}
	return d.media
}
func (d *fakeDriver) NewWebLogin(host string) core.WebLogin {
	return fakeLogin{hostport: host}
}
func (d *fakeDriver) DescribeControl(h core.ControlEvent, body []byte) string {
	return fmt.Sprintf("fake type=%d", h.Type)
}

var (
	_ board.Driver      = (*fakeDriver)(nil)
	_ core.KVMClient    = (*fakeClient)(nil)
	_ core.WebLogin     = fakeLogin{}
	_ core.MediaBackend = (*fakeMedia)(nil)
)

func TestSessionWithFakeBoard(t *testing.T) {
	drv := &fakeDriver{}
	hub := web.NewHub()
	sub, unsub := hub.Subscribe()
	defer unsub()
	sess := session.New(hub, drv)

	jnlpData := []byte(`<?xml version="1.0"?><jnlp><information><title>t</title></information><application-desc><argument>-myhost</argument><argument>192.0.2.1</argument><argument>-tok</argument><argument>abc123</argument><argument>-kvmport</argument><argument>443</argument></application-desc></jnlp>`)
	if err := sess.ConnectJNLP(jnlpData); err != nil {
		t.Fatalf("ConnectJNLP: %v", err)
	}
	drv.mu.Lock()
	client, cfg := drv.lastClient, drv.lastCfg
	drv.mu.Unlock()
	if client == nil || cfg == nil {
		t.Fatal("driver did not create a client")
	}
	if cfg.Host != "192.0.2.1" || cfg.WebCookie != "abc123" {
		t.Fatalf("profile JNLP arg names not applied: host=%q cookie=%q", cfg.Host, cfg.WebCookie)
	}
	if !sess.SessionStatus().Connected {
		t.Fatal("session not connected")
	}

	// A wire frame flows: fake decoder -> session -> hub JPEG.
	client.emit([]byte{9, 9, 9})
	select {
	case jpg := <-sub:
		if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
			t.Fatalf("published frame is not JPEG (%d bytes)", len(jpg))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no JPEG published within 2s")
	}

	// Input delegates to the board client.
	if err := sess.Keyboard(0, []byte{4}); err != nil {
		t.Fatalf("Keyboard: %v", err)
	}
	if err := sess.PowerControl(core.PowerCmdOn); err != nil {
		t.Fatalf("PowerControl: %v", err)
	}
	if st, _ := sess.PowerStatus(); st != 1 {
		t.Fatalf("PowerStatus = %d, want 1", st)
	}
	client.mu.Lock()
	keys, power := client.keys, client.power
	client.mu.Unlock()
	if keys != 1 || power != int(core.PowerCmdOn) {
		t.Fatalf("delegated input lost: keys=%d power=%d", keys, power)
	}

	// Media delegates to the board backend.
	if err := sess.Mount("cdrom", "/tmp/x.iso", true); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if got := sess.Status(); len(got) != 1 || got[0].Kind != "cdrom" || !strings.Contains(got[0].Path, "x.iso") {
		t.Fatalf("Status = %+v", got)
	}

	if err := sess.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if sess.SessionStatus().Connected {
		t.Fatal("still connected after Disconnect")
	}

	// Bare-token connect uses the fake profile's defaults and strips the URL.
	if err := sess.ConnectToken("https://192.0.2.9:443/foo", "tok2"); err != nil {
		t.Fatalf("ConnectToken: %v", err)
	}
	drv.mu.Lock()
	defer drv.mu.Unlock()
	if drv.lastCfg == nil || drv.lastCfg.Host != "192.0.2.9" || drv.lastCfg.WebCookie != "tok2" || !drv.lastCfg.SinglePort {
		t.Fatalf("token config wrong: %+v", drv.lastCfg)
	}
	_ = sess.Disconnect()
}
