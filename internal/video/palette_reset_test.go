package video

import "testing"

// bitWriter packs MSB-first bits into 32-bit words stored in the decoder's
// byte order (BitOrderLE).
type bitWriter struct {
	words []uint32
	n     int
}

func (w *bitWriter) put(v uint32, bits int) {
	for i := bits - 1; i >= 0; i-- {
		if w.n%32 == 0 {
			w.words = append(w.words, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.words[len(w.words)-1] |= 1 << uint(31-w.n%32)
		}
		w.n++
	}
}

func (w *bitWriter) packet() []byte {
	// subtype 0 (8x8 MCUs), tile at 0,0, 8 high, 8 wide, quant byte 0.
	p := []byte{0, 0, 0, 0, 0, 8, 0, 8, 0, 0, 0, 0}
	words := append(w.words, 0) // spare word so the refill never runs dry
	for _, x := range words {
		if BitOrderLE {
			p = append(p, byte(x), byte(x>>8), byte(x>>16), byte(x>>24))
		} else {
			p = append(p, byte(x>>24), byte(x>>16), byte(x>>8), byte(x))
		}
	}
	return p
}

// A palette tile that uses slot 0 without sending a colour must paint the
// default black, even after an earlier packet put another colour in slot 0.
func TestPaletteCacheResetsEachPacket(t *testing.T) {
	fb := NewFramebuffer(8, 8)
	d := NewAvocentDecoder()

	var a bitWriter
	a.put(5, 4)         // u: one slot, 0 bits per pixel
	a.put(1, 1)         // new colour follows
	a.put(0, 2)         // slot 0
	a.put(0x51F05A, 24) // a saturated colour
	a.put(9, 4)         // end
	d.DecodePacket(fb, a.packet())
	if got, want := fb.Pixels[0], paletteYCbCrToARGB(0x51F05A); got != want {
		t.Fatalf("first packet pixel = %08x, want %08x", got, want)
	}

	var b bitWriter
	b.put(5, 4) // u again
	b.put(0, 1) // no new colour: use what slot 0 holds
	b.put(0, 2) // slot 0
	b.put(9, 4) // end
	d.DecodePacket(fb, b.packet())
	black := paletteYCbCrToARGB(paletteDefaults[0])
	for i, px := range fb.Pixels {
		if px != black {
			t.Fatalf("pixel %d = %08x, want default black %08x (green means the cache wasn't reset)", i, px, black)
		}
	}
	if black&0xFFFFFF != 0 {
		t.Fatalf("default slot 0 isn't black: %08x", black)
	}
}

// A 600-line screen in 16x16 mode has 37.5 MCU rows. The BMC sends 38, and
// the last one must stay at the bottom (clipped), not wrap onto the top.
func TestPartialLastMCURowDoesNotWrap(t *testing.T) {
	d := NewAvocentDecoder()
	d.q = 16
	d.tileW, d.tileH = 800, 600
	d.jb, d.kb = 49, 36 // last MCU of row 36 (lines 576-591)
	d.advancePos(800, 600)
	if d.jb != 0 || d.kb != 37 {
		t.Fatalf("after row 36: jb,kb = %d,%d, want 0,37 (lines 592-607)", d.jb, d.kb)
	}
	d.jb = 49
	d.advancePos(800, 600)
	if d.jb != 0 || d.kb != 0 {
		t.Fatalf("after row 37: jb,kb = %d,%d, want 0,0", d.jb, d.kb)
	}
	// Whole-MCU heights are unchanged: 768/16 = 48 rows.
	d.tileW, d.tileH = 1024, 768
	d.jb, d.kb = 63, 47
	d.advancePos(1024, 768)
	if d.jb != 0 || d.kb != 0 {
		t.Fatalf("1024x768 wrap: jb,kb = %d,%d, want 0,0", d.jb, d.kb)
	}
}
