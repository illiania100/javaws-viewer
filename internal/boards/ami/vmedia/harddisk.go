package vmedia

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

type HarddiskImage struct {
	ImageFile     *os.File
	ImagePath     string
	NumSectors    uint32
	BlockSize     uint32
	ReadOnly      bool
	MediumChanged bool
	ByteOrderLE   bool // true = little-endian wire (default)
	senseKey      byte
	asc           byte
	ascq          byte
}

func NewHarddiskImage(path string, readOnly bool) (*HarddiskImage, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0644)
	if err != nil {
		if readOnly {
			f, err = os.Open(path)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	blockSize := uint32(2048)
	numSectors := uint32(stat.Size() / int64(blockSize))
	if stat.Size()%int64(blockSize) != 0 {
		numSectors++
	}
	return &HarddiskImage{
		ImageFile:     f,
		ImagePath:     path,
		NumSectors:    numSectors,
		BlockSize:     blockSize,
		ReadOnly:      readOnly,
		MediumChanged: true,
		ByteOrderLE:   true,
	}, nil
}

func (hd *HarddiskImage) Close() {
	if hd.ImageFile != nil {
		hd.ImageFile.Close()
		hd.ImageFile = nil
	}
}

func (hd *HarddiskImage) setSense(sk, asc, ascq byte) {
	hd.senseKey, hd.asc, hd.ascq = sk, asc, ascq
}

func (hd *HarddiskImage) ReadSector(lba, count uint32) ([]byte, error) {
	if lba+count > hd.NumSectors {
		return nil, errors.New("read out of range")
	}
	if count > 256 {
		count = 256
	}
	buf := make([]byte, count*hd.BlockSize)
	offset := int64(lba) * int64(hd.BlockSize)
	_, err := hd.ImageFile.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf, nil
}

func (hd *HarddiskImage) WriteSector(lba, count uint32, data []byte) error {
	if hd.ReadOnly {
		return errors.New("write protected")
	}
	if lba+count > hd.NumSectors {
		return errors.New("write out of range")
	}
	if count > 256 {
		count = 256
	}
	offset := int64(lba) * int64(hd.BlockSize)
	_, err := hd.ImageFile.WriteAt(data[:count*hd.BlockSize], offset)
	return err
}

func (hd *HarddiskImage) patchFATBPB(data []byte) {
	if len(data) < 0x41 {
		return
	}
	if data[0x1FE] != 0x55 || data[0x1FF] != 0xAA {
		return
	}
	if hd.NumSectors > 0x3EC0 { // 16064 sectors
		binary.LittleEndian.PutUint16(data[0x18:0x1A], 0x3F)
		binary.LittleEndian.PutUint16(data[0x1A:0x1C], 0xFF)
		binary.LittleEndian.PutUint32(data[0x1C:0x20], 0)
		binary.LittleEndian.PutUint32(data[0x24:0x28], 0)
		binary.LittleEndian.PutUint32(data[0x40:0x44], 0)
	} else {
		binary.LittleEndian.PutUint16(data[0x18:0x1A], 0x3F)
		binary.LittleEndian.PutUint16(data[0x1A:0x1C], 0xFF)
		binary.LittleEndian.PutUint32(data[0x1C:0x20], 0)
		binary.LittleEndian.PutUint32(data[0x24:0x28], 0)
	}
}

func (hd *HarddiskImage) HandleSCSICmd(cmdData []byte) (data []byte, status, senseKey, asc, ascq byte) {
	if len(cmdData) < 9 {
		hd.setSense(5, 0x24, 0x00)
		return nil, 1, 5, 0x24, 0x00
	}
	opcode := cmdData[9]
	var cdb [16]byte
	copy(cdb[:], cmdData[9:])

	switch opcode {
	case 0x00: // TEST UNIT READY
		if hd.MediumChanged {
			hd.MediumChanged = false
			hd.setSense(6, 0x28, 0x00)
			return nil, 1, 6, 0x28, 0x00
		}
		return nil, 0, 0, 0, 0

	case 0x03: // REQUEST SENSE
		d := senseData(hd.senseKey, hd.asc, hd.ascq)
		hd.setSense(0, 0, 0)
		alloc := int(cdb[4])
		if alloc > 0 && alloc < len(d) {
			d = d[:alloc]
		}
		return d, 0, 0, 0, 0

	case 0x12: // INQUIRY
		return inquiryData(0x00, false, "AMI", "Virtual Disk", int(cdb[4])), 0, 0, 0, 0

	case 0x1b: // START STOP UNIT
		return nil, 0, 0, 0, 0

	case 0x1e: // PREVENT ALLOW MEDIUM REMOVAL
		return nil, 0, 0, 0, 0

	case 0x23: // READ FORMAT CAPACITIES
		out := make([]byte, 12)
		binary.BigEndian.PutUint32(out[0:4], 8)
		binary.BigEndian.PutUint32(out[4:8], hd.NumSectors)
		binary.BigEndian.PutUint32(out[8:12], 0x02000000|hd.BlockSize)
		return out, 0, 0, 0, 0

	case 0x25: // READ CAPACITY (10)
		out := make([]byte, 8)
		binary.BigEndian.PutUint32(out[0:4], hd.NumSectors-1)
		binary.BigEndian.PutUint32(out[4:8], hd.BlockSize)
		return out, 0, 0, 0, 0

	case 0x28, 0xa8: // READ (10/12)
		lba := binary.BigEndian.Uint32(cdb[2:6])
		var length uint32
		if opcode == 0x28 {
			length = uint32(binary.BigEndian.Uint16(cdb[7:9]))
		} else {
			length = binary.BigEndian.Uint32(cdb[6:10])
		}
		if length == 0 {
			length = 1
		}
		if length > 256 {
			length = 256
		}
		if uint64(lba)+uint64(length) > uint64(hd.NumSectors) {
			hd.setSense(5, 0x21, 0x00)
			return nil, 1, 5, 0x21, 0x00
		}
		d, err := hd.ReadSector(lba, length)
		if err != nil {
			hd.setSense(3, 0x11, 0x00)
			return nil, 1, 3, 0x11, 0x00
		}
		if lba == 0 && hd.NumSectors > 0x3EC0 {
			hd.patchFATBPB(d)
		}
		return d, 0, 0, 0, 0

	case 0x2a: // WRITE (10)
		if hd.ReadOnly {
			hd.setSense(7, 0x27, 0x00)
			return nil, 1, 7, 0x27, 0x00
		}
		lba := binary.BigEndian.Uint32(cdb[2:6])
		length := uint32(binary.BigEndian.Uint16(cdb[7:9]))
		if length > 256 {
			hd.setSense(5, 0x26, 0x00)
			return nil, 1, 5, 0x26, 0x00
		}
		if length == 0 {
			length = 1
		}
		if uint64(lba)+uint64(length) > uint64(hd.NumSectors) {
			hd.setSense(5, 0x21, 0x00)
			return nil, 1, 5, 0x21, 0x00
		}
		if len(cmdData) < 29+int(length*hd.BlockSize) {
			hd.setSense(5, 0x26, 0x00)
			return nil, 1, 5, 0x26, 0x00
		}
		// Preserve original BPB geometry when writing LBA0 (undo the read patch).
		if lba == 0 && hd.NumSectors > 0x3EC0 {
			if orig, err := hd.ReadSector(0, 1); err == nil {
				dataBuf := cmdData[29:]
				if len(dataBuf) >= 0x44 && len(orig) >= 0x44 {
					copy(dataBuf[0x18:0x1C], orig[0x18:0x1C])
					copy(dataBuf[0x1C:0x20], orig[0x1C:0x20])
					copy(dataBuf[0x24:0x28], orig[0x24:0x28])
				}
			}
		}
		if err := hd.WriteSector(lba, length, cmdData[29:]); err != nil {
			hd.setSense(3, 0x0C, 0x00)
			return nil, 1, 3, 0x0C, 0x00
		}
		return nil, 0, 0, 0, 0

	case 0x1a: // MODE SENSE (6)
		out := make([]byte, 4)
		out[0] = 0x03
		if hd.ReadOnly {
			out[2] = 0x80
		}
		return out, 0, 0, 0, 0

	case 0x5a: // MODE SENSE (10)
		pageCode := cdb[2] & 0x3f
		if pageCode != 0x05 {
			hd.setSense(5, 0x24, 0x00)
			return nil, 1, 5, 0x24, 0x00
		}
		out := make([]byte, 40)
		binary.BigEndian.PutUint16(out[0:2], 0x0026)
		if hd.ReadOnly {
			out[2] = 0x80
		}
		out[8] = 0x05 // page code
		out[9] = 0x1e // page length 30
		if hd.BlockSize == 512 && hd.NumSectors == 2880 {
			binary.BigEndian.PutUint16(out[10:12], 0x01f4)
			out[18] = 5
			out[19] = 0x1e
			binary.BigEndian.PutUint16(out[22:24], 0x012c)
			binary.BigEndian.PutUint16(out[28:30], 0x012c)
			binary.BigEndian.PutUint16(out[26:28], 2880)
		} else {
			binary.BigEndian.PutUint16(out[10:12], 0xf000)
		}
		return out, 0, 0, 0, 0

	default:
		hd.setSense(5, 0x20, 0x00)
		return nil, 1, 5, 0x20, 0x00
	}
}
