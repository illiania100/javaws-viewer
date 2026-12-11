package vmedia

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func makeHDImage(t *testing.T, sectors int, blockSize uint32) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := make([]byte, int64(sectors)*int64(blockSize))
	data[0x0B] = 0x00
	data[0x0C] = 0x02
	data[0x0D] = 0x08
	data[0x1FE] = 0x55
	data[0x1FF] = 0xAA
	for i := int(blockSize); i < len(data); i++ {
		data[i] = byte(i % 251)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHarddiskReadCapacity(t *testing.T) {
	path := makeHDImage(t, 10000, 2048)
	hd, err := NewHarddiskImage(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	if hd.NumSectors != 10000 {
		t.Fatalf("NumSectors=%d want 10000", hd.NumSectors)
	}
	cmd := make([]byte, 30)
	cmd[9] = 0x25
	data, st, _, _, _ := hd.HandleSCSICmd(cmd)
	if st != 0 || len(data) != 8 {
		t.Fatalf("RC st=%d len=%d", st, len(data))
	}
	if got := binary.BigEndian.Uint32(data[0:4]); got != 9999 {
		t.Errorf("lastLBA=%d want 9999", got)
	}
	if got := binary.BigEndian.Uint32(data[4:8]); got != 2048 {
		t.Errorf("blockSize=%d want 2048", got)
	}
}

func TestHarddiskInquiry(t *testing.T) {
	path := makeHDImage(t, 10000, 2048)
	hd, err := NewHarddiskImage(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	cmd := make([]byte, 30)
	cmd[9] = 0x12
	cmd[13] = 36
	data, st, _, _, _ := hd.HandleSCSICmd(cmd)
	if st != 0 || len(data) != 36 || data[0] != 0x00 {
		t.Fatalf("INQUIRY st=%d data=%v", st, data)
	}
}

func TestHarddiskReadFormatCapacities(t *testing.T) {
	path := makeHDImage(t, 10000, 2048)
	hd, err := NewHarddiskImage(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	cmd := make([]byte, 30)
	cmd[9] = 0x23
	data, st, _, _, _ := hd.HandleSCSICmd(cmd)
	if st != 0 || len(data) != 12 {
		t.Fatalf("RFC st=%d len=%d", st, len(data))
	}
	if got := binary.BigEndian.Uint32(data[0:4]); got != 8 {
		t.Errorf("RFC header=%d want 8", got)
	}
	if got := binary.BigEndian.Uint32(data[4:8]); got != 10000 {
		t.Errorf("RFC blocks=%d want 10000", got)
	}
	if got := binary.BigEndian.Uint32(data[8:12]); got != 0x02000800 {
		t.Errorf("RFC blocklen=%#x want 0x02000800", got)
	}
}

func TestHarddiskFATPatch(t *testing.T) {
	path := makeHDImage(t, 20000, 2048)
	hd, err := NewHarddiskImage(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	cmd := make([]byte, 30)
	cmd[9] = 0x28
	binary.BigEndian.PutUint32(cmd[11:15], 0)
	binary.BigEndian.PutUint16(cmd[16:18], 1)
	data, st, _, _, _ := hd.HandleSCSICmd(cmd)
	if st != 0 {
		t.Fatalf("READ LBA0 status=%d", st)
	}
	if len(data) < 0x44 {
		t.Fatalf("len=%d too short", len(data))
	}
	if got := binary.LittleEndian.Uint16(data[0x18:0x1A]); got != 0x3F {
		t.Errorf("spt=%#x want 0x3f", got)
	}
	if got := binary.LittleEndian.Uint16(data[0x1A:0x1C]); got != 0xFF {
		t.Errorf("heads=%#x want 0xff", got)
	}
	if got := binary.LittleEndian.Uint32(data[0x1C:0x20]); got != 0 {
		t.Errorf("hidden=%d want 0", got)
	}
}

func TestHarddiskWriteReadOnly(t *testing.T) {
	path := makeHDImage(t, 1000, 2048)
	hd, err := NewHarddiskImage(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	cmd := make([]byte, 2048+29)
	cmd[9] = 0x2a // WRITE(10)
	binary.BigEndian.PutUint32(cmd[11:15], 5)
	binary.BigEndian.PutUint16(cmd[16:18], 1)
	_, st, sk, asc, _ := hd.HandleSCSICmd(cmd)
	if st != 1 || sk != 7 || asc != 0x27 {
		t.Errorf("WRITE RO=(%d,%d,%02X) want (1,7,27)", st, sk, asc)
	}
}
