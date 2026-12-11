package vmedia

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

type FloppyImage struct {
	ImageFile     *os.File
	ImagePath     string
	NumSectors    uint32
	BlockSize     uint32
	ReadOnly      bool
	MediumChanged bool
	ByteOrderLE   bool
	senseKey      byte
	asc           byte
	ascq          byte
}

func NewFloppyImage(path string, readOnly bool) (*FloppyImage, error) {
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
	blockSize := uint32(512)
	numSectors := uint32(stat.Size() / int64(blockSize))
	if stat.Size()%int64(blockSize) != 0 {
		numSectors++
	}
	return &FloppyImage{
		ImageFile:     f,
		ImagePath:     path,
		NumSectors:    numSectors,
		BlockSize:     blockSize,
		ReadOnly:      readOnly,
		MediumChanged: true,
		ByteOrderLE:   true,
	}, nil
}

func (fl *FloppyImage) Close() {
	if fl.ImageFile != nil {
		fl.ImageFile.Close()
		fl.ImageFile = nil
	}
}

func (fl *FloppyImage) setSense(sk, asc, ascq byte) {
	fl.senseKey, fl.asc, fl.ascq = sk, asc, ascq
}

func (fl *FloppyImage) ReadSector(lba, count uint32) ([]byte, error) {
	if lba+count > fl.NumSectors {
		return nil, errors.New("read out of range")
	}
	if count > 256 {
		count = 256
	}
	buf := make([]byte, count*fl.BlockSize)
	offset := int64(lba) * int64(fl.BlockSize)
	_, err := fl.ImageFile.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf, nil
}

func (fl *FloppyImage) HandleSCSICmd(cmdData []byte) (data []byte, status, senseKey, asc, ascq byte) {
	if len(cmdData) < 9 {
		fl.setSense(5, 0x24, 0x00)
		return nil, 1, 5, 0x24, 0x00
	}
	opcode := cmdData[9]
	var cdb [16]byte
	copy(cdb[:], cmdData[9:])

	switch opcode {
	case 0x00: // TEST UNIT READY
		if fl.MediumChanged {
			fl.MediumChanged = false
			fl.setSense(6, 0x28, 0x00)
			return nil, 1, 6, 0x28, 0x00
		}
		return nil, 0, 0, 0, 0

	case 0x03: // REQUEST SENSE
		d := senseData(fl.senseKey, fl.asc, fl.ascq)
		fl.setSense(0, 0, 0)
		alloc := int(cdb[4])
		if alloc > 0 && alloc < len(d) {
			d = d[:alloc]
		}
		return d, 0, 0, 0, 0

	case 0x12: // INQUIRY
		return inquiryData(0x00, true, "AMI", "Virtual Floppy", int(cdb[4])), 0, 0, 0, 0

	case 0x1b: // START STOP UNIT
		return nil, 0, 0, 0, 0

	case 0x1e: // PREVENT ALLOW MEDIUM REMOVAL
		return nil, 0, 0, 0, 0

	case 0x25: // READ CAPACITY (10)
		out := make([]byte, 8)
		binary.BigEndian.PutUint32(out[0:4], fl.NumSectors-1)
		binary.BigEndian.PutUint32(out[4:8], fl.BlockSize)
		return out, 0, 0, 0, 0

	case 0x28: // READ (10)
		lba := binary.BigEndian.Uint32(cdb[2:6])
		length := uint32(binary.BigEndian.Uint16(cdb[7:9]))
		if length == 0 {
			length = 1
		}
		if length > 256 {
			length = 256
		}
		if uint64(lba)+uint64(length) > uint64(fl.NumSectors) {
			fl.setSense(5, 0x21, 0x00)
			return nil, 1, 5, 0x21, 0x00
		}
		d, err := fl.ReadSector(lba, length)
		if err != nil {
			fl.setSense(3, 0x11, 0x00)
			return nil, 1, 3, 0x11, 0x00
		}
		return d, 0, 0, 0, 0

	case 0x2a: // WRITE (10)
		if fl.ReadOnly {
			fl.setSense(7, 0x27, 0x00)
			return nil, 1, 7, 0x27, 0x00
		}
		lba := binary.BigEndian.Uint32(cdb[2:6])
		length := uint32(binary.BigEndian.Uint16(cdb[7:9]))
		if length > 256 {
			fl.setSense(5, 0x26, 0x00)
			return nil, 1, 5, 0x26, 0x00
		}
		if length == 0 {
			length = 1
		}
		if uint64(lba)+uint64(length) > uint64(fl.NumSectors) {
			fl.setSense(5, 0x21, 0x00)
			return nil, 1, 5, 0x21, 0x00
		}
		if len(cmdData) < 29+int(length*fl.BlockSize) {
			fl.setSense(5, 0x26, 0x00)
			return nil, 1, 5, 0x26, 0x00
		}
		offset := int64(lba) * int64(fl.BlockSize)
		if _, err := fl.ImageFile.WriteAt(cmdData[29:29+length*fl.BlockSize], offset); err != nil {
			fl.setSense(3, 0x0C, 0x00)
			return nil, 1, 3, 0x0C, 0x00
		}
		return nil, 0, 0, 0, 0

	case 0x1a: // MODE SENSE (6)
		out := make([]byte, 4)
		out[0] = 0x03
		if fl.ReadOnly {
			out[2] = 0x80
		}
		return out, 0, 0, 0, 0

	default:
		fl.setSense(5, 0x20, 0x00)
		return nil, 1, 5, 0x20, 0x00
	}
}
