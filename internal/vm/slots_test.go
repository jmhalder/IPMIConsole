package vm

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zheng1/beefkvm/internal/apcp"
)

func TestParseAndChooseSlots(t *testing.T) {
	// Lists captured from the MD90-FS0 BMC (ipmi2.log, 2026-11-29):
	notReady := parseSlots([]byte{0, 0, 0, 3, 0, 2, 0, 1, 0, 2, 0, 1, 0, 2, 0, 1})
	ready := parseSlots([]byte{0, 0, 0, 3, 2, 0, 0, 1, 1, 0, 0, 1, 4, 0, 0, 1})
	if len(ready) != 3 || ready[0].Type != SlotCD || ready[1].Type != SlotRemovable || ready[2].Type != SlotFloppy {
		t.Fatalf("ready = %+v", ready)
	}
	if _, ok := chooseSlot(notReady, []byte{SlotCD}); ok {
		t.Error("placeholder list (type 0, status 2) must not be used")
	}
	if s, ok := chooseSlot(ready, []byte{SlotCD}); !ok || s != 0 {
		t.Errorf("CD → slot %d ok=%v, want 0", s, ok)
	}
	if s, ok := chooseSlot(ready, []byte{SlotRemovable}); !ok || s != 1 {
		t.Errorf("USB → slot %d, want 1", s)
	}
	if s, ok := chooseSlot(ready, []byte{SlotFloppy, SlotRemovable}); !ok || s != 2 {
		t.Errorf("floppy → slot %d, want 2", s)
	}
	busy := []Slot{{SlotCD, 1, 1}, {SlotCD, 0, 1}}
	if s, _ := chooseSlot(busy, []byte{SlotCD}); s != 1 {
		t.Errorf("must skip the busy CD slot, got %d", s)
	}
	if deviceStatusText(5) != "mapping failed: drive already attached" || deviceStatusText(42) != "status 42" {
		t.Error("deviceStatusText")
	}
}

type capture struct {
	bytes.Buffer
}

func lastFrame(t *testing.T, b []byte) apcp.Frame {
	t.Helper()
	f, err := apcp.ReadFrame(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMapRequestsMatchJavaClient(t *testing.T) {
	dir := t.TempDir()
	iso := filepath.Join(dir, "win.iso")
	os.WriteFile(iso, make([]byte, 2048*1000), 0o644)
	cd, err := OpenCD(iso)
	if err != nil {
		t.Fatal(err)
	}
	defer cd.Close()
	var w capture
	s := &Session{Conn: &w, WriteMu: &sync.Mutex{}, Media: cd}
	if err := s.sendVdiskRequest(0); err != nil {
		t.Fatal(err)
	}
	f := lastFrame(t, w.Bytes())
	p := f.Payload
	if f.Type != apcp.MsgVdiskRequest || len(p) != 14+20 {
		t.Fatalf("CD request type %#x len %d", f.Type, len(p))
	}
	if bs := binary.BigEndian.Uint32(p[2:6]); bs != 2048 {
		t.Errorf("block size field = %d, want 2048 (upstream sent the block count here)", bs)
	}
	if n := binary.BigEndian.Uint32(p[6:10]); n != 1000 || p[10] != 1 || p[11] != 0xFF {
		t.Errorf("blocks=%d ro=%d small=%#x", n, p[10], p[11])
	}
	if l := binary.BigEndian.Uint16(p[12:14]); l != 20 || !bytes.Equal(p[14:], isoTOC) {
		t.Errorf("TOC len %d / bytes %x", l, p[14:])
	}

	img := filepath.Join(dir, "usb.img")
	os.WriteFile(img, make([]byte, 512*204800), 0o644) // 100 MB, no boot sector
	usb, err := OpenUSBReadOnly(img)
	if err != nil {
		t.Fatal(err)
	}
	defer usb.Close()
	w.Reset()
	s.Media = usb
	if err := s.sendVdiskRequest(1); err != nil {
		t.Fatal(err)
	}
	f = lastFrame(t, w.Bytes())
	p = f.Payload
	if f.Type != apcp.MsgVdiskRequest2 || len(p) != 16 {
		t.Fatalf("USB request type %#x len %d", f.Type, len(p))
	}
	if binary.BigEndian.Uint16(p[0:2]) != 1 || binary.BigEndian.Uint32(p[2:6]) != 512 || binary.BigEndian.Uint32(p[6:10]) != 204800 || p[10] != 1 {
		t.Errorf("USB header fields %x", p[:11])
	}
	if c, h, sec := binary.BigEndian.Uint16(p[12:14]), p[14], p[15]; c != 12 || h != 255 || sec != 63 {
		t.Errorf("CHS = %d/%d/%d, want 12/255/63", c, h, sec)
	}

	fl := filepath.Join(dir, "boot.img")
	os.WriteFile(fl, make([]byte, 512*2880), 0o644)
	floppy, _ := OpenFloppy(fl, false)
	defer floppy.Close()
	if c, h, sec := floppy.Geometry(); c != 80 || h != 2 || sec != 18 {
		t.Errorf("1.44MB floppy CHS = %d/%d/%d", c, h, sec)
	}
}
