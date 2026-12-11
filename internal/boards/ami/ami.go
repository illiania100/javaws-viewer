// Package ami is the board driver for American Megatrends (AMI)
// MegaRAC BMCs: the single-port JViewer tunnel + IVTP protocol
// (transport/ivtp), the SOC video codec (socvideo), IUSB virtual media
// (vmedia) and the MegaRAC web-RPC login (webui).
//
// It implements board.Driver; init() registers it as board "ami".
// New boards should follow this shape — see docs/adding-a-board.md.
package ami

import (
	"fmt"
	"sync"

	"javawsviewer/internal/board"
	"javawsviewer/internal/boards/ami/ivtp"
	"javawsviewer/internal/boards/ami/socvideo"
	"javawsviewer/internal/boards/ami/transport"
	"javawsviewer/internal/boards/ami/webui"
	"javawsviewer/internal/core"
	"javawsviewer/internal/jnlp"
)

func init() {
	board.Register(driver{})
}

// driver is the AMI board.Driver. It is stateless; per-session state
// lives in the clients/decoders/backends it creates.
type driver struct{}

var _ board.Driver = driver{}

// Profile returns the AMI MegaRAC board description.
func (driver) Profile() board.Profile {
	return board.Profile{
		ID:          "ami",
		Name:        "AMI MegaRAC",
		Vendor:      "American Megatrends Inc.",
		Description: "Single-port JViewer tunnel (CONNECT/JVIEWER over TLS 443), IVTP protocol, SOC video codec, IUSB virtual media, MegaRAC web-RPC login.",
		JNLPArgs: jnlp.ArgNames{
			Host:          "hostname",
			KVMToken:      "kvmtoken",
			KVMTokenType:  "kvmtokentype",
			KVMPort:       "kvmport",
			KVMSecure:     "kvmsecure",
			WebCookie:     "webcookie",
			WebSecurePort: "websecureport",
			WebSecure:     "websecure",
			SinglePort:    "singleportenabled",
		},
		DefaultKVMPort:       443,
		DefaultKVMSecure:     true,
		DefaultWebSecurePort: 443,
		DefaultWebSecure:     true,
		DefaultSinglePort:    true,
		LegacyTLS:            true,
		Video:                "ami-soc",
		Media:                "ami-iusb",
		WebLogin:             "ami-rpc",
	}
}

// NewKVMClient dials the single-port tunnel and wraps the IVTP client
// as a core.KVMClient.
func (driver) NewKVMClient(cfg *jnlp.Config) (core.KVMClient, error) {
	c, err := transport.Dial(cfg)
	if err != nil {
		return nil, err
	}
	return &kvmClient{c: c}, nil
}

// NewFrameDecoder returns a fresh SOC decoder (stateful across frames).
func (driver) NewFrameDecoder() core.FrameDecoder {
	return &socDecoder{dec: socvideo.NewDecoder()}
}

// NewMediaBackend returns the IUSB virtual-media backend for a session.
func (driver) NewMediaBackend(cfg *jnlp.Config) core.MediaBackend {
	return newMediaBackend(cfg)
}

// NewWebLogin returns the MegaRAC web-RPC login client for a host.
func (driver) NewWebLogin(host string) core.WebLogin {
	return webui.NewClient(host)
}

// kvmClient adapts transport.Client (IVTP wire types) to core.KVMClient.
type kvmClient struct{ c *transport.Client }

var _ core.KVMClient = (*kvmClient)(nil)

func (k *kvmClient) Run() error   { return k.c.Run() }
func (k *kvmClient) Close() error { return k.c.Close() }

func (k *kvmClient) ValidatedChan() <-chan struct{} { return k.c.Validated }

func (k *kvmClient) SetLogf(fn func(format string, args ...any)) { k.c.Logf = fn }

func (k *kvmClient) SetHandlers(onFrame func(frame []byte), onControl func(h core.ControlEvent, body []byte)) {
	k.c.OnFrame = onFrame
	k.c.OnControl = func(h ivtp.Header, body []byte) {
		if onControl != nil {
			onControl(core.ControlEvent{Type: h.Type, Size: h.Size, Status: h.Status}, body)
		}
	}
}

func (k *kvmClient) Keyboard(modifiers byte, keys []byte) error {
	return k.c.SendKeyboard(modifiers, keys)
}

func (k *kvmClient) MouseRelative(buttons byte, dx, dy, wheel int8) error {
	return k.c.SendMouseRelative(buttons, dx, dy, wheel)
}

func (k *kvmClient) MouseAbsolute(buttons byte, fx, fy float64, wheel int8) error {
	x := int16(fx*32767.0 + 0.5)
	y := int16(fy*32767.0 + 0.5)
	return k.c.SendMouseAbsolute(buttons, x, y, wheel)
}

func (k *kvmClient) SetMouseMode(mode byte) error { return k.c.SetMouseMode(mode) }

func (k *kvmClient) Refresh() error {
	return k.c.SendControl(ivtp.TypeRefreshVideoScreen, 0)
}

func (k *kvmClient) PowerStatus() (int, error) {
	if err := k.c.RequestPowerStatus(); err != nil {
		return k.c.PowerStatusValue(), err
	}
	return k.c.PowerStatusValue(), nil
}

func (k *kvmClient) PowerControl(cmd byte) error {
	// The viewer's semantic power codes match the AMI IVTP wire values.
	return k.c.SendPowerControl(cmd)
}

// socDecoder adapts socvideo.Decoder to core.FrameDecoder: it splits the
// 86-byte SOC video header from the compressed payload of each
// reassembled wire frame.
type socDecoder struct {
	dec  *socvideo.Decoder
	once sync.Once
}

var _ core.FrameDecoder = (*socDecoder)(nil)

func (s *socDecoder) DecodeFrame(frame []byte) bool {
	hdr, compressed, ok := socvideo.ParseHeader(frame)
	if !ok {
		return false
	}
	s.once.Do(func() {
		fmt.Printf("hdr: eng=%d hdrLen=%d src=%dx%d dst=%dx%d frameno=%d HSize=%d VSize=%d comp=%d jpegSF=%d tbl=%d yuvMap=%d advSel=%d advSF=%d diff=%d mode420=%d VQ=%d srcFrameSize=%d compressSize=%d payload=%d\n",
			hdr.EngVersion, hdr.HeaderLen, hdr.SourceX, hdr.SourceY, hdr.DestX, hdr.DestY,
			hdr.FrameNumber, hdr.HSize, hdr.VSize, hdr.CompressionMode, hdr.JPEGScaleFactor,
			hdr.JPEGTableSelector, hdr.JPEGYUVTableMapping, hdr.AdvanceTableSelector, hdr.AdvanceScaleFactor, hdr.DifferentialSetting, hdr.Mode420, hdr.VQMode,
			hdr.SourceFrameSize, hdr.CompressSize, len(compressed))
	})
	s.dec.Decode(hdr, compressed)
	return true
}

func (s *socDecoder) Frame() (rgb []byte, w, h int, ok bool) {
	rgb, w, h = s.dec.Frame()
	if w <= 0 || h <= 0 || len(rgb) < w*h*3 {
		return nil, 0, 0, false
	}
	return rgb, w, h, true
}
