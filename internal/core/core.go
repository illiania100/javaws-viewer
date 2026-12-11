// Package core defines the board-independent contracts of the viewer:
// the KVM client, frame decoder, virtual-media backend and web-login
// interfaces that every board implementation (internal/boards/<id>)
// provides, plus the shared errors and semantic power commands.
//
// Nothing in this package may import a concrete board implementation.
package core

import "errors"

// ErrLoginRejected marks a web login the board actively refused (e.g. bad
// credentials), as opposed to a network/protocol failure reaching it.
var ErrLoginRejected = errors.New("board rejected credentials")

// ErrWebSessionExpired marks a board web session that is no longer
// accepted (the session cookie/token is dead).
var ErrWebSessionExpired = errors.New("board web session expired")

// Semantic host-power commands carried by KVMClient.PowerControl. These
// are viewer-level codes, not wire values: each board adapter maps them
// to its own protocol (the AMI IVTP wire values happen to be identical).
const (
	PowerCmdOffImmediate    byte = 0
	PowerCmdOn              byte = 1
	PowerCmdCycle           byte = 2
	PowerCmdHardReset       byte = 3
	PowerCmdOrderlyShutdown byte = 5
)

// ControlEvent is the board-neutral view of a non-video control message
// from the board: protocol type, body size and header status word.
type ControlEvent struct {
	Type   int16
	Size   int32
	Status int16
}

// KVMClient is one live console session to a board: video frames arrive
// via the OnFrame handler, everything else (input, power) goes through
// the methods below.
type KVMClient interface {
	// Run blocks reading the board until the connection ends or Close is
	// called.
	Run() error
	// Close terminates the session gracefully (best effort).
	Close() error
	// ValidatedChan is closed when the board accepts the video session.
	ValidatedChan() <-chan struct{}
	// SetLogf installs the diagnostic logger (may be nil).
	SetLogf(fn func(format string, args ...any))
	// SetHandlers installs the frame and control-message callbacks.
	SetHandlers(onFrame func(frame []byte), onControl func(h ControlEvent, body []byte))

	// Keyboard sends a USB HID keyboard report (modifier bitmask + up to
	// 6 HID usage IDs).
	Keyboard(modifiers byte, keys []byte) error
	// MouseRelative sends relative mouse motion deltas.
	MouseRelative(buttons byte, dx, dy, wheel int8) error
	// MouseAbsolute sends absolute mouse position as normalized 0..1
	// fractions of the video frame.
	MouseAbsolute(buttons byte, fx, fy float64, wheel int8) error
	// SetMouseMode switches the board USB mouse mode: 1=relative,
	// 2=absolute.
	SetMouseMode(mode byte) error
	// Refresh requests a fresh video frame (best effort; many boards
	// only send frames on pixel change and ignore this).
	Refresh() error
	// PowerStatus returns the cached/requested host power state:
	// 1=on, 0=off, -1=unknown.
	PowerStatus() (int, error)
	// PowerControl issues a host power command (PowerCmd* constants).
	PowerControl(cmd byte) error
}

// FrameDecoder turns wire video frames into pixels. Implementations may
// be stateful (differential codecs): DecodeFrame must be called for
// every frame, even when nobody is watching.
type FrameDecoder interface {
	// DecodeFrame consumes one reassembled wire frame and reports
	// whether it was a valid video frame.
	DecodeFrame(frame []byte) bool
	// Frame returns the current decoded image as packed RGB24.
	Frame() (rgb []byte, w, h int, ok bool)
}

// MediaStatus describes a mounted virtual-media image.
type MediaStatus struct {
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
}

// MediaBackend owns a board's virtual-media (removable) sessions.
type MediaBackend interface {
	Mount(kind, path string, readOnly bool) error
	Eject(kind string) error
	EjectAll()
	Status() []MediaStatus
}

// WebLogin abstracts a board's web-UI session so the viewer can forward
// username/password sign-in to the board itself, fetch a fresh JNLP
// launch descriptor with the minted session, and end the session on
// logout.
type WebLogin interface {
	// Login forwards credentials and returns the board web-session
	// cookie (and CSRF token, if any). Board refusals wrap
	// ErrLoginRejected.
	Login(user, pass string) (cookie, csrf string, err error)
	// FetchJNLP downloads a fresh launch descriptor using a board
	// web-session cookie from Login or a pasted session token.
	FetchJNLP(sessionCookie string) ([]byte, error)
	// Logout ends a board web session (best effort).
	Logout(sessionCookie, csrf string)
	// HostPort returns the board authority (host:port) used for dials.
	HostPort() string
}
