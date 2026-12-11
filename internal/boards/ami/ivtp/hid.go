package ivtp

import "encoding/binary"

// USB HID device/protocol identifiers used in the IUSB framing header.
const (
	iusbDevKeyboard = 48
	iusbDevMouse    = 49
	iusbProtoKeybd  = 16
	iusbProtoMouse  = 32
)

var iusbSignature = []byte{'I', 'U', 'S', 'B', ' ', ' ', ' ', ' ', 0}

// buildHID assembles a complete IVTP_HID_PKT message carrying an IUSB report.
func buildHID(devType, protocol, iface byte, payload []byte, seq uint32) []byte {
	total := 41 + len(payload)
	rep := make([]byte, total)
	// IVTP header.
	h := Header{Type: TypeHIDPacket, Size: int32(total - HdrSize), Status: 0}
	copy(rep, h.Encode())
	// IUSB header.
	copy(rep[8:], iusbSignature[:8])
	rep[16] = 1
	rep[17] = 0
	rep[18] = 32
	rep[19] = 0 // checksum placeholder
	binary.LittleEndian.PutUint32(rep[20:], uint32(len(payload)+1))
	rep[24] = 0
	rep[25] = devType
	rep[26] = protocol
	rep[27] = 0x80 // from remote
	rep[28] = 2    // device number
	rep[29] = iface
	rep[30] = 0
	rep[31] = 0
	binary.LittleEndian.PutUint32(rep[32:], seq)
	rep[36] = 0
	rep[37] = 0
	rep[38] = 0
	rep[39] = 0
	rep[40] = byte(len(payload))
	copy(rep[41:], payload)
	// Checksum over bytes [8,40) stored at offset 19.
	var sum byte
	for i := 8; i < 40; i++ {
		sum += rep[i]
	}
	rep[19] = -sum
	return rep
}

// KeyboardReport builds a boot-protocol keyboard report message.
// modifiers: HID modifier bitmask; keys: up to 6 USB HID usage IDs.
func KeyboardReport(modifiers byte, keys []byte, seq uint32) []byte {
	payload := make([]byte, 8)
	payload[0] = modifiers
	payload[1] = 0
	for i := 0; i < 6 && i < len(keys); i++ {
		payload[2+i] = keys[i]
	}
	return buildHID(iusbDevKeyboard, iusbProtoKeybd, 0, payload, seq)
}

// MouseRelativeReport builds a relative-mouse report message.
func MouseRelativeReport(buttons byte, dx, dy, wheel int8, seq uint32) []byte {
	payload := []byte{buttons, byte(dx), byte(dy), byte(wheel)}
	return buildHID(iusbDevMouse, iusbProtoMouse, 1, payload, seq)
}

// MouseAbsoluteReport builds an absolute-mouse report message. The coordinates
// are the raw 0..32767 scaled values expected by the firmware.
func MouseAbsoluteReport(buttons byte, x, y int16, wheel int8, seq uint32) []byte {
	payload := make([]byte, 6)
	payload[0] = buttons
	binary.LittleEndian.PutUint16(payload[1:], uint16(x))
	binary.LittleEndian.PutUint16(payload[3:], uint16(y))
	payload[5] = byte(wheel)
	return buildHID(iusbDevMouse, iusbProtoMouse, 1, payload, seq)
}
