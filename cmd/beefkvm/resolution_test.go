package main

import (
	"testing"

	"github.com/zheng1/beefkvm/internal/apcp"
	"github.com/zheng1/beefkvm/internal/video"
)

func newTestBridge(w, h int) *bridge {
	return &bridge{fb: video.NewFramebuffer(w, h), mounts: map[uint16]*mount{}}
}

func TestInputResolutionResizesFramebuffer(t *testing.T) {
	b := newTestBridge(1024, 768)
	for i := range b.fb.Pixels {
		b.fb.Pixels[i] = 0xFF00FF00 // stale green from the previous mode
	}
	// 33280 Input Resolution Response: width, height as big-endian shorts.
	handled := b.handleServerMessage(apcp.AVPTFrame{ID: 33280, Payload: []byte{0x03, 0x20, 0x02, 0x58, 'P', '3', 0, 0}})
	if !handled {
		t.Fatal("33280 should be consumed, not passed to the tile decoder")
	}
	if b.fb.W != 800 || b.fb.H != 600 || len(b.fb.Pixels) != 800*600 {
		t.Fatalf("framebuffer = %dx%d (%d px), want 800x600", b.fb.W, b.fb.H, len(b.fb.Pixels))
	}
	for i, p := range b.fb.Pixels {
		if p != 0xFF000000 {
			t.Fatalf("pixel %d = %08x after resize, want black (stale content must be cleared)", i, p)
		}
	}
	if !b.fb.Dirty {
		t.Error("resize must mark the framebuffer dirty so the browser repaints")
	}
}

func TestDisplayResolutionAndImplausibleValues(t *testing.T) {
	b := newTestBridge(800, 600)
	b.handleServerMessage(apcp.AVPTFrame{ID: 33281, Payload: []byte{0x04, 0x00, 0x03, 0x00}})
	if b.fb.W != 1024 || b.fb.H != 768 {
		t.Fatalf("after 33281: %dx%d, want 1024x768", b.fb.W, b.fb.H)
	}
	b.handleServerMessage(apcp.AVPTFrame{ID: 33280, Payload: []byte{0, 0, 0, 0}})
	if b.fb.W != 1024 || b.fb.H != 768 {
		t.Fatalf("0x0 must be ignored, got %dx%d", b.fb.W, b.fb.H)
	}
}

func TestNonPixelMessagesNeverReachTileDecoder(t *testing.T) {
	b := newTestBridge(1024, 768)
	for _, id := range []uint16{132, 133, 137, 34309, 34313, 33282, 33024, 33793} {
		if !b.handleServerMessage(apcp.AVPTFrame{ID: id, Payload: make([]byte, 16)}) {
			t.Errorf("id %d was not consumed; it would be decoded as pixels", id)
		}
	}
	for _, id := range []uint16{129, 130, 131, 134, 138, 34305, 34310} {
		if b.handleServerMessage(apcp.AVPTFrame{ID: id, Payload: make([]byte, 16)}) {
			t.Errorf("tile id %d was swallowed", id)
		}
	}
}

func TestVideoStoppedBlanksScreen(t *testing.T) {
	b := newTestBridge(640, 480)
	for i := range b.fb.Pixels {
		b.fb.Pixels[i] = 0xFFFFFFFF
	}
	b.handleServerMessage(apcp.AVPTFrame{ID: 133, Payload: []byte{1, 0, 0, 0, 0, 0, 0, 0}})
	if b.fb.Pixels[0] != 0xFF000000 || b.fb.Pixels[len(b.fb.Pixels)-1] != 0xFF000000 || !b.fb.Dirty {
		t.Error("VideoStopped should blank the framebuffer and mark it dirty")
	}
}

func TestAvocentHeaderDeclaresScreenSize(t *testing.T) {
	b := newTestBridge(1024, 768)
	b.decAvo = video.NewAvocentDecoder()
	for i := range b.fb.Pixels {
		b.fb.Pixels[i] = 0xFF00A000 // stale green from the previous mode
	}
	// ASPEED packet header: subtype, packed origin, height=600, width=800, flags…, no body.
	pkt := []byte{5, 0, 0, 0, 0x02, 0x58, 0x03, 0x20, 1, 0, 0, 0}
	b.decodeAvocent(pkt)
	if b.fb.W != 800 || b.fb.H != 600 {
		t.Fatalf("framebuffer %dx%d, want 800x600 from the packet header", b.fb.W, b.fb.H)
	}
	if b.fb.Pixels[0] != 0xFF000000 {
		t.Error("stale pixels survived the mode change")
	}
	// Same size again: no reallocation.
	b.fb.Pixels[0] = 0xFFFFFFFF
	b.decodeAvocent(pkt)
	if b.fb.Pixels[0] != 0xFFFFFFFF {
		t.Error("framebuffer was cleared although the size didn't change")
	}
	// 720x400 text-mode-sized graphics.
	b.decodeAvocent([]byte{5, 0, 0, 0, 0x01, 0x90, 0x02, 0xD0, 1, 0, 0, 0})
	if b.fb.W != 720 || b.fb.H != 400 {
		t.Errorf("got %dx%d, want 720x400", b.fb.W, b.fb.H)
	}
}

func TestTextAndRLEVideoNotDecodedAsPixels(t *testing.T) {
	b := newTestBridge(640, 480)
	for _, id := range []uint16{135, 139, 34311, 34315} {
		if !b.handleServerMessage(apcp.AVPTFrame{ID: id, Payload: make([]byte, 20)}) {
			t.Errorf("id %d reached the pixel decoder", id)
		}
	}
}
