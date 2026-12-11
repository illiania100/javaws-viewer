package vmedia

import (
	"encoding/binary"
	"fmt"
)

// HandleSCSICmd executes one SCSI command. cmdData is the IUSB payload
// (CDB at offset 9). It returns the data bytes plus the SCSI status and
// sense triple (status 0 = GOOD). Response framing (29-byte result header)
// is applied by the caller via buildSCSIResponse.
type CDROMImage struct {
	ImageData  []byte
	NumSectors int
	FirstTUR   bool // true until first TUR/READ CAPACITY (reports UNIT ATTENTION)
	senseKey   byte
	asc        byte
	ascq       byte
}

func NewCDROMImage(data []byte, numSectors int) *CDROMImage {
	return &CDROMImage{
		ImageData:  data,
		NumSectors: numSectors,
		FirstTUR:   true,
	}
}

func (iso *CDROMImage) setSense(sk, asc, ascq byte) {
	iso.senseKey, iso.asc, iso.ascq = sk, asc, ascq
}

func (iso *CDROMImage) unitAttention() ([]byte, byte, byte, byte, byte) {
	iso.setSense(6, 0x28, 0x00) // UNIT ATTENTION / NOT READY TO READY CHANGE
	return nil, 1, 6, 0x28, 0x00
}

func (iso *CDROMImage) HandleSCSICmd(cmdData []byte) (data []byte, status, senseKey, asc, ascq byte) {
	if len(cmdData) < 9 {
		iso.setSense(5, 0x24, 0x00)
		return nil, 1, 5, 0x24, 0x00
	}
	opcode := cmdData[9]
	var cdb [16]byte
	copy(cdb[:], cmdData[9:])

	switch opcode {
	case 0x00: // TEST UNIT READY
		if iso.FirstTUR {
			iso.FirstTUR = false
			return iso.unitAttention()
		}
		return nil, 0, 0, 0, 0

	case 0x03: // REQUEST SENSE
		d := senseData(iso.senseKey, iso.asc, iso.ascq)
		iso.setSense(0, 0, 0)
		alloc := int(cdb[4])
		if alloc > 0 && alloc < len(d) {
			d = d[:alloc]
		}
		return d, 0, 0, 0, 0

	case 0x12: // INQUIRY
		return inquiryData(0x05, true, "AMI", "Virtual CDROM", int(cdb[4])), 0, 0, 0, 0

	case 0x1b: // START STOP UNIT
		return nil, 0, 0, 0, 0

	case 0x25: // READ CAPACITY (10)
		if iso.FirstTUR {
			iso.FirstTUR = false
			return iso.unitAttention()
		}
		out := make([]byte, 8)
		binary.BigEndian.PutUint32(out[0:4], uint32(iso.NumSectors-1))
		binary.BigEndian.PutUint32(out[4:8], 2048)
		return out, 0, 0, 0, 0

	case 0x28, 0xa8, 0x88: // READ (10/12/16)
		if iso.FirstTUR {
			iso.FirstTUR = false
			return iso.unitAttention()
		}
		var lba uint64
		var length uint32
		switch opcode {
		case 0x28: // READ(10): LBA CDB[2:6], length CDB[7:9]
			lba = uint64(binary.BigEndian.Uint32(cdb[2:6]))
			length = uint32(binary.BigEndian.Uint16(cdb[7:9]))
		case 0xa8: // READ(12): LBA CDB[2:6], length CDB[6:10]
			lba = uint64(binary.BigEndian.Uint32(cdb[2:6]))
			length = binary.BigEndian.Uint32(cdb[6:10])
		case 0x88: // READ(16): LBA CDB[2:10], length CDB[10:14]
			lba = binary.BigEndian.Uint64(cdb[2:10])
			length = binary.BigEndian.Uint32(cdb[10:14])
		}
		fmt.Printf("[vmedia] READ opcode=0x%02X lba=%d len=%d\n", opcode, lba, length)
		if length == 0 {
			length = 1
		}
		if length > SCSI_MAX_READ_BLKS {
			length = SCSI_MAX_READ_BLKS
		}
		if lba+uint64(length) > uint64(iso.NumSectors) {
			iso.setSense(5, 0x21, 0x00)
			return nil, 1, 5, 0x21, 0x00
		}
		start := int(lba) * 2048
		end := start + int(length)*2048
		if end > len(iso.ImageData) {
			end = len(iso.ImageData)
		}
		return iso.ImageData[start:end], 0, 0, 0, 0

	case 0x43: // READ TOC
		if iso.FirstTUR {
			iso.FirstTUR = false
		}
		toc := make([]byte, 20)
		binary.BigEndian.PutUint16(toc[0:2], 0x0012)
		toc[2] = 1 // first track
		toc[3] = 1 // last track
		// Track 1 descriptor: 00 14 01 00 + LBA address 0
		toc[5] = 0x14
		toc[6] = 0x01
		// Leadout descriptor: 00 16 AA 00 + MSF of (numSectors+150)
		toc[13] = 0x16
		toc[14] = 0xaa
		n := iso.NumSectors + 150
		toc[16] = byte(n / 4500)
		toc[17] = byte((n % 4500) / 75)
		toc[18] = byte(n % 75)
		// Clamp to allocation length (BE uint16 at CDB[7..8])
		alloc := int(binary.BigEndian.Uint16(cdb[7:9]))
		if alloc > 0 && alloc < len(toc) {
			toc = toc[:alloc]
		}
		return toc, 0, 0, 0, 0

	default:
		iso.setSense(5, 0x20, 0x00)
		return nil, 1, 5, 0x20, 0x00
	}
}
