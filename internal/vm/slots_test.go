package vm

import "testing"

func TestParseAndChooseSlots(t *testing.T) {
	// disk id 0xFFFF, 3 slots: {0x00,0x01,0}, {0x05,0x00,1}, {0x06,0,2}
	p := []byte{0xFF, 0xFF, 0x00, 0x03, 0x00, 0x01, 0, 0, 0x05, 0x00, 0, 1, 0x06, 0x00, 0, 2}
	slots := parseSlots(p)
	if len(slots) != 3 || slots[1].A != 5 || slots[2].C != 2 {
		t.Fatalf("slots = %+v", slots)
	}
	if got := chooseSlot(slots, 0x05, true); got != 1 {
		t.Errorf("CD should use slot 1 (type 5), got %d", got)
	}
	if got := chooseSlot(slots, 0x06, false); got != 0 {
		t.Errorf("non-CD keeps slot 0, got %d", got)
	}
	if got := chooseSlot(nil, 0x05, true); got != 0 {
		t.Errorf("no list → slot 0, got %d", got)
	}
	if parseSlots([]byte{1, 2}) != nil {
		t.Error("short payload should yield no slots")
	}
	// Truncated list: count says 5 but only one entry present.
	if n := len(parseSlots([]byte{0, 0, 0, 5, 5, 0, 0, 0})); n != 1 {
		t.Errorf("truncated list parsed %d entries", n)
	}
	if deviceStatusText(5) != "mapping failed: drive already attached" || deviceStatusText(42) != "status 42" {
		t.Error("deviceStatusText")
	}
}
