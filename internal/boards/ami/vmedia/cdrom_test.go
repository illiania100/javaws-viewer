package vmedia

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestCDROMReadCapacity(t *testing.T) {
	iso := NewCDROMImage(make([]byte, 2048*100), 100)
	cmd := make([]byte, 30)
	cmd[9] = 0x25 // READ CAPACITY
	// First READ CAPACITY reports UNIT ATTENTION (medium changed).
	_, st, sk, asc, asq := iso.HandleSCSICmd(cmd)
	if st != 1 || sk != 6 || asc != 0x28 || asq != 0 {
		t.Errorf("first RC status triple=(%d,%d,%02X,%02X) want (1,6,28,00)", st, sk, asc, asq)
	}
	data, st, _, _, _ := iso.HandleSCSICmd(cmd)
	if st != 0 {
		t.Fatalf("second RC status=%d", st)
	}
	if len(data) != 8 {
		t.Fatalf("len=%d want 8", len(data))
	}
	if got := binary.BigEndian.Uint32(data[0:4]); got != 99 {
		t.Errorf("lastLBA=%d want 99", got)
	}
	if got := binary.BigEndian.Uint32(data[4:8]); got != 2048 {
		t.Errorf("blockSize=%d want 2048", got)
	}
}

func TestCDROMTUR(t *testing.T) {
	iso := NewCDROMImage(make([]byte, 2048*10), 10)
	cmd := make([]byte, 30)
	cmd[9] = 0x00
	_, st, sk, asc, _ := iso.HandleSCSICmd(cmd)
	if st != 1 || sk != 6 || asc != 0x28 {
		t.Errorf("first TUR=(%d,%d,%02X) want (1,6,28)", st, sk, asc)
	}
	_, st, sk, asc, _ = iso.HandleSCSICmd(cmd)
	if st != 0 || sk != 0 || asc != 0 {
		t.Errorf("second TUR=(%d,%d,%02X) want (0,0,00)", st, sk, asc)
	}
}

func TestCDROMInquiryRequestSense(t *testing.T) {
	iso := NewCDROMImage(make([]byte, 2048*10), 10)
	inq := make([]byte, 30)
	inq[9] = 0x12
	inq[13] = 36 // CDB+4 allocation length
	data, st, _, _, _ := iso.HandleSCSICmd(inq)
	if st != 0 || len(data) != 36 || data[0] != 0x05 || data[1]&0x80 == 0 {
		t.Fatalf("INQUIRY data=%v status=%d", data, st)
	}
	// TUR raises UNIT ATTENTION, REQUEST SENSE returns it once then NO SENSE.
	tur := make([]byte, 30)
	iso.HandleSCSICmd(tur)
	rs := make([]byte, 30)
	rs[9] = 0x03
	rs[13] = 18
	data, st, _, _, _ = iso.HandleSCSICmd(rs)
	if st != 0 || len(data) != 18 || data[2] != 6 || data[12] != 0x28 {
		t.Fatalf("sensedata=%v status=%d", data, st)
	}
	data, _, _, _, _ = iso.HandleSCSICmd(rs)
	if data[2] != 0 || data[12] != 0 {
		t.Errorf("second REQUEST SENSE=%v want NO SENSE", data)
	}
}

func TestCDROMRead(t *testing.T) {
	data := make([]byte, 2048*10)
	for i := range data {
		data[i] = byte(i % 251)
	}
	iso := NewCDROMImage(data, 10)
	iso.FirstTUR = false
	cmd := make([]byte, 30)
	cmd[9] = 0x28 // READ(10)
	binary.BigEndian.PutUint32(cmd[11:15], 2)
	binary.BigEndian.PutUint16(cmd[16:18], 3)
	out, st, _, _, _ := iso.HandleSCSICmd(cmd)
	if st != 0 {
		t.Fatalf("READ status=%d", st)
	}
	if !bytes.Equal(out, data[2*2048:5*2048]) {
		t.Error("read data mismatch")
	}
}

func TestCDROMReadTOC(t *testing.T) {
	iso := NewCDROMImage(make([]byte, 2048*45000), 45000)
	iso.FirstTUR = false
	cmd := make([]byte, 30)
	cmd[9] = 0x43
	out, st, _, _, _ := iso.HandleSCSICmd(cmd)
	if st != 0 {
		t.Fatalf("TOC status=%d", st)
	}
	if len(out) < 20 {
		t.Fatalf("toc len=%d", len(out))
	}
	if binary.BigEndian.Uint16(out[0:2]) != 0x0012 {
		t.Errorf("toc length=%04x want 0012", binary.BigEndian.Uint16(out[0:2]))
	}
	if out[2] != 1 || out[3] != 1 {
		t.Errorf("toc tracks first=%d last=%d want 1,1", out[2], out[3])
	}
	if binary.BigEndian.Uint32(out[8:12]) != 0 {
		t.Errorf("track1 addr=%d want 0", binary.BigEndian.Uint32(out[8:12]))
	}
	if out[16] != 10 {
		t.Errorf("leadout min=%d want 10", out[16])
	}
}

func TestBuildSCSIResponseFraming(t *testing.T) {
	req := make([]byte, 62)
	for i := range req {
		req[i] = byte(i)
	}
	out := buildSCSIResponse(req, []byte("ABCD"), 1, 6, 0x28, 0)
	if len(out) != 33 {
		t.Fatalf("len=%d want 33", len(out))
	}
	if out[21] != 1 || out[22] != 6 || out[23] != 0x28 || out[24] != 0 {
		t.Errorf("status bytes=%v", out[21:25])
	}
	if got := binary.LittleEndian.Uint32(out[25:29]); got != 4 {
		t.Errorf("dataLen LE=%d want 4", got)
	}
	if !bytes.Equal(out[:21], req[:21]) || !bytes.Equal(out[29:], []byte("ABCD")) {
		t.Errorf("prefix/data mismatch: %v", out)
	}
}
