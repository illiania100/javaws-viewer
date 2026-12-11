package vmedia

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"time"
)

type MediaType int

const (
	MediaTypeCDROM MediaType = iota
	MediaTypeHarddisk
	MediaTypeFloppy
)

type MediaConfig struct {
	Type       MediaType
	ImagePath  string
	ReadOnly   bool
	DeviceNo   int
	TokenType  int // 0 or 1
	Token      string
	Host       string
	Port       int  // tunnel socket port (plain) or TLS port when Secure
	SecPort    int  // CONNECT target port (web secure port, default 443)
	Secure     bool // tunnel socket is TLS (kvmsecure=1)
	WebCookie  string
	SinglePort bool
}

type MediaSession struct {
	Config   MediaConfig
	Conn     net.Conn
	br       *bufio.Reader
	Image    interface{} // *CDROMImage, *HarddiskImage, or *FloppyImage
	Instance uint8
	StopChan chan struct{}
}

func NewMediaSession(cfg MediaConfig) (*MediaSession, error) {
	var img interface{}
	var err error
	switch cfg.Type {
	case MediaTypeCDROM:
		data, err2 := readFile(cfg.ImagePath)
		if err2 != nil {
			return nil, err2
		}
		numSectors := len(data) / 2048
		img = NewCDROMImage(data, numSectors)
	case MediaTypeHarddisk:
		img, err = NewHarddiskImage(cfg.ImagePath, cfg.ReadOnly)
		if err != nil {
			return nil, err
		}
	case MediaTypeFloppy:
		img, err = NewFloppyImage(cfg.ImagePath, cfg.ReadOnly)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("unknown media type")
	}
	return &MediaSession{
		Config:   cfg,
		Image:    img,
		StopChan: make(chan struct{}),
	}, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	data := make([]byte, stat.Size())
	_, err = io.ReadFull(f, data)
	return data, err
}

func (s *MediaSession) reader() io.Reader {
	if s.br != nil {
		return s.br
	}
	return s.Conn
}

func (s *MediaSession) Connect() error {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	addr := net.JoinHostPort(s.Config.Host, strconv.Itoa(s.Config.Port))
	var conn net.Conn
	var err error
	if s.Config.Secure {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_256_GCM_SHA384, tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}) //nolint:gosec // BMC self-signed cert, Java trust-all
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	s.Conn = conn
	s.br = bufio.NewReader(conn)

	if s.Config.SinglePort {
		service := ""
		switch s.Config.Type {
		case MediaTypeCDROM:
			service = "CDMEDIA"
		case MediaTypeHarddisk:
			service = "HDMEDIA"
		case MediaTypeFloppy:
			service = "FDMEDIA"
		}

		secPort := s.Config.SecPort
		if secPort == 0 {
			secPort = 443
		}
		httpVer := " HTTP/1.1\n"
		if s.Config.Secure {
			httpVer = " HTTPS/1.1\n"
		}
		connectReq := "CONNECT " + s.Config.Host + ":" + strconv.Itoa(secPort) + httpVer +
			" cookie " + s.Config.WebCookie + "\r\n\r\n"
		serviceReq := "JVIEWER " + service + " cookie " + s.Config.WebCookie + "\r\n\r\n"

		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(conn, connectReq); err != nil {
			conn.Close()
			return err
		}
		if _, err := io.WriteString(conn, serviceReq); err != nil {
			conn.Close()
			return err
		}
		conn.SetWriteDeadline(time.Time{})

		// Read the tunnel acknowledgement up to the blank line; any IUSB
		// bytes in the same segment stay buffered in s.br.
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		var reply []byte
		for len(reply) < 2048 {
			b, rerr := s.br.ReadByte()
			if rerr != nil {
				conn.Close()
				return fmt.Errorf("media tunnel reply: %w (got %q)", rerr, reply)
			}
			reply = append(reply, b)
			if n := len(reply); n >= 4 && reply[n-4] == '\r' && reply[n-3] == '\n' &&
				reply[n-2] == '\r' && reply[n-1] == '\n' {
				break
			}
		}
		conn.SetReadDeadline(time.Time{})
		if bytes.Contains(reply, []byte("ERROR")) {
			conn.Close()
			return errors.New("media tunnel failed: " + string(reply))
		}
	}

	// Send auth
	if err := s.sendAuth(); err != nil {
		conn.Close()
		return err
	}

	// Receive auth ACK
	s.Conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	ack, err := s.recvAck()
	s.Conn.SetReadDeadline(time.Time{})
	if err != nil {
		conn.Close()
		return err
	}
	if ack != CONN_ACCEPTED {
		conn.Close()
		return fmt.Errorf("auth failed: connection status %d", ack)
	}

	return nil
}

func (s *MediaSession) sendAuth() error {
	dataLen := 128
	if s.Config.TokenType == 1 {
		dataLen = 240
	}

	var header *IUSBHeader
	switch s.Config.Type {
	case MediaTypeCDROM:
		header = CreateCDROMHeader(uint32(dataLen))
	case MediaTypeHarddisk:
		header = CreateHarddiskHeader(uint32(dataLen))
	case MediaTypeFloppy:
		header = CreateFloppyHeader(uint32(dataLen))
	}

	header.Instance = uint8(s.Config.DeviceNo)

	payload := make([]byte, dataLen)
	// data[9] = OPCODE_AUTH (0xF2)
	payload[9] = OPCODE_AUTH
	// data[30] = 0
	payload[30] = 0
	// token at data[31..]
	copy(payload[31:], []byte(s.Config.Token))

	buf, err := header.WriteToBytes(payload)
	if err != nil {
		return err
	}

	_, err = s.Conn.Write(buf)
	return err
}

func (s *MediaSession) recvAck() (int, error) {
	pkt, err := ReadPacket(s.reader())
	if err != nil {
		return -1, err
	}
	if pkt.Opcode != OPCODE_ACK {
		return -1, fmt.Errorf("expected ACK opcode 0xF1, got 0x%02X", pkt.Opcode)
	}
	s.Instance = pkt.InstanceNum
	return pkt.ConnectionStatus, nil
}

func (s *MediaSession) Run() error {
	defer s.Close()

	for {
		select {
		case <-s.StopChan:
			return nil
		default:
		}

		pkt, err := ReadPacket(s.reader())
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}

		fmt.Printf("[vmedia] type=%d opcode=0x%02X payload=%d\n", s.Config.Type, pkt.Opcode, len(pkt.Data))

		var data []byte
		var status, senseKey, asc, ascq byte
		switch s.Config.Type {
		case MediaTypeCDROM:
			data, status, senseKey, asc, ascq = s.Image.(*CDROMImage).HandleSCSICmd(pkt.Data)
		case MediaTypeHarddisk:
			data, status, senseKey, asc, ascq = s.Image.(*HarddiskImage).HandleSCSICmd(pkt.Data)
		case MediaTypeFloppy:
			data, status, senseKey, asc, ascq = s.Image.(*FloppyImage).HandleSCSICmd(pkt.Data)
		}

		fmt.Printf("[vmedia] opcode=0x%02X -> status=%d senseKey=%d asc=0x%02X ascq=0x%02X dataLen=%d\n", pkt.Opcode, status, senseKey, asc, ascq, len(data))

		if pkt.Header == nil {
			continue
		}
		respPkt := *pkt.Header
		respPkt.Direction = DIR_OUTGOING
		payload := buildSCSIResponse(pkt.Data, data, status, senseKey, asc, ascq)
		respPkt.DataPacketLen = uint32(len(payload))
		resp, werr := respPkt.WriteToBytes(payload)
		if werr != nil {
			return werr
		}
		if _, err := s.Conn.Write(resp); err != nil {
			return err
		}
	}
}

func (s *MediaSession) Close() error {
	if s.Conn != nil {
		s.Conn.Close()
		s.Conn = nil
	}
	if hd, ok := s.Image.(*HarddiskImage); ok {
		hd.Close()
	}
	if fl, ok := s.Image.(*FloppyImage); ok {
		fl.Close()
	}
	return nil
}

func (s *MediaSession) Stop() {
	close(s.StopChan)
}
