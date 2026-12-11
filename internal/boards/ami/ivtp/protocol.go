// Package protocol implements the AMI IVTP packet framing and USB HID report
// formats used by the JViewer KVM console.
package ivtp

import "encoding/binary"

// IVTP message types.
const (
	TypeHIDPacket             int16 = 1
	TypeSetBandwidth          int16 = 2
	TypeSetFPS                int16 = 3
	TypePauseRedirection      int16 = 4
	TypeRefreshVideoScreen    int16 = 5
	TypeResumeRedirection     int16 = 6
	TypeSetCompressionType    int16 = 7
	TypeStopSessionImmediate  int16 = 8
	TypeBlankScreen           int16 = 9
	TypeGetUSBMouseMode       int16 = 10
	TypeGetFullScreen         int16 = 11
	TypeEnableEncryption      int16 = 12
	TypeDisableEncryption     int16 = 13
	TypeEncryptionStatus      int16 = 14
	TypeInitialEncryption     int16 = 15
	TypeBWDetectReq           int16 = 16
	TypeBWDetectResp          int16 = 17
	TypeValidateVideoSession  int16 = 18
	TypeValidateSessionResp   int16 = 19
	TypeGetKeyboardLED        int16 = 20
	TypeGetWebToken           int16 = 21
	TypeMaxSessionClosing     int16 = 22
	TypeSessionAccepted       int16 = 23
	TypeMediaState            int16 = 24
	TypeVideoFragment         int16 = 25
	TypeWebPreviewerSession   int16 = 26
	TypeWebPreviewerCapture   int16 = 27
	TypeSetMouseMode          int16 = 28
	TypeKVMSharing            int16 = 32
	TypeKVMSocketStatus       int16 = 33
	TypePowerStatus           int16 = 34
	TypePowerControlRequest   int16 = 35
	TypePowerControlResponse  int16 = 36
	TypeConfServiceStatus     int16 = 37
	TypeMouseMediaInfo        int16 = 38
	TypeGetActiveClients      int16 = 39
	TypeGetUserMacro          int16 = 40
	TypeSetUserMacro          int16 = 41
	TypeIPMIRequest           int16 = 48
	TypeIPMIResponse          int16 = 49
	TypeSetNextMaster         int16 = 50
	TypeDisplayLockSet        int16 = 51
	TypeDisplayControlStatus  int16 = 52
	TypeMediaLicenseStatus    int16 = 53
	TypeKVMDisconnect         int16 = 54
	TypeSetKeyboardLang       int16 = 55
	TypeMediaFreeInstance     int16 = 56
	TypeHWCursor              int16 = 4098
	TypeGetVideoEngineConfigs int16 = 4099
	TypeSetVideoEngineConfigs int16 = 4100
)

// Power control commands, carried in the header status of
// TypePowerControlRequest (mirrors KVMClient.sendPowerControlCommand).
const (
	PowerCmdOffImmediate    byte = 0
	PowerCmdOn              byte = 1
	PowerCmdCycle           byte = 2
	PowerCmdHardReset       byte = 3
	PowerCmdOrderlyShutdown byte = 5
)

// HdrSize is the fixed IVTP packet header size.
const HdrSize = 8

// Header is an IVTP packet header. Fields are little-endian on the wire.
type Header struct {
	Type   int16
	Size   int32
	Status int16
}

// Encode serialises the header into an 8-byte slice.
func (h Header) Encode() []byte {
	b := make([]byte, HdrSize)
	binary.LittleEndian.PutUint16(b[0:], uint16(h.Type))
	binary.LittleEndian.PutUint32(b[2:], uint32(h.Size))
	binary.LittleEndian.PutUint16(b[6:], uint16(h.Status))
	return b
}

// DecodeHeader parses an 8-byte header.
func DecodeHeader(b []byte) Header {
	return Header{
		Type:   int16(binary.LittleEndian.Uint16(b[0:])),
		Size:   int32(binary.LittleEndian.Uint32(b[2:])),
		Status: int16(binary.LittleEndian.Uint16(b[6:])),
	}
}

// Packet builds a full packet: header + body.
func Packet(typ int16, status int16, body []byte) []byte {
	h := Header{Type: typ, Size: int32(len(body)), Status: status}
	out := make([]byte, HdrSize+len(body))
	copy(out, h.Encode())
	copy(out[HdrSize:], body)
	return out
}

// Control builds a header-only control packet.
func Control(typ int16, status int16) []byte {
	return Header{Type: typ, Size: 0, Status: status}.Encode()
}
