package socvideo

import "encoding/binary"

// HeaderSize is the fixed SOC video frame header length.
const HeaderSize = 86

// Header is the parsed 86-byte SOC frame header (all fields little-endian).
type Header struct {
	EngVersion int16
	HeaderLen  int16

	SourceX, SourceY int
	DestX, DestY     int
	SourceDepth      int
	DestDepth        int

	FrameNumber  int32
	HSize, VSize int

	CompressionMode      int
	JPEGScaleFactor      int
	JPEGTableSelector    int
	JPEGYUVTableMapping  int
	SharpModeSelection   int
	AdvanceTableSelector int
	AdvanceScaleFactor   int
	NumberOfMB           int32

	RC4Enable int
	RC4Reset  int
	Mode420   int

	DownScalingMethod           int
	DifferentialSetting         int
	AnalogDifferentialThreshold int
	DigitalDiffThreshold        int
	AutoMode                    int
	VQMode                      int

	SourceFrameSize  int32
	CompressSize     int32
	CursorX, CursorY int
}

// ParseHeader decodes the 86-byte header and returns the compressed payload
// that follows it.
func ParseHeader(b []byte) (Header, []byte, bool) {
	var h Header
	if len(b) < HeaderSize {
		return h, nil, false
	}
	le16 := func(o int) int { return int(int16(binary.LittleEndian.Uint16(b[o:]))) }
	le32 := func(o int) int32 { return int32(binary.LittleEndian.Uint32(b[o:])) }

	h.EngVersion = int16(le16(0))
	h.HeaderLen = int16(le16(2))
	h.SourceX = le16(4)
	h.SourceY = le16(6)
	h.SourceDepth = le16(8)
	// offset 10 refresh rate, 12 source mode index
	h.DestX = le16(13)
	h.DestY = le16(15)
	h.DestDepth = le16(17)
	// offset 19 dest refresh, 21 mode index
	h.FrameNumber = le32(26)
	h.HSize = le16(30)
	h.VSize = le16(32)
	h.CompressionMode = int(b[42])
	h.JPEGScaleFactor = int(b[43])
	h.JPEGTableSelector = int(b[44])
	h.JPEGYUVTableMapping = int(b[45])
	h.SharpModeSelection = int(b[46])
	h.AdvanceTableSelector = int(b[47])
	h.AdvanceScaleFactor = int(b[48])
	h.NumberOfMB = le32(49)
	h.RC4Enable = int(b[53])
	h.RC4Reset = int(b[54])
	h.Mode420 = int(b[55])
	h.DownScalingMethod = int(b[56])
	h.DifferentialSetting = int(b[57])
	h.AnalogDifferentialThreshold = le16(58)
	h.DigitalDiffThreshold = le16(60)
	h.AutoMode = int(b[63])
	h.VQMode = int(b[64])
	h.SourceFrameSize = le32(65)
	h.CompressSize = le32(69)
	h.CursorX = le16(82)
	h.CursorY = le16(84)

	return h, b[HeaderSize:], true
}
