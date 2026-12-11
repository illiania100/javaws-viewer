// Package connection implements the JViewer single-port KVM tunnel and the
// IVTP packet reader that reassembles video frames.
package transport

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"javawsviewer/internal/boards/ami/ivtp"
	"javawsviewer/internal/jnlp"
)

// Client is a live single-port KVM connection.
type Client struct {
	cfg     *jnlp.Config
	conn    net.Conn
	br      *bufio.Reader
	wmu     sync.Mutex
	LocalIP string
	Reply   []byte

	kbdSeq   uint32
	mouseSeq uint32

	// powerStatus caches the last TypePowerStatus header status
	// (1=on, 0=off, -1=unknown).
	powerStatus atomic.Int32

	// Validated is closed when the BMC accepts the video session
	// (TypeValidateSessionResp with a success result). Callers should gate
	// virtual-media mounts on it: the BMC expects the VIDEO service to be
	// validated before other JVIEWER services are opened on the cookie.
	Validated    chan struct{}
	validateOnce sync.Once

	// OnFrame is called with a fully reassembled frame:
	// [86-byte video header][compressed payload...].
	OnFrame func(frame []byte)
	// OnControl is called for every non-video control message.
	OnControl func(h ivtp.Header, body []byte)
	// Logf receives diagnostic logging (may be nil).
	Logf func(format string, args ...any)
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// Dial opens the single-port tunnel to the BMC described by cfg. When the
// JNLP sets kvmsecure=1, the tunnel socket itself is TLS (the CONNECT and
// JVIEWER lines are written inside the TLS stream), mirroring SinglePortKVM.
func Dial(cfg *jnlp.Config) (*Client, error) {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.KVMPort))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	if cfg.KVMSecure {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_256_GCM_SHA384, tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}) //nolint:gosec // BMC self-signed cert, Java trust-all
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	c := &Client{cfg: cfg, conn: conn, br: bufio.NewReader(conn), Validated: make(chan struct{})}
	c.powerStatus.Store(-1)
	if ta, ok := conn.LocalAddr().(*net.TCPAddr); ok {
		c.LocalIP = ta.IP.String()
	}
	if err := c.tunnelHandshake(); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// Close stops redirection and terminates the connection, best effort.
func (c *Client) Close() error {
	c.wmu.Lock()
	c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = c.conn.Write(ivtp.Control(ivtp.TypeStopSessionImmediate, 0))
	_, _ = io.WriteString(c.conn, "JVIEWER DISCONNECT Cookie "+c.cfg.WebCookie+"\r\n\r\n")
	c.wmu.Unlock()
	return c.conn.Close()
}

func (c *Client) tunnelHandshake() error {
	httpVer := " HTTP/1.1\n"
	if c.cfg.KVMSecure {
		httpVer = " HTTPS/1.1\n"
	}
	connect := "CONNECT " + c.cfg.Host + ":" + strconv.Itoa(c.cfg.WebSecurePort) +
		httpVer + " cookie " + c.cfg.WebCookie + "\r\n\r\n"
	service := "JVIEWER VIDEO cookie " + c.cfg.WebCookie + "\r\n\r\n"

	c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c.conn, connect); err != nil {
		return fmt.Errorf("tunnel: write connect: %w", err)
	}
	if _, err := io.WriteString(c.conn, service); err != nil {
		return fmt.Errorf("tunnel: write service: %w", err)
	}
	c.conn.SetWriteDeadline(time.Time{})

	// Read the ASCII HTTP tunnel acknowledgement up to (and including) the
	// blank line that terminates the headers. Any IVTP bytes the server sent
	// in the same segment remain buffered in c.br for the KVM reader.
	c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for len(c.Reply) < 2048 {
		b, err := c.br.ReadByte()
		if err != nil {
			return fmt.Errorf("tunnel: read reply: %w", err)
		}
		c.Reply = append(c.Reply, b)
		if n := len(c.Reply); n >= 4 &&
			c.Reply[n-4] == '\r' && c.Reply[n-3] == '\n' &&
			c.Reply[n-2] == '\r' && c.Reply[n-1] == '\n' {
			break
		}
	}
	c.conn.SetReadDeadline(time.Time{})
	return nil
}

// Send writes one or more raw packets to the server.
func (c *Client) Send(pkts ...[]byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	defer c.conn.SetWriteDeadline(time.Time{})
	for _, p := range pkts {
		if _, err := c.conn.Write(p); err != nil {
			return err
		}
	}
	return nil
}

// SendPacket builds and sends an IVTP packet with the given body.
func (c *Client) SendPacket(typ int16, status int16, body []byte) error {
	return c.Send(ivtp.Packet(typ, status, body))
}

// SendControl sends a header-only control packet.
func (c *Client) SendControl(typ int16, status int16) error {
	return c.Send(ivtp.Control(typ, status))
}

// SendKeyboard sends a boot-protocol keyboard report.
func (c *Client) SendKeyboard(modifiers byte, keys []byte) error {
	seq := atomic.AddUint32(&c.kbdSeq, 1) - 1
	return c.Send(ivtp.KeyboardReport(modifiers, keys, seq))
}

// SendMouseRelative sends a relative mouse report (signed deltas).
func (c *Client) SendMouseRelative(buttons byte, dx, dy, wheel int8) error {
	seq := atomic.AddUint32(&c.mouseSeq, 1) - 1
	return c.Send(ivtp.MouseRelativeReport(buttons, dx, dy, wheel, seq))
}

// SendMouseAbsolute sends an absolute mouse report using already-scaled
// 0..32767 coordinates.
func (c *Client) SendMouseAbsolute(buttons byte, x, y int16, wheel int8) error {
	seq := atomic.AddUint32(&c.mouseSeq, 1) - 1
	return c.Send(ivtp.MouseAbsoluteReport(buttons, x, y, wheel, seq))
}

// SetMouseMode switches the BMC USB mouse mode: 1=relative, 2=absolute, 3=other.
// Mirrors KVMClient.SendMouseMode: IVTP type 28 with the mode in the header status.
func (c *Client) SetMouseMode(mode byte) error {
	return c.SendControl(ivtp.TypeSetMouseMode, int16(mode))
}

// RequestPowerStatus asks the BMC for the host power state (IVTP 34).
// The reply arrives asynchronously and updates PowerStatusValue.
func (c *Client) RequestPowerStatus() error {
	return c.SendControl(ivtp.TypePowerStatus, 0)
}

// PowerStatusValue returns the cached host power state: 1=on, 0=off, -1=unknown.
func (c *Client) PowerStatusValue() int {
	return int(c.powerStatus.Load())
}

// SendPowerControl sends a host power command (IVTP 35, command in header
// status). See ivtp.PowerCmd* constants.
func (c *Client) SendPowerControl(cmd byte) error {
	c.logf("power control cmd=%d", cmd)
	return c.SendControl(ivtp.TypePowerControlRequest, int16(cmd))
}

func (c *Client) readN(n int) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.br, b); err != nil {
		return nil, err
	}
	return b, nil
}

// Run reads packets until the connection errors. onFrame/onControl are invoked
// as messages arrive.
func (c *Client) Run() error {
	var frame []byte
	for {
		hdr, err := c.readN(ivtp.HdrSize)
		if err != nil {
			return fmt.Errorf("read header: %w", err)
		}
		h := ivtp.DecodeHeader(hdr)

		switch h.Type {
		case ivtp.TypeVideoFragment:
			fragNumB, err := c.readN(2)
			if err != nil {
				return fmt.Errorf("read fragnum: %w", err)
			}
			fragNum := int(uint16(fragNumB[0]) | uint16(fragNumB[1])<<8)
			n := int(h.Size) - 2
			if n < 0 {
				return fmt.Errorf("bad fragment size %d", h.Size)
			}
			body, err := c.readN(n)
			if err != nil {
				return fmt.Errorf("read fragment: %w", err)
			}
			if fragNum&0x7FFF == 0 {
				frame = frame[:0]
			}
			frame = append(frame, body...)
			if fragNum&0x8000 != 0 {
				if c.OnFrame != nil && len(frame) > 0 {
					f := make([]byte, len(frame))
					copy(f, frame)
					c.OnFrame(f)
				}
				frame = frame[:0]
			}

		case ivtp.TypeBWDetectResp:
			reps := int(h.Status)
			if reps < 1 {
				reps = 1
			}
			if _, err := c.readN(int(h.Size) * reps); err != nil {
				return fmt.Errorf("read bw detect: %w", err)
			}

		default:
			var body []byte
			if h.Size > 0 {
				body, err = c.readN(int(h.Size))
				if err != nil {
					return fmt.Errorf("read control body: %w", err)
				}
			}
			c.handleControl(h, body)
		}
	}
}

// handleControl deals with a non-video message.
func (c *Client) handleControl(h ivtp.Header, body []byte) {
	switch h.Type {
	case ivtp.TypeSessionAccepted:
		c.logf("session accepted, sending websession token")
		if err := c.handshake(); err != nil {
			c.logf("handshake error: %v", err)
		}
	case ivtp.TypeValidateSessionResp:
		res := byte(0)
		if len(body) > 0 {
			res = body[0]
		}
		sid := byte(0)
		if len(body) > 1 {
			sid = body[1]
		}
		c.logf("video session validation: result=%d sessionId=%d", res, sid)
		if res != 0 && res != 2 {
			// Mirror KVMClient.OnValidVideoSession.
			_ = c.SendControl(ivtp.TypePowerStatus, 0)
			_ = c.SendPacket(ivtp.TypeDisplayLockSet, 0, []byte{2})
			_ = c.SendControl(ivtp.TypeGetUserMacro, 0)
			c.validateOnce.Do(func() { close(c.Validated) })
		}
		if c.OnControl != nil {
			c.OnControl(h, body)
		}
	case ivtp.TypePowerStatus:
		c.powerStatus.Store(int32(h.Status))
		c.logf("power status=%d", h.Status)
		if c.OnControl != nil {
			c.OnControl(h, body)
		}
	case ivtp.TypePowerControlResponse:
		c.logf("power control response=%d", h.Status)
		_ = c.RequestPowerStatus()
		if c.OnControl != nil {
			c.OnControl(h, body)
		}
	default:
		if c.OnControl != nil {
			c.OnControl(h, body)
		}
	}
}

// handshake performs the post-SESSION_ACCEPTED sequence: GET_WEB_TOKEN,
// VALIDATE_VIDEO_SESSION and RESUME.
func (c *Client) handshake() error {
	// IVTP_GET_WEB_TOKEN: body is the web session token.
	if c.cfg.WebCookie != "" {
		if err := c.SendPacket(ivtp.TypeGetWebToken, 0, []byte(c.cfg.WebCookie)); err != nil {
			return err
		}
	}

	// IVTP_VALIDATE_VIDEO_SESSION: pktSize 332, 324-byte body. Layout of the
	// 332-byte buffer sent in full (header included):
	//   [8 hdr][1 zero][token <=129][pad to abs 138]
	//   [local IP 65][pad to abs 203][username 129][pad to abs 332]
	const total = 332
	buf := make([]byte, total)
	binaryLittleEndianHeader(buf, ivtp.TypeValidateVideoSession, total)
	buf[8] = 0
	copy(buf[9:], c.cfg.KVMToken)
	copy(buf[138:], c.LocalIP)
	username := userName()
	copy(buf[203:], username)
	if err := c.Send(buf); err != nil {
		return err
	}

	// IVTP_RESUME_REDIRECTION.
	return c.SendControl(ivtp.TypeResumeRedirection, 0)
}

func binaryLittleEndianHeader(b []byte, typ int16, size int32) {
	b[0] = byte(uint16(typ))
	b[1] = byte(uint16(typ) >> 8)
	b[2] = byte(uint32(size))
	b[3] = byte(uint32(size) >> 8)
	b[4] = byte(uint32(size) >> 16)
	b[5] = byte(uint32(size) >> 24)
	b[6] = 0
	b[7] = 0
}

func userName() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "javawsviewer"
}
