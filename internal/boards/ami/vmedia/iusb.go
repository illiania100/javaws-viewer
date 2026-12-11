package vmedia

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	IUSB_HDR_SIZE       = 32
	IUSB_SIGNATURE      = "IUSB    "
	IUSB_MAJOR          = 1
	IUSB_MINOR          = 0
	DIR_OUTGOING        = 0x80
	DEVTYPE_CDROM       = 5
	DEVTYPE_FLOPPY      = 4
	DEVTYPE_HARDDISK    = 3
	PROTOCOL_SCSI       = 1
	OPCODE_AUTH         = 0xF2
	OPCODE_ACK          = 0xF1
	OPCODE_SET_HD_TYPE  = 0xF4
	OPCODE_EJECT        = 0x1B
	OPCODE_KILL_REDIR   = 0xF6
	CONN_ACCEPTED       = 1
	CONN_PERM_DENIED    = 5
	CONN_MAX_USER       = 8
	SCSI_MAX_READ_BLKS  = 64
	SCSI_MAX_READ_BYTES = SCSI_MAX_READ_BLKS * 2048
)

type IUSBHeader struct {
	Signature       string
	Major           uint8
	Minor           uint8
	PacketHeaderLen uint8
	HeaderChecksum  uint8
	DataPacketLen   uint32
	ServerCaps      uint8
	DeviceType      uint8
	Protocol        uint8
	Direction       uint8
	DeviceNumber    uint8
	InterfaceNumber uint8
	ClientData      uint8
	Instance        uint8
	SequenceNumber  uint32
	Reserved        [4]byte
}

func NewIUSBHeader() *IUSBHeader {
	return &IUSBHeader{
		Signature:       IUSB_SIGNATURE,
		Major:           IUSB_MAJOR,
		Minor:           IUSB_MINOR,
		PacketHeaderLen: IUSB_HDR_SIZE,
	}
}

func CreateCDROMHeader(dataLen uint32) *IUSBHeader {
	h := NewIUSBHeader()
	h.DeviceType = DEVTYPE_CDROM
	h.Protocol = PROTOCOL_SCSI
	h.DeviceNumber = 0
	h.InterfaceNumber = 0
	h.Direction = DIR_OUTGOING
	h.DataPacketLen = dataLen
	return h
}

func CreateFloppyHeader(dataLen uint32) *IUSBHeader {
	h := NewIUSBHeader()
	h.DeviceType = DEVTYPE_FLOPPY
	h.Protocol = PROTOCOL_SCSI
	h.DeviceNumber = 0
	h.InterfaceNumber = 0
	h.Direction = DIR_OUTGOING
	h.DataPacketLen = dataLen
	return h
}

func CreateHarddiskHeader(dataLen uint32) *IUSBHeader {
	h := NewIUSBHeader()
	h.DeviceType = DEVTYPE_HARDDISK
	h.Protocol = PROTOCOL_SCSI
	h.DeviceNumber = 0
	h.InterfaceNumber = 0
	h.Direction = DIR_OUTGOING
	h.DataPacketLen = dataLen
	return h
}

func (h *IUSBHeader) Read(r io.Reader) error {
	buf := make([]byte, IUSB_HDR_SIZE)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}

	if string(buf[0:8]) != IUSB_SIGNATURE {
		return errors.New("invalid IUSB signature")
	}

	h.Signature = string(buf[0:8])
	h.Major = buf[8]
	h.Minor = buf[9]
	h.PacketHeaderLen = buf[10]
	h.HeaderChecksum = buf[11]
	h.DataPacketLen = binary.LittleEndian.Uint32(buf[12:16])
	h.ServerCaps = buf[16]
	h.DeviceType = buf[17]
	h.Protocol = buf[18]
	h.Direction = buf[19]
	h.DeviceNumber = buf[20]
	h.InterfaceNumber = buf[21]
	h.ClientData = buf[22]
	h.Instance = buf[23]
	h.SequenceNumber = binary.LittleEndian.Uint32(buf[24:28])
	copy(h.Reserved[:], buf[28:32])
	return nil
}

func (h *IUSBHeader) Write(w io.Writer, data []byte) error {
	pktLen := IUSB_HDR_SIZE + len(data)
	buf := make([]byte, pktLen)

	copy(buf[0:8], []byte(h.Signature))
	buf[8] = h.Major
	buf[9] = h.Minor
	buf[10] = h.PacketHeaderLen
	buf[11] = 0 // placeholder
	buf[12] = byte(h.DataPacketLen)
	buf[13] = byte(h.DataPacketLen >> 8)
	buf[14] = byte(h.DataPacketLen >> 16)
	buf[15] = byte(h.DataPacketLen >> 24)
	buf[16] = h.ServerCaps
	buf[17] = h.DeviceType
	buf[18] = h.Protocol
	buf[19] = h.Direction
	buf[20] = h.DeviceNumber
	buf[21] = h.InterfaceNumber
	buf[22] = h.ClientData
	buf[23] = h.Instance
	binary.LittleEndian.PutUint32(buf[24:28], h.SequenceNumber)
	copy(buf[28:32], h.Reserved[:])
	copy(buf[32:], data)

	sum := uint8(0)
	for _, b := range buf {
		sum = sum + b
	}
	buf[11] = -sum

	_, err := w.Write(buf)
	return err
}

type IUSBSCSI struct {
	Header           *IUSBHeader
	InstanceNum      uint8
	ConnectionStatus int
	DataLen          int
	Opcode           uint8
	Data             []byte
	OtherIP          string
	PreBuffered      bool
}

func NewIUSBSCSI(header *IUSBHeader, data []byte, preBuffered bool) *IUSBSCSI {
	return &IUSBSCSI{
		Header:      header,
		InstanceNum: header.Instance,
		DataLen:     len(data),
		Data:        data,
		PreBuffered: preBuffered,
	}
}

func ParseIUSBSCSI(buf []byte) (*IUSBSCSI, error) {
	if len(buf) < IUSB_HDR_SIZE {
		return nil, errors.New("buffer too small for IUSB header")
	}
	h := &IUSBHeader{}
	if err := h.ReadFromBytes(buf[:IUSB_HDR_SIZE]); err != nil {
		return nil, err
	}
	dataLen := int(h.DataPacketLen)
	if len(buf) < IUSB_HDR_SIZE+dataLen {
		return nil, errors.New("buffer too small for IUSB payload")
	}
	data := buf[IUSB_HDR_SIZE : IUSB_HDR_SIZE+dataLen]
	s := &IUSBSCSI{
		Header:      h,
		InstanceNum: h.Instance,
		DataLen:     dataLen,
		Data:        data,
	}
	if dataLen > 9 {
		s.Opcode = data[9]
	}
	if s.Opcode == OPCODE_ACK && dataLen > 30 {
		s.ConnectionStatus = int(data[30])
		if dataLen > 55 {
			s.OtherIP = string(data[31:55])
		}
	}
	return s, nil
}

func (h *IUSBHeader) ReadFromBytes(b []byte) error {
	if len(b) < IUSB_HDR_SIZE {
		return errors.New("buffer too small")
	}
	if string(b[0:8]) != IUSB_SIGNATURE {
		return errors.New("invalid IUSB signature")
	}
	h.Signature = string(b[0:8])
	h.Major = b[8]
	h.Minor = b[9]
	h.PacketHeaderLen = b[10]
	h.HeaderChecksum = b[11]
	h.DataPacketLen = binary.LittleEndian.Uint32(b[12:16])
	h.ServerCaps = b[16]
	h.DeviceType = b[17]
	h.Protocol = b[18]
	h.Direction = b[19]
	h.DeviceNumber = b[20]
	h.InterfaceNumber = b[21]
	h.ClientData = b[22]
	h.Instance = b[23]
	h.SequenceNumber = binary.LittleEndian.Uint32(b[24:28])
	copy(h.Reserved[:], b[28:32])
	return nil
}

func (s *IUSBSCSI) Serialize() ([]byte, error) {
	if s.PreBuffered {
		return s.Data, nil
	}
	return s.Header.WriteToBytes(s.Data)
}

func (h *IUSBHeader) WriteToBytes(data []byte) ([]byte, error) {
	pktLen := IUSB_HDR_SIZE + len(data)
	buf := make([]byte, pktLen)

	copy(buf[0:8], []byte(h.Signature))
	buf[8] = h.Major
	buf[9] = h.Minor
	buf[10] = h.PacketHeaderLen
	buf[11] = 0
	binary.LittleEndian.PutUint32(buf[12:16], h.DataPacketLen)
	buf[16] = h.ServerCaps
	buf[17] = h.DeviceType
	buf[18] = h.Protocol
	buf[19] = h.Direction
	buf[20] = h.DeviceNumber
	buf[21] = h.InterfaceNumber
	buf[22] = h.ClientData
	buf[23] = h.Instance
	binary.LittleEndian.PutUint32(buf[24:28], h.SequenceNumber)
	copy(buf[28:32], h.Reserved[:])
	copy(buf[32:], data)

	sum := uint8(0)
	for _, b := range buf {
		sum = sum + b
	}
	buf[11] = -sum
	return buf, nil
}

func ReadPacket(r io.Reader) (*IUSBSCSI, error) {
	hdrBuf := make([]byte, IUSB_HDR_SIZE)
	if _, err := io.ReadFull(r, hdrBuf); err != nil {
		return nil, err
	}
	h := &IUSBHeader{}
	if err := h.ReadFromBytes(hdrBuf); err != nil {
		return nil, err
	}
	dataLen := int(h.DataPacketLen)
	if dataLen < 0 || dataLen > 131072 {
		return nil, errors.New("invalid data packet length")
	}
	data := make([]byte, dataLen)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	return ParseIUSBSCSI(append(hdrBuf, data...))
}

// buildSCSIResponse frames a SCSI result the way the native AMI handlers do:
// copy the incoming packet's 29-byte prefix, stamp status/sense at [21..24],
// LE uint32 data length at [25..28], then the data payload at [29..].
func buildSCSIResponse(req, data []byte, status, senseKey, asc, ascq byte) []byte {
	out := make([]byte, 29+len(data))
	copy(out[:29], req)
	out[21] = status
	out[22] = senseKey
	out[23] = asc
	out[24] = ascq
	binary.LittleEndian.PutUint32(out[25:29], uint32(len(data)))
	copy(out[29:], data)
	return out
}

func inquiryData(peripheral byte, removable bool, vendor, product string, alloc int) []byte {
	d := make([]byte, 36)
	d[0] = peripheral
	if removable {
		d[1] = 0x80
	}
	d[3] = 0x02
	d[4] = 31
	for i := 8; i < 32; i++ {
		d[i] = ' '
	}
	copy(d[8:16], vendor)
	copy(d[16:32], product)
	copy(d[32:36], "1.00")
	if alloc > 0 && alloc < len(d) {
		d = d[:alloc]
	}
	return d
}

func senseData(sk, asc, ascq byte) []byte {
	d := make([]byte, 18)
	d[0] = 0x70
	d[2] = sk
	d[7] = 10
	d[12] = asc
	d[13] = ascq
	return d
}
