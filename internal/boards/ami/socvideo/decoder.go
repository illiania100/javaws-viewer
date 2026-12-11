package socvideo

// Decoder is a port of the AMI JViewer-SOC video Decoder. A single Decoder
// must be reused across frames because differential (pass-2) and VQ modes
// depend on state carried over from previous frames.
type Decoder struct {
	// Persistent output buffer (RGB, packed 3 bytes per pixel).
	rgb  []byte
	rgbW int
	rgbH int

	// Persistent chroma/luma cache used by pass-2 decoding.
	prevYUV []int

	// Huffman tables.
	htdc [4]*huffTable
	htac [4]*huffTable

	// Color conversion tables.
	calcY   [256]int
	calcCrR [256]int
	calcCbB [256]int
	calcCrG [256]int
	calcCbG [256]int
	rl      [1408]byte
	rlShort [1408]int

	// Quantization tables: 0 normal-Y, 1 normal-UV, 2 pass2-Y, 3 pass2-UV.
	qt [4][64]int64

	// Per-frame scalar state.
	w                          []uint32
	newbits                    int
	index                      int
	scalefactor, scalefactorUV int
	advScale, advScaleUV       int
	selector, advSelector      int
	mapping                    int

	mode420        int
	width, height  int
	realW, realH   int
	tmpW16, tmpH16 int
	txb, tyb       int

	dct  [384]int
	yuv  [768]int
	work [64]int

	prevW, prevH int

	dcy  int16
	dccb int16
	dccr int16

	// VQ color cache.
	vqIndex [4]int
	vqColor [4]int64
	vqBits  int

	// bit peeking result.
	signedWord int16

	// RC4 keystream state.
	rc4Decoded bool
	rc4S       [256]int
	rc4X, rc4Y int
	rc4Key     []byte
}

// NewDecoder constructs a Decoder with all precomputed tables initialised.
func NewDecoder() *Decoder {
	d := &Decoder{}
	d.rc4Key = []byte("fedcba9876543210")
	for i := 0; i < 4; i++ {
		d.htdc[i] = newHuffTable()
		d.htac[i] = newHuffTable()
	}
	d.initColorTable()
	d.initRangeLimit()
	d.initHuffmanTables()
	return d
}

func (d *Decoder) initRangeLimit() {
	// [0,256) = 0; [256,512) = n; [512,896) = -1 (255);
	// [896,1280) = 0; [1280,1408) = n.
	for n := 0; n < 1408; n++ {
		d.rl[n] = 0
		d.rlShort[n] = 0
	}
	for n := 0; n < 256; n++ {
		d.rl[256+n] = byte(n)
		d.rlShort[256+n] = n
	}
	for n := 512; n < 896; n++ {
		d.rl[n] = 0xFF // -1 as byte
		d.rlShort[n] = 255
	}
	for n := 896; n < 1280; n++ {
		d.rl[n] = 0
		d.rlShort[n] = 0
	}
	for n := 1280; n < 1408; n++ {
		d.rl[n] = byte(n)
		d.rlShort[n] = n & 0xFF
	}
}

func fixG(v float64) int { return int(v*65536.0 + 0.5) }

func (d *Decoder) initColorTable() {
	n := 65536
	n2 := n >> 1
	n4 := -128
	for i := 0; i < 256; i++ {
		d.calcCrR[i] = (fixG(1.597656)*n4 + n2) >> 16
		d.calcCbB[i] = (fixG(2.015625)*n4 + n2) >> 16
		d.calcCrG[i] = (-fixG(0.8125) * n4) + n2
		d.calcCrG[i] = d.calcCrG[i] >> 16
		d.calcCbG[i] = (-fixG(0.390625) * n4) + n2
		d.calcCbG[i] = d.calcCbG[i] >> 16
		n4++
	}
	n4 = -16
	for i := 0; i < 256; i++ {
		d.calcY[i] = (fixG(1.164)*n4 + n2) >> 16
		n4++
	}
}

// ---------------------------------------------------------------------------
// Huffman tables
// ---------------------------------------------------------------------------

type huffTable struct {
	length [17]int
	minor  [17]int16
	major  [17]int16
	v      [65536]int16
	lenTbl [65536]byte
}

func newHuffTable() *huffTable {
	t := &huffTable{}
	t.lenTbl[0] = 2
	return t
}

func wordHiLo(hi, lo int) int {
	return ((hi & 0xFF) << 8) | (lo & 0xFF)
}

func (t *huffTable) load(nrcodes []byte, values []int16, code []int32) {
	for by2 := 1; by2 <= 16; by2++ {
		t.length[by2] = int(nrcodes[by2])
	}
	n := 0
	for by := 1; by <= 16; by++ {
		for by2 := 0; by2 < t.length[by]; by2++ {
			t.v[wordHiLo(by, by2)] = values[n]
			n++
		}
	}
	n2 := 0
	for by := 1; by <= 16; by++ {
		t.minor[by] = int16(n2)
		for by2 := 1; by2 <= t.length[by]; by2++ {
			n2++
		}
		t.major[by] = int16(n2 - 1)
		n2 *= 2
		if t.length[by] == 0 {
			t.minor[by] = -1
			t.major[by] = 0
		}
	}
	t.lenTbl[0] = 2
	n = 2
	for i := 1; i < 65535; i++ {
		if i < int(code[n]) {
			t.lenTbl[i] = byte(code[n+1] & 0xFF)
		} else {
			n += 2
			t.lenTbl[i] = byte(code[n+1] & 0xFF)
		}
	}
}

func (d *Decoder) initHuffmanTables() {
	d.htdc[0].load(stdDCLuminanceNRCodes[:], stdDCLuminanceValues[:], dcLuminanceHuffmanCode)
	d.htac[0].load(stdACLuminanceNRCodes[:], stdACLuminanceValues[:], acLuminanceHuffmanCode)
	d.htdc[1].load(stdDCChrominanceNRCodes[:], stdDCChrominanceValues[:], dcChrominanceHuffmanCode)
	d.htac[1].load(stdACChrominanceNRCodes[:], stdACChrominanceValues[:], acChrominanceHuffmanCode)
}

// ---------------------------------------------------------------------------
// Quantization tables
// ---------------------------------------------------------------------------

func setQuant(base *[64]int8, scale int) [64]int {
	var out [64]byte
	for n := 0; n < 64; n++ {
		v := int(base[n]) * 16 / scale
		if v <= 0 {
			v = 1
		}
		if v > 255 {
			v = 255
		}
		out[zigzag[n]] = byte(v)
	}
	var res [64]int
	for n := 0; n < 64; n++ {
		res[n] = int(out[zigzag[n]])
	}
	return res
}

var quantF = [8]float32{1.0, 1.3870399, 1.306563, 1.1758755, 1.0, 0.78569496, 0.5411961, 0.27589938}

func buildQT(base *[64]int8, scale int) [64]int64 {
	v := setQuant(base, scale)
	var out [64]int64
	n := 0
	for r := 0; r < 8; r++ {
		for c := 0; c < 8; c++ {
			// Java: int n4 = (int)((float)lArray[n] * (fArray[r]*fArray[c]));
			n4 := int32(float32(v[n]) * (quantF[r] * quantF[c]))
			out[n] = int64(n4) * 65536
			n++
		}
	}
	return out
}

func (d *Decoder) loadQuantTables() {
	y := quantTablesY[d.selector]
	uv := quantTablesY[d.selector]
	if d.mapping != 1 {
		uv = quantTablesUV[d.selector]
	}
	d.qt[0] = buildQT(y, d.scalefactor)
	d.qt[1] = buildQT(uv, d.scalefactorUV)
	d.qt[2] = buildQT(quantTablesY[d.advSelector], d.advScale)
	uv2 := quantTablesY[d.advSelector]
	if d.mapping != 1 {
		uv2 = quantTablesUV[d.advSelector]
	}
	d.qt[3] = buildQT(uv2, d.advScaleUV)
}

// ---------------------------------------------------------------------------
// Bit reader
// ---------------------------------------------------------------------------

func (d *Decoder) lookBits(n int) int16 {
	return int16(uint16(d.w[0] >> uint(32-n)))
}

func (d *Decoder) skipBits(n int) {
	if d.newbits-n <= 0 {
		idx := d.index
		if idx > len(d.w)-1 {
			idx = len(d.w) - 1
		}
		cur := uint64(d.w[idx])
		w0 := uint64(d.w[0])
		w1 := uint64(d.w[1])
		d.w[0] = uint32(w0<<uint(n)) | uint32((w1|(cur>>uint(d.newbits)))>>uint(32-n))
		d.w[1] = uint32(cur << uint(n-d.newbits))
		d.newbits = 32 + d.newbits - n
		d.index++
	} else {
		w0 := uint64(d.w[0])
		w1 := uint64(d.w[1])
		d.w[0] = uint32(w0<<uint(n)) | uint32(w1>>uint(32-n))
		d.w[1] = uint32(w1 << uint(n))
		d.newbits -= n
	}
}

func (d *Decoder) negPow2(n int) int16 { return int16(1 - (1 << n)) }

func (d *Decoder) getBits(n int) int {
	v := int(d.lookBits(n))
	if (1<<uint(n-1))&v == 0 {
		v = int(int16(v + int(d.negPow2(n))))
	}
	d.skipBits(n)
	return v
}

// ---------------------------------------------------------------------------
// Entropy decode
// ---------------------------------------------------------------------------

func (d *Decoder) decodeDataUnit(dcNr, acNr int, pred *int16, base int) {
	for i := range d.dct {
		d.dct[i] = 0
	}
	htdc := d.htdc[dcNr]
	by7 := int(htdc.lenTbl[(d.w[0]>>16)&0xFFFF])
	s2 := int(d.lookBits(by7))
	d.skipBits(by7)
	by3 := int(htdc.v[wordHiLo(by7, s2-int(htdc.minor[by7]))]) & 0xFF
	if by3 == 0 {
		d.dct[base] = int(*pred)
	} else {
		v := int(*pred) + d.getBits(by3)
		d.dct[base] = v
		*pred = int16(v)
	}

	htac := d.htac[acNr]
	by6 := 1
	for {
		l := int(htac.lenTbl[(d.w[0]>>16)&0xFFFF])
		s := int(d.lookBits(l))
		d.skipBits(l)
		by5 := int(htac.v[wordHiLo(l, s-int(htac.minor[l]))]) & 0xFF
		by3 = by5 & 0xF
		by4 := (by5 >> 4) & 0xF
		if by3 == 0 {
			if by4 != 15 {
				break
			}
			by6 += 16
			continue
		}
		by6 += by4
		d.dct[base+dezigzag[by6]] = d.getBits(by3)
		by6++
		if by6 >= 64 {
			break
		}
	}
}

// ---------------------------------------------------------------------------
// Inverse DCT
// ---------------------------------------------------------------------------

func multiply(a, b int) int { return a * b >> 8 }

func (d *Decoder) deq(coeff int, qt int64) int {
	return int(int32(int64(coeff)*qt)) >> 16
}

func (d *Decoder) inverseDCT(base int, qtSel int) {
	qt := &d.qt[qtSel]
	n22 := base
	n20 := 0
	n21 := 0
	for row := 0; row < 8; row++ {
		if d.dct[n22+8]|d.dct[n22+16]|d.dct[n22+24]|d.dct[n22+32]|
			d.dct[n22+40]|d.dct[n22+48]|d.dct[n22+56] == 0 {
			n23 := d.deq(d.dct[n22+0], qt[n20+0])
			d.work[n21+0] = n23
			d.work[n21+8] = n23
			d.work[n21+16] = n23
			d.work[n21+24] = n23
			d.work[n21+32] = n23
			d.work[n21+40] = n23
			d.work[n21+48] = n23
			d.work[n21+56] = n23
			n22++
			n20++
			n21++
			continue
		}
		n18 := d.deq(d.dct[n22+0], qt[n20+0])
		n17 := d.deq(d.dct[n22+16], qt[n20+16])
		n16 := d.deq(d.dct[n22+32], qt[n20+32])
		n15 := d.deq(d.dct[n22+48], qt[n20+48])
		n14 := n18 + n16
		n13 := n18 - n16
		n12 := n17 + n15
		n11 := multiply(n17-n15, 362) - n12
		n18 = n14 + n12
		n15 = n14 - n12
		n17 = n13 + n11
		n16 = n13 - n11
		n10 := d.deq(d.dct[n22+8], qt[n20+8])
		n9 := d.deq(d.dct[n22+24], qt[n20+24])
		n8 := d.deq(d.dct[n22+40], qt[n20+40])
		n7 := d.deq(d.dct[n22+56], qt[n20+56])
		n6 := n8 + n9
		n5 := n8 - n9
		n4 := n10 + n7
		n3 := n10 - n7
		n7 = n4 + n6
		n13 = multiply(n4-n6, 362)
		n2 := multiply(n5+n3, 473)
		n14 = multiply(n3, 277) - n2
		n11 = multiply(n5, -669) + n2
		n8 = n11 - n7
		n9 = n13 - n8
		n10 = n14 + n9
		d.work[n21+0] = n18 + n7
		d.work[n21+56] = n18 - n7
		d.work[n21+8] = n17 + n8
		d.work[n21+48] = n17 - n8
		d.work[n21+16] = n16 + n9
		d.work[n21+40] = n16 - n9
		d.work[n21+32] = n15 + n10
		d.work[n21+24] = n15 - n10
		n22++
		n20++
		n21++
	}

	n21 = 0
	for col := 0; col < 8; col++ {
		n24 := base + col*8
		n14 := d.work[n21+0] + d.work[n21+4]
		n13 := d.work[n21+0] - d.work[n21+4]
		n12 := d.work[n21+2] + d.work[n21+6]
		n11 := multiply(d.work[n21+2]-d.work[n21+6], 362) - n12
		n18 := n14 + n12
		n15 := n14 - n12
		n17 := n13 + n11
		n16 := n13 - n11
		n6 := d.work[n21+5] + d.work[n21+3]
		n5 := d.work[n21+5] - d.work[n21+3]
		n4 := d.work[n21+1] + d.work[n21+7]
		n3 := d.work[n21+1] - d.work[n21+7]
		n7 := n4 + n6
		n13 = multiply(n4-n6, 362)
		n2 := multiply(n5+n3, 473)
		n14 = multiply(n3, 277) - n2
		n11 = multiply(n5, -669) + n2
		n8 := n11 - n7
		n9 := n13 - n8
		n10 := n14 + n9

		n25 := 128 + ((n18 + n7) >> 3 & 0x3FF)
		d.yuv[n24+0] = d.rlShort[n25+256]
		n25 = 128 + ((n18 - n7) >> 3 & 0x3FF)
		d.yuv[n24+7] = d.rlShort[n25+256]
		n25 = 128 + ((n17 + n8) >> 3 & 0x3FF)
		d.yuv[n24+1] = d.rlShort[n25+256]
		n25 = 128 + ((n17 - n8) >> 3 & 0x3FF)
		d.yuv[n24+6] = d.rlShort[n25+256]
		n25 = 128 + ((n16 + n9) >> 3 & 0x3FF)
		d.yuv[n24+2] = d.rlShort[n25+256]
		n25 = 128 + ((n16 - n9) >> 3 & 0x3FF)
		d.yuv[n24+5] = d.rlShort[n25+256]
		n25 = 128 + ((n15 + n10) >> 3 & 0x3FF)
		d.yuv[n24+4] = d.rlShort[n25+256]
		n25 = 128 + ((n15 - n10) >> 3 & 0x3FF)
		d.yuv[n24+3] = d.rlShort[n25+256]
		n21 += 8
	}
}

// ---------------------------------------------------------------------------
// Colour conversion
// ---------------------------------------------------------------------------

func (d *Decoder) convertYUVtoRGB(bx, by int) {
	if d.mode420 == 0 {
		// 4:4:4 -- three separate 8x8 blocks.
		var cb, cr [64]int
		copy(cb[:], d.yuv[64:128])
		copy(cr[:], d.yuv[128:192])
		n9 := bx * 8
		n10 := by * 8
		n11 := n10*d.realW + n9
		n7 := d.realW - n9
		if n7 == 0 || n7 > 8 {
			n7 = 8
		}
		for i := 0; i < 8; i++ {
			for j := 0; j < n7; j++ {
				n12 := (i << 3) + j
				pidx := (n11 + j) * 3
				if pidx < 0 || pidx+2 >= len(d.rgb) {
					continue
				}
				y := d.yuv[n12]
				u := cb[n12]
				v := cr[n12]
				d.prevYUV[pidx] = y
				d.prevYUV[pidx+1] = u
				d.prevYUV[pidx+2] = v
				r := d.calcY[y] + d.calcCrR[v]
				g := d.calcY[y] + (d.calcCbG[u] + d.calcCrG[v])
				b := d.calcY[y] + d.calcCbB[u]
				if r >= 0 {
					r += 256
				} else {
					r = 0
				}
				if g >= 0 {
					g += 256
				} else {
					g = 0
				}
				if b >= 0 {
					b += 256
				} else {
					b = 0
				}
				d.rgb[pidx] = d.rl[r]
				d.rgb[pidx+1] = d.rl[g]
				d.rgb[pidx+2] = d.rl[b]
			}
			n11 += d.realW
		}
		return
	}

	// 4:2:0 -- four luma blocks + shared chroma.
	var y420 [4][64]int
	k := 0
	for i := 0; i < 4; i++ {
		for j := 0; j < 64; j++ {
			y420[i][j] = d.yuv[k]
			k++
		}
	}
	var cb, cr [64]int
	for i := 0; i < 64; i++ {
		cb[i] = d.yuv[k]
		cr[i] = d.yuv[k+64]
		k++
	}
	n19 := bx * 16
	n20 := by * 16
	n21 := n20*d.width + n19
	n30 := 16
	if d.height == 608 && by == 37 {
		n30 = 8
	}
	var cnt [4]int
	for row := 0; row < n30; row++ {
		n28 := (row >> 3) * 2
		n29 := (row >> 1) << 3
		for col := 0; col < 16; col++ {
			n27 := n28 + (col >> 3)
			var idx int
			switch n27 {
			case 0:
				idx = cnt[0]
				cnt[0]++
			case 1:
				idx = cnt[1]
				cnt[1]++
			case 2:
				idx = cnt[2]
				cnt[2]++
			default:
				idx = cnt[3]
				cnt[3]++
			}
			n31 := (n21 + col) * 3
			n32 := n29 + (col >> 1)
			y := y420[n27][idx]
			u := cb[n32]
			v := cr[n32]
			if n31 < 0 || n31+2 >= len(d.rgb) {
				continue
			}
			r := d.calcY[y] + d.calcCrR[v]
			g := d.calcY[y] + (d.calcCbG[u] + d.calcCrG[v])
			b := d.calcY[y] + d.calcCbB[u]
			if r >= 0 {
				d.rgb[n31] = d.rl[r+256]
			} else {
				d.rgb[n31] = 0
			}
			if g >= 0 {
				d.rgb[n31+1] = d.rl[g+256]
			} else {
				d.rgb[n31+1] = 0
			}
			if b >= 0 {
				d.rgb[n31+2] = d.rl[b+256]
			} else {
				d.rgb[n31+2] = 0
			}
		}
		n21 += d.realW
	}
}

func (d *Decoder) convertYUVtoRGBPass2(bx, by int) {
	if d.mode420 != 0 {
		// Pass-2 is only defined for 4:4:4 in the reference decoder.
		return
	}
	var cb, cr [64]int
	copy(cb[:], d.yuv[64:128])
	copy(cr[:], d.yuv[128:192])
	n5 := bx * 8
	n6 := by * 8
	n7 := n6*d.realW + n5
	n3 := d.realW - n5
	if n3 == 0 || n3 > 8 {
		n3 = 8
	}
	for i := 0; i < 8; i++ {
		for j := 0; j < n3; j++ {
			n8 := (i << 3) + j
			n9 := (n7 + j) * 3
			if n9 < 0 || n9+2 >= len(d.prevYUV) || n9+2 >= len(d.rgb) {
				continue
			}
			y := d.prevYUV[n9] + (d.yuv[n8] - 128)
			u := d.prevYUV[n9+1] + (cb[n8] - 128)
			v := d.prevYUV[n9+2] + (cr[n8] - 128)
			y = clamp255(y)
			u = clamp255(u)
			v = clamp255(v)
			r := d.calcY[y] + d.calcCrR[v]
			g := d.calcY[y] + (d.calcCbG[u] + d.calcCrG[v])
			b := d.calcY[y] + d.calcCbB[u]
			if r >= 0 {
				r += 256
			} else {
				r = 0
			}
			if g >= 0 {
				g += 256
			} else {
				g = 0
			}
			if b >= 0 {
				b += 256
			} else {
				b = 0
			}
			d.rgb[n9] = d.rl[r]
			d.rgb[n9+1] = d.rl[g]
			d.rgb[n9+2] = d.rl[b]
		}
		n7 += d.realW
	}
}

func clamp255(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

// ---------------------------------------------------------------------------
// Block decoding
// ---------------------------------------------------------------------------

func (d *Decoder) decompressJPEG(bx, by int, qtSel int) {
	d.decodeDataUnit(0, 0, &d.dcy, 0)
	d.inverseDCT(0, qtSel)
	if d.mode420 == 1 {
		d.decodeDataUnit(0, 0, &d.dcy, 64)
		d.inverseDCT(64, qtSel)
		d.decodeDataUnit(0, 0, &d.dcy, 128)
		d.inverseDCT(128, qtSel)
		d.decodeDataUnit(0, 0, &d.dcy, 192)
		d.inverseDCT(192, qtSel)
		d.decodeDataUnit(1, 1, &d.dccb, 256)
		d.inverseDCT(256, qtSel+1)
		d.decodeDataUnit(1, 1, &d.dccr, 320)
		d.inverseDCT(320, qtSel+1)
	} else {
		d.decodeDataUnit(1, 1, &d.dccb, 64)
		d.inverseDCT(64, qtSel+1)
		d.decodeDataUnit(1, 1, &d.dccr, 128)
		d.inverseDCT(128, qtSel+1)
	}
	d.convertYUVtoRGB(bx, by)
}

func (d *Decoder) decompressJPEGPass2(bx, by int, qtSel int) {
	d.decodeDataUnit(0, 0, &d.dcy, 0)
	d.inverseDCT(0, qtSel)
	d.decodeDataUnit(1, 1, &d.dccb, 64)
	d.inverseDCT(64, qtSel+1)
	d.decodeDataUnit(1, 1, &d.dccr, 128)
	d.inverseDCT(128, qtSel+1)
	d.convertYUVtoRGBPass2(bx, by)
}

func (d *Decoder) decompressVQ(bx, by int) {
	n3 := 0
	if d.vqBits == 0 {
		c := d.vqColor[d.vqIndex[0]]
		for i := 0; i < 64; i++ {
			d.yuv[n3+0] = int((c & 0xFF0000) >> 16)
			d.yuv[n3+64] = int((c & 0xFF00) >> 8)
			d.yuv[n3+128] = int(c & 0xFF)
			n3++
		}
	} else {
		for i := 0; i < 64; i++ {
			s := int(d.lookBits(d.vqBits))
			c := d.vqColor[d.vqIndex[s]]
			d.yuv[n3+0] = int((c & 0xFF0000) >> 16)
			d.yuv[n3+64] = int((c & 0xFF00) >> 8)
			d.yuv[n3+128] = int(c & 0xFF)
			n3++
			d.skipBits(d.vqBits)
		}
	}
	d.convertYUVtoRGB(bx, by)
}

func (d *Decoder) moveBlockIndex() {
	d.txb++
	if d.mode420 == 0 {
		if d.txb >= d.tmpW16/8 {
			d.tyb++
			if d.tyb >= d.tmpH16/8 {
				d.tyb = 0
			}
			d.txb = 0
		}
	} else {
		if d.txb >= d.tmpW16/16 {
			d.tyb++
			if d.tyb >= d.tmpH16/16 {
				d.tyb = 0
			}
			d.txb = 0
		}
	}
}

// ---------------------------------------------------------------------------
// RC4
// ---------------------------------------------------------------------------

func (d *Decoder) keysExpansion() {
	n := len(d.rc4Key)
	if n == 0 {
		return
	}
	key := make([]byte, 256)
	for i := 0; i < 256; i++ {
		key[i] = d.rc4Key[i%n]
	}
	d.rc4Key = key
}

func (d *Decoder) rc4Setup() {
	for i := 0; i < 256; i++ {
		d.rc4S[i] = i
	}
	j := 0
	n2 := 0
	for i := 0; i < 256; i++ {
		n4 := d.rc4S[i]
		j = (j + n4 + int(d.rc4Key[n2])) & 0xFF
		d.rc4S[i] = d.rc4S[j]
		d.rc4S[j] = n4
		n2++
	}
	d.rc4X = 0
	d.rc4Y = 0
}

func (d *Decoder) rc4Crypt(n int) {
	x := d.rc4X
	y := d.rc4Y
	for i := 0; i < n && i < len(d.w); i++ {
		x = (x + 1) & 0xFF
		n5 := d.rc4S[x]
		y = (y + n5) & 0xFF
		n4 := d.rc4S[y]
		d.rc4S[x] = n4
		d.rc4S[y] = n5
		d.w[i] ^= uint32(d.rc4S[byte(n5+n4)])
	}
	d.rc4X = x
	d.rc4Y = y
}

// ---------------------------------------------------------------------------
// Frame decode
// ---------------------------------------------------------------------------

// Frame returns the current decoded RGB image.
func (d *Decoder) Frame() ([]byte, int, int) {
	return d.rgb, d.rgbW, d.rgbH
}

// Decode decodes one frame from its 86-byte header and compressed payload.
func (d *Decoder) Decode(h Header, compressed []byte) {
	// Build the little-endian word array from the compressed byte stream.
	n := (len(compressed) + 3) / 4
	words := make([]uint32, n)
	for i := 0; i < n; i++ {
		var w uint32
		base := i * 4
		if base < len(compressed) {
			w |= uint32(compressed[base])
		}
		if base+1 < len(compressed) {
			w |= uint32(compressed[base+1]) << 8
		}
		if base+2 < len(compressed) {
			w |= uint32(compressed[base+2]) << 16
		}
		if base+3 < len(compressed) {
			w |= uint32(compressed[base+3]) << 24
		}
		words[i] = w
	}

	d.w = words
	d.newbits = 32
	d.index = 2

	d.mode420 = h.Mode420
	d.width = h.SourceX
	d.height = h.SourceY
	d.realW = h.SourceX
	d.realH = h.SourceY
	if d.mode420 == 1 {
		d.width = roundUp(d.width, 16)
		d.height = roundUp(d.height, 16)
	} else {
		d.width = roundUp(d.width, 8)
		d.height = roundUp(d.height, 8)
	}
	d.tmpW16 = h.DestX
	d.tmpH16 = h.DestY
	if d.mode420 == 1 {
		d.tmpW16 = roundUp(d.tmpW16, 16)
		d.tmpH16 = roundUp(d.tmpH16, 16)
	} else {
		d.tmpW16 = roundUp(d.tmpW16, 8)
		d.tmpH16 = roundUp(d.tmpH16, 8)
	}
	if d.tmpW16 <= 0 {
		d.tmpW16 = d.width
	}
	if d.tmpH16 <= 0 {
		d.tmpH16 = d.height
	}

	// Allocate / resize persistent buffers.
	w := d.realW
	hh := d.realH
	if w <= 0 {
		w = d.width
	}
	if hh <= 0 {
		hh = d.height
	}
	need := w*hh*3 + d.realW*8
	if need < 16 {
		need = 16
	}
	if len(d.rgb) != need {
		d.rgb = make([]byte, need)
	}
	d.rgbW = w
	d.rgbH = hh
	if len(d.prevYUV) != need {
		d.prevYUV = make([]int, need)
	}

	d.scalefactor = 16
	d.scalefactorUV = 16
	d.advScale = 16
	d.advScaleUV = 16
	d.selector = h.JPEGTableSelector
	d.advSelector = h.AdvanceTableSelector
	d.mapping = h.JPEGYUVTableMapping
	d.loadQuantTables()

	nMB := h.NumberOfMB
	_ = nMB

	d.dcy = 0
	d.dccb = 0
	d.dccr = 0

	// VQ defaults.
	for i := 0; i < 4; i++ {
		d.vqIndex[i] = i
	}
	d.vqColor[0] = 32896
	d.vqColor[1] = 0xFF8080
	d.vqColor[2] = 0x808080
	d.vqColor[3] = 0xC08080

	if h.RC4Enable == 1 {
		if !d.rc4Decoded {
			d.keysExpansion()
			d.rc4Setup()
			d.rc4Decoded = true
		}
		d.rc4Crypt(int(h.CompressSize))
	}

	d.txb = 0
	d.tyb = 0

	limit := int(h.CompressSize) / 4
	safety := limit*8 + 4096
	for d.index < limit && safety > 0 {
		safety--
		typ := int((d.w[0] >> 28) & 0xF)
		switch typ {
		case 0:
			d.skipBits(4)
			d.decompressJPEG(d.txb, d.tyb, 0)
			d.moveBlockIndex()
		case 8:
			d.txb = int((d.w[0] & 0xFF00000) >> 20)
			d.tyb = int((d.w[0] & 0xFF000) >> 12)
			d.skipBits(20)
			d.decompressJPEG(d.txb, d.tyb, 0)
			d.moveBlockIndex()
		case 2:
			d.skipBits(4)
			d.decompressJPEGPass2(d.txb, d.tyb, 2)
			d.moveBlockIndex()
		case 10:
			d.txb = int((d.w[0] & 0xFF00000) >> 20)
			d.tyb = int((d.w[0] & 0xFF000) >> 12)
			d.skipBits(20)
			d.decompressJPEGPass2(d.txb, d.tyb, 2)
			d.moveBlockIndex()
		case 5, 6, 7, 13, 14, 15:
			skip := false
			if typ == 13 || typ == 14 || typ == 15 {
				d.txb = int((d.w[0] & 0xFF00000) >> 20)
				d.tyb = int((d.w[0] & 0xFF000) >> 12)
				d.skipBits(20)
				skip = true
			}
			_ = skip
			if typ == 5 || typ == 13 {
				d.vqBits = 0
			} else if typ == 6 || typ == 14 {
				d.vqBits = 1
			} else {
				d.vqBits = 2
			}
			if typ <= 7 {
				d.skipBits(4)
			}
			ncol := 1 << uint(d.vqBits)
			for i := 0; i < ncol; i++ {
				idx := int((d.w[0] >> 29) & 3)
				d.vqIndex[i] = idx
				if (d.w[0]>>31)&1 == 0 {
					d.skipBits(3)
					continue
				}
				d.vqColor[idx] = int64((d.w[0] >> 5) & 0xFFFFFF)
				d.skipBits(27)
			}
			d.decompressVQ(d.txb, d.tyb)
			d.moveBlockIndex()
		case 4:
			d.skipBits(4)
			d.decompressJPEG(d.txb, d.tyb, 2)
			d.moveBlockIndex()
		case 12:
			d.txb = int((d.w[0] & 0xFF00000) >> 20)
			d.tyb = int((d.w[0] & 0xFF000) >> 12)
			d.skipBits(20)
			d.decompressJPEG(d.txb, d.tyb, 2)
			d.moveBlockIndex()
		case 9:
			return
		default:
			d.skipBits(3)
			d.moveBlockIndex()
		}
	}
}

func roundUp(v, m int) int {
	if v%m != 0 {
		return v + m - v%m
	}
	return v
}
