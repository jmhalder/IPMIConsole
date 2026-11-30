// Package vm implements the client half of the Avocent Virtual Media
// protocol (AVMP) — enough to attach a local ISO file as a virtual CD-ROM
// to the BMC so the target system's BIOS boots from it.
//
// Ported from com.avocent.vm.ApplianceSession. The BMC (server) sends
// small AVMP request messages (VDISK_INFO, DEVICE_STATUS, VDISK_READ,
// VDISK_WRITE, ...) and we respond with populated PacketAVMP frames.
//
// Message-type constants match internal/apcp/msgtype.go.
package vm

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zheng1/beefkvm/internal/apcp"
)

// Media holds a single mounted CD/floppy image. Only one is supported
// per session for now (drive ID 0).
type Media struct {
	Path       string
	f          *os.File
	blockSize  int
	blocks     int64
	name       []byte // 8.3-ish filename bytes, up to 96 chars
	readOnly   bool
	isCD       bool
	isFloppy   bool
	dirty      bool // true if writes have occurred
	deviceType byte // 0x00=floppy, 0x05=CD-ROM, 0x06=hard disk

	bytesRead    atomic.Uint64
	bytesWritten atomic.Uint64
}

// msgReleaseMapping is the server→client "release mapping" type the Avocent
// Java client handles (0x8240, ApplianceSession.responseReleaseMapping).
const msgReleaseMapping uint16 = 0x8240

// OpenCD opens path as a CD-ROM image (block size 2048, read-only).
func OpenCD(path string) (*Media, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	// name: basename truncated to <=96 bytes
	name := []byte(pathBase(path))
	if len(name) > 96 {
		name = name[:96]
	}
	return &Media{
		Path:       path,
		f:          f,
		blockSize:  2048,
		blocks:     st.Size() / 2048,
		name:       name,
		readOnly:   true,
		isCD:       true,
		deviceType: 0x05, // CD-ROM
	}, nil
}

// OpenUSB opens path as a writable USB drive image (block size 512).
// If create is true and the file doesn't exist, creates a new image of sizeBytes.
func OpenUSB(path string, create bool, sizeBytes int64) (*Media, error) {
	var f *os.File
	var err error
	if create {
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0644)
		if err != nil {
			return nil, err
		}
		// Extend to sizeBytes if newly created
		st, _ := f.Stat()
		if st.Size() < sizeBytes {
			if err := f.Truncate(sizeBytes); err != nil {
				f.Close()
				return nil, err
			}
		}
	} else {
		f, err = os.OpenFile(path, os.O_RDWR, 0644)
		if err != nil {
			return nil, err
		}
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	name := []byte(pathBase(path))
	if len(name) > 96 {
		name = name[:96]
	}
	return &Media{
		Path:       path,
		f:          f,
		blockSize:  512,
		blocks:     st.Size() / 512,
		name:       name,
		readOnly:   false,
		isCD:       false,
		deviceType: 0x06, // Hard disk / USB stick
	}, nil
}

// OpenUSBReadOnly opens path as a write-protected USB drive image (block size
// 512). The file is opened read-only, the BMC is told the disk is
// write-protected, and any write request is refused, so the image on disk can
// never be modified by the target.
func OpenUSBReadOnly(path string) (*Media, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	name := []byte(pathBase(path))
	if len(name) > 96 {
		name = name[:96]
	}
	return &Media{
		Path:       path,
		f:          f,
		blockSize:  512,
		blocks:     st.Size() / 512,
		name:       name,
		readOnly:   true,
		deviceType: 0x06, // Hard disk / USB stick
	}, nil
}

// OpenFloppy opens path as a floppy disk image (block size 512, read-only or writable).
// Standard floppy sizes: 1.44MB = 2880 sectors, 720KB = 1440 sectors, 1.2MB = 2400 sectors.
func OpenFloppy(path string, writable bool) (*Media, error) {
	var f *os.File
	var err error
	if writable {
		f, err = os.OpenFile(path, os.O_RDWR, 0644)
	} else {
		f, err = os.Open(path)
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	name := []byte(pathBase(path))
	if len(name) > 96 {
		name = name[:96]
	}
	return &Media{
		Path:       path,
		f:          f,
		blockSize:  512,
		blocks:     st.Size() / 512,
		name:       name,
		readOnly:   !writable,
		isFloppy:   true,
		deviceType: 0x00, // Floppy
	}, nil
}

// Blocks returns the number of sectors in the underlying image.
func (m *Media) Blocks() int64 { return m.blocks }

// BlockSize returns the sector size in bytes.
func (m *Media) BlockSize() int { return m.blockSize }

// BytesRead returns the total bytes served in response to VDISK_READ.
func (m *Media) BytesRead() uint64 { return m.bytesRead.Load() }

// BytesWritten returns the total bytes written in response to VDISK_WRITE.
func (m *Media) BytesWritten() uint64 { return m.bytesWritten.Load() }

// Type returns a short string identifying the media class: "cd", "usb", or "floppy".
func (m *Media) Type() string {
	switch {
	case m.isCD:
		return "cd"
	case m.isFloppy:
		return "floppy"
	default:
		return "usb"
	}
}

// Close releases the underlying file.
func (m *Media) Close() error {
	if m.f == nil {
		return nil
	}
	err := m.f.Close()
	m.f = nil
	return err
}

func (m *Media) readSector(startBlock, nBlocks int, buf []byte) (int, error) {
	off := int64(startBlock) * int64(m.blockSize)
	return m.f.ReadAt(buf[:nBlocks*m.blockSize], off)
}

// Session is a VM client session driving the AVMP protocol over an
// authenticated apcp.Session (SessionTypeVM).
type Session struct {
	Conn    io.ReadWriter
	WriteMu *sync.Mutex

	Media *Media

	// VCard holds the smart-card session, if enabled.
	VCard interface {
		HandleVcardXferBlock([]byte) (apcp.Frame, error)
		SendVcardRequest(uint16) apcp.Frame
	}

	log *log.Logger

	// diskID is the BMC virtual-drive slot this image is attached to. The
	// BMC lists its slots in VDISK_INFO; the Avocent Java client asks for
	// that list (GET_VDISK_INFO, disk 0xFFFF) before attaching anything.
	diskID    uint16
	slots     []Slot
	requested sync.Once
	reads     int
	out       []byte    // reused buffer for read answers
	stats     readStats // throughput accounting for the log
	retries   int       // attach retries after "already attached"
	attachMu  sync.Mutex
}

type readStats struct {
	since, lastDone time.Time
	busy, wait      time.Duration
	reads           int
	bytes           int64
}

// Slot is one BMC virtual-drive slot from VDISK_INFO, decoded like the
// Avocent VirtualMedia client's DriveInfo: drive type, status (0 = free),
// capabilities.
type Slot struct {
	Type   byte
	Status byte
	Caps   uint16
}

// Drive types (com.avocent.vm.DriveInfo).
const (
	SlotRemovable = 1 // USB disk
	SlotCD        = 2
	SlotFloppy    = 4
	SlotSmartCard = 8
)

// DiskID reports the slot the image was attached to.
func (s *Session) DiskID() uint16 { return s.diskID }

// parseSlots decodes a VDISK_INFO payload: [0..1] disk id, [2..3] count,
// then count × {type, status, capabilities(BE16)} (com.avocent.vm.VDiskInfo).
func parseSlots(p []byte) []Slot {
	if len(p) < 4 {
		return nil
	}
	n := int(binary.BigEndian.Uint16(p[2:4]))
	var out []Slot
	for i := 0; i < n && 4+4*i+4 <= len(p); i++ {
		o := 4 + 4*i
		out = append(out, Slot{Type: p[o], Status: p[o+1], Caps: binary.BigEndian.Uint16(p[o+2 : o+4])})
	}
	return out
}

// wantedSlotTypes lists the drive types this media may use, in preference
// order (ApplianceSession.mapDrive: ISO → CD; images → removable, or floppy
// for small floppy images).
func (m *Media) wantedSlotTypes() []byte {
	switch {
	case m.isCD:
		return []byte{SlotCD}
	case m.isFloppy:
		return []byte{SlotFloppy, SlotRemovable}
	}
	return []byte{SlotRemovable}
}

// chooseSlot is ApplianceSession.remoteDeviceAvailable: the first slot of a
// wanted type whose status is 0 (free). ok=false if there is none.
func chooseSlot(slots []Slot, types []byte) (uint16, bool) {
	for _, t := range types {
		for i, sl := range slots {
			if sl.Type == t && sl.Status == 0 {
				return uint16(i), true
			}
		}
	}
	return 0, false
}

// deviceStatusText names DEVICE_STATUS codes as the Java client's messages
// (com.avocent.vm.a).
func deviceStatusText(code int32) string {
	switch code {
	case 0:
		return "OK"
	case 2:
		return "read failed"
	case 4:
		return "mapping failed: USB not connected"
	case 5:
		return "mapping failed: drive already attached"
	case 6:
		return "read failed: unknown drive"
	case 8:
		return "mapping failed"
	case -1:
		return "unknown device error"
	}
	return fmt.Sprintf("status %d", code)
}

// Run enters the request/response loop until the BMC closes the
// connection or ctx is cancelled. Should be started after apcp.Session
// login succeeds and heartbeat is running.
func (s *Session) Run() error {
	// Announce our virtual disk. Like the Java client, first ask the BMC
	// for its drive slots; attach once the list arrives (handle →
	// MsgVdiskInfo), or to slot 0 after 3 s if this firmware doesn't answer.
	if s.Media != nil {
		if err := s.send(apcp.MsgGetVdiskInfo, []byte{0xFF, 0xFF}); err != nil {
			return err
		}
		go func() {
			time.Sleep(6 * time.Second)
			s.requestOnce(nil)
		}()
	}
	// Announce smart-card reader if present.
	if s.VCard != nil {
		frame := s.VCard.SendVcardRequest(0)
		if err := s.sendFrame(frame); err != nil {
			return err
		}
	}
	for {
		f, err := apcp.ReadFrame(s.Conn)
		if err != nil {
			return err
		}
		if err := s.handle(f); err != nil {
			return err
		}
	}
}

// handle dispatches one server-initiated AVMP frame.
func (s *Session) handle(f apcp.Frame) error {
	switch f.Type {
	case apcp.MsgVdiskInfo: // 0x8200: BMC asking about our vdisk
		return s.respondVdiskInfo(f)
	case apcp.MsgDeviceStatus: // 0x8410: BMC reports the drive's state / errors
		if len(f.Payload) >= 6 {
			disk := binary.BigEndian.Uint16(f.Payload[0:2])
			code := int32(binary.BigEndian.Uint32(f.Payload[2:6]))
			s.debug("← DEVICE_STATUS disk=%d %s", disk, deviceStatusText(code))
			if code == 5 && disk == s.diskID && s.Media != nil {
				go s.reattach()
			}
		} else {
			s.debug("← DEVICE_STATUS payload=%x", f.Payload)
		}
		return nil
	case apcp.MsgVdiskRead: // 0x8300: BMC wants sectors
		return s.respondVdiskRead(f)
	case apcp.MsgVdiskWrite: // 0x8310: BMC wants to write sectors
		return s.respondVdiskWrite(f)
	case apcp.MsgVcardXferBlock: // 0x8301: BMC wants smart-card APDU
		return s.respondVcardXferBlock(f)
	case apcp.MsgVdiskGetAlternateTocData: // 0x8320: BMC wants multi-session TOC
		return s.respondAlternateTocData(f)
	case apcp.MsgDisconnect: // 0x8110
		s.debug("← DISCONNECT reason=%d", f.Payload[0])
		return io.EOF
	case apcp.MsgVdiskRequestRelease, msgReleaseMapping: // 0x8140 (upstream) / 0x8240 (Java client)
		s.debug("← release request 0x%04x payload=%x", f.Type, f.Payload)
		return s.sendVdiskRelease(s.diskID)
	case apcp.MsgDeviceConfigurationOption: // 0x8430
		s.debug("← DEVICE_CONFIG_OPTION len=%d", len(f.Payload))
		return nil
	default:
		s.debug("← UNHANDLED type=0x%04x len=%d", f.Type, len(f.Payload))
	}
	return nil
}

// respondVdiskInfo handles VDISK_INFO, the BMC's slot list. The first list
// on a new session can be a not-ready placeholder (on the MD90-FS0: three
// slots of type 0, status 2), so attach as soon as a list shows a free slot
// of the right type, exactly once.
func (s *Session) respondVdiskInfo(f apcp.Frame) error {
	slots := parseSlots(f.Payload)
	s.debug("← VDISK_INFO slots=%+v", slots)
	if s.Media == nil {
		return nil
	}
	s.attachMu.Lock()
	s.slots = slots
	s.attachMu.Unlock()
	if slot, ok := chooseSlot(slots, s.Media.wantedSlotTypes()); ok {
		s.attach(slot)
	}
	return nil
}

// attach sends the mapping request for slot, once per session.
func (s *Session) attach(slot uint16) {
	s.requested.Do(func() {
		s.diskID = slot
		s.debug("attaching %s image (%d × %d-byte blocks) to slot %d", s.Media.Type(), s.Media.blocks, s.Media.blockSize, slot)
		if err := s.sendVdiskRequest(slot); err != nil {
			s.debug("map request: %v", err)
		}
	})
}

// reattach handles "mapping failed: drive already attached" — typically a
// mapping left over from an earlier session that ended without releasing
// it. Release the slot and map it again, once.
func (s *Session) reattach() {
	s.attachMu.Lock()
	defer s.attachMu.Unlock()
	if s.Media == nil || s.retries >= 1 {
		return
	}
	s.retries++
	s.debug("slot %d busy — releasing and mapping again", s.diskID)
	_ = s.sendVdiskRelease(s.diskID)
	time.Sleep(700 * time.Millisecond)
	if err := s.sendVdiskRequest(s.diskID); err != nil {
		s.debug("map request: %v", err)
	}
}

// requestOnce is the fallback when no usable slot list arrived in time:
// map to the first slot of the right type in the last list (even if not
// marked free), else slot 0.
func (s *Session) requestOnce(_ []Slot) {
	if s.Media == nil {
		return
	}
	s.attachMu.Lock()
	slots := s.slots
	s.attachMu.Unlock()
	slot := uint16(0)
	for i, sl := range slots {
		if sl.Type == s.Media.wantedSlotTypes()[0] {
			slot = uint16(i)
			break
		}
	}
	s.requested.Do(func() {
		s.diskID = slot
		s.debug("no free %s slot reported — mapping to slot %d anyway", s.Media.Type(), slot)
		if err := s.sendVdiskRequest(slot); err != nil {
			s.debug("map request: %v", err)
		}
	})
}

// respondVdiskRead honours a BMC request for a range of sectors. Layout
// (from PacketAVMP getDiskStartBlock/getDiskNumberOfBlocks):
//
//	payload[0..1] : disk id (short)
//	payload[2..5] : start block (int)
//	payload[6..9] : number of blocks (int)
//	payload[10..13]: blocking factor (int)
func (s *Session) respondVdiskRead(f apcp.Frame) error {
	arrived := time.Now()
	if len(f.Payload) < 14 {
		return fmt.Errorf("vm: VDISK_READ payload too short: %d", len(f.Payload))
	}
	diskID := binary.BigEndian.Uint16(f.Payload[0:2])
	startBlk := int(binary.BigEndian.Uint32(f.Payload[2:6]))
	nBlks := int(binary.BigEndian.Uint32(f.Payload[6:10]))
	blkFactor := int(binary.BigEndian.Uint32(f.Payload[10:14]))
	s.reads++
	if s.reads <= 40 || s.reads%2000 == 0 {
		s.debug("← VDISK_READ #%d id=%d start=%d n=%d bf=%d", s.reads, diskID, startBlk, nBlks, blkFactor)
	}
	if blkFactor <= 0 {
		blkFactor = nBlks
	}

	if s.Media == nil {
		return s.sendClientStatus(diskID, 2) // error
	}

	// Build the whole answer (one READ_DATA frame per blkFactor blocks, as
	// the Java client sends them, then CLIENT_STATUS) in one buffer and send
	// it with a single write. Every write on this TLS 1.0 connection costs
	// the BMC's small CPU an extra record (Go splits each CBC write 1/n-1)
	// and an extra packet, and the sectors are read straight into the frame.
	bytesPerBlock := s.Media.blockSize
	out := s.out[:0]
	remaining := nBlks
	current := startBlk
	for remaining > 0 {
		chunk := min(remaining, blkFactor)
		length := chunk * bytesPerBlock
		var body []byte
		out, body = appendFrame(out, apcp.MsgVdiskReadData, 10+length)
		binary.BigEndian.PutUint16(body[0:2], diskID)
		binary.BigEndian.PutUint32(body[2:6], uint32(current))
		binary.BigEndian.PutUint32(body[6:10], uint32(chunk))
		data := body[10:]
		off := int64(current) * int64(bytesPerBlock)
		n, err := s.Media.f.ReadAt(data, off)
		if err != nil && err != io.EOF {
			s.debug("read: %v", err)
			s.out = out[:0]
			return s.sendClientStatus(diskID, 2)
		}
		clear(data[n:]) // past the end of the image: zeros, not stale bytes
		remaining -= chunk
		current += chunk
	}
	var st []byte
	out, st = appendFrame(out, apcp.MsgClientStatus, 6)
	binary.BigEndian.PutUint16(st[0:2], diskID)
	binary.BigEndian.PutUint32(st[2:6], 0)
	s.out = out[:0]
	if err := s.writeRaw(out); err != nil {
		return err
	}
	s.Media.bytesRead.Add(uint64(nBlks * bytesPerBlock))
	s.readStats(arrived, nBlks*bytesPerBlock)
	return nil
}

// appendFrame appends an AVMP header for a frame of type typ with an n-byte
// payload to out, and returns the extended buffer and the payload slice to
// fill in.
func appendFrame(out []byte, typ uint16, n int) ([]byte, []byte) {
	start := len(out)
	total := apcp.AVMPHeaderLen + n
	out = slices.Grow(out, total)[:start+total]
	copy(out[start:start+4], apcp.MagicAVMP[:])
	binary.BigEndian.PutUint32(out[start+4:start+8], uint32(total))
	binary.BigEndian.PutUint16(out[start+8:start+10], typ)
	return out, out[start+apcp.AVMPHeaderLen:]
}

// writeRaw writes already-encoded frames under the shared write lock.
func (s *Session) writeRaw(b []byte) error {
	s.WriteMu.Lock()
	defer s.WriteMu.Unlock()
	_, err := s.Conn.Write(b)
	return err
}

// readStats logs virtual-media throughput every 10 s while the BMC is
// reading, split into the time we take per read (file read + send) and the
// time spent waiting for the BMC's next request, so a slow transfer shows
// which side it's waiting on.
func (s *Session) readStats(arrived time.Time, n int) {
	done := time.Now()
	st := &s.stats
	if st.since.IsZero() {
		st.since = arrived
	}
	if !st.lastDone.IsZero() {
		if gap := arrived.Sub(st.lastDone); gap < 2*time.Second { // ignore idle pauses
			st.wait += gap
		}
	}
	st.lastDone = done
	st.busy += done.Sub(arrived)
	st.reads++
	st.bytes += int64(n)
	if wall := done.Sub(st.since); wall >= 10*time.Second {
		active := st.busy + st.wait
		if active <= 0 {
			active = time.Millisecond
		}
		s.debug("throughput: %.1f MB in %.0f s (%.2f MB/s while reading); %d reads of %.0f KB avg; per read %.2f ms ours, %.2f ms waiting for the BMC",
			float64(st.bytes)/1e6, wall.Seconds(), float64(st.bytes)/1e6/active.Seconds(),
			st.reads, float64(st.bytes)/1024/float64(st.reads),
			float64(st.busy.Microseconds())/1000/float64(st.reads),
			float64(st.wait.Microseconds())/1000/float64(st.reads))
		*st = readStats{}
	}
}

// respondVdiskWrite honours a BMC write request for writable USB devices.
func (s *Session) respondVdiskWrite(f apcp.Frame) error {
	if len(f.Payload) < 14 {
		return nil
	}
	diskID := binary.BigEndian.Uint16(f.Payload[0:2])

	// If media is read-only, refuse
	if s.Media == nil || s.Media.readOnly {
		return s.sendClientStatus(diskID, 3) // 3 = access-denied
	}

	// Payload layout (from PacketAVMP):
	//   [0..1] : disk id (short)
	//   [2..5] : start block (int)
	//   [6..9] : number of blocks (int)
	//   [10..13]: blocking factor (int)
	//   [14..] : sector data (nBlocks * blockSize bytes)
	startBlk := int(binary.BigEndian.Uint32(f.Payload[2:6]))
	nBlks := int(binary.BigEndian.Uint32(f.Payload[6:10]))
	data := f.Payload[14:]

	expectedLen := nBlks * s.Media.blockSize
	if len(data) < expectedLen {
		s.debug("VDISK_WRITE short data: got %d, need %d", len(data), expectedLen)
		return s.sendClientStatus(diskID, 2) // error
	}

	// Write to backing file
	off := int64(startBlk) * int64(s.Media.blockSize)
	if _, err := s.Media.f.WriteAt(data[:expectedLen], off); err != nil {
		s.debug("write: %v", err)
		return s.sendClientStatus(diskID, 2)
	}

	s.Media.dirty = true
	s.Media.bytesWritten.Add(uint64(expectedLen))
	s.debug("← VDISK_WRITE id=%d start=%d n=%d ✓", diskID, startBlk, nBlks)
	return s.sendClientStatus(diskID, 0) // success
}

// respondVcardXferBlock handles a smart-card APDU request from the BMC.
func (s *Session) respondVcardXferBlock(f apcp.Frame) error {
	if s.VCard == nil {
		s.debug("← VCARD_XFER_BLOCK but no VCard session — ignoring")
		return nil
	}
	resp, err := s.VCard.HandleVcardXferBlock(f.Payload)
	if err != nil {
		s.debug("vcard handle err: %v", err)
		return nil
	}
	return s.sendFrame(resp)
}

// respondAlternateTocData handles a request for multi-session CD TOC.
// Payload layout (request):
//
//	[0..1]: disk id (short BE)
//
// For now, we return an empty TOC (indicating single-session standard ISO).
// Full multi-session support would parse the ISO 9660 volume descriptors.
func (s *Session) respondAlternateTocData(f apcp.Frame) error {
	if len(f.Payload) < 2 {
		return nil
	}
	diskID := binary.BigEndian.Uint16(f.Payload[0:2])
	s.debug("← VDISK_GET_ALTERNATE_TOC_DATA id=%d", diskID)

	// Send empty TOC data (single session)
	// Payload layout (response MsgVdiskAlternateTocData):
	//   [0..1]: disk id (short BE)
	//   [2..5]: TOC data length (int BE)
	//   [6..]: TOC data (empty for single-session)
	body := make([]byte, 6)
	binary.BigEndian.PutUint16(body[0:2], diskID)
	binary.BigEndian.PutUint32(body[2:6], 0) // zero-length TOC = single session
	return s.send(apcp.MsgVdiskAlternateTocData, body)
}

// Detach releases the currently attached media on the given drive ID and
// closes the backing file. The AVMP session itself stays open — callers
// that want to fully tear it down should close the underlying connection.
func (s *Session) Detach(diskID uint16) error {
	if s.Media == nil {
		return nil
	}
	sendErr := s.sendVdiskRelease(s.diskID)
	closeErr := s.Media.Close()
	s.Media = nil
	if sendErr != nil {
		return sendErr
	}
	return closeErr
}

// isoTOC is the CD table of contents the Avocent VirtualMedia client sends
// for every ISO image (LocalDrives.getCdTocFromImage): a READ TOC format-0
// response with one data track at LBA 0 and a fixed lead-out.
var isoTOC = []byte{
	0x00, 0x12, 0x01, 0x01, // data length 18, first/last track 1
	0x00, 0x14, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, // track 1: data, LBA 0
	0x00, 0x14, 0xAA, 0x00, 0x00, 0x11, 0x76, 0xE0, // lead-out
}

// sendVdiskRequest maps the media to slot diskID, exactly as the Avocent
// VirtualMedia client (avctVM.jar, ApplianceSession.cmdMapCdDrive /
// cmdMapFloppyDrive and PacketAVMP.setVDiskRequest*Fields) does:
//
// CD (VDISK_REQUEST 0x0210):
//
//	[0..1] disk  [2..5] block size  [6..9] blocks  [10] 1 (read-only)
//	[11] min(blocks,255)  [12..13] TOC length  [14..] TOC
//
// USB / floppy (VDISK_REQUEST2 0x0211):
//
//	[0..1] disk  [2..5] block size  [6..9] blocks  [10] read-only
//	[11] min(blocks,255)  [12..13] cylinders  [14] heads  [15] sectors
//
// Upstream beefkvm sent the block count in place of the block size and the
// file name in place of the TOC/geometry, which this BMC rejected.
func (s *Session) sendVdiskRequest(diskID uint16) error {
	m := s.Media
	blocks := uint32(m.blocks)
	small := byte(0xFF)
	if blocks <= 255 {
		small = byte(blocks)
	}
	if m.isCD {
		body := make([]byte, 14+len(isoTOC))
		binary.BigEndian.PutUint16(body[0:2], diskID)
		binary.BigEndian.PutUint32(body[2:6], uint32(m.blockSize))
		binary.BigEndian.PutUint32(body[6:10], blocks)
		body[10] = 1
		body[11] = small
		binary.BigEndian.PutUint16(body[12:14], uint16(len(isoTOC)))
		copy(body[14:], isoTOC)
		return s.send(apcp.MsgVdiskRequest, body)
	}
	c, h, sec := m.Geometry()
	body := make([]byte, 16)
	binary.BigEndian.PutUint16(body[0:2], diskID)
	binary.BigEndian.PutUint32(body[2:6], uint32(m.blockSize))
	binary.BigEndian.PutUint32(body[6:10], blocks)
	if m.readOnly {
		body[10] = 1
	}
	body[11] = small
	binary.BigEndian.PutUint16(body[12:14], uint16(c))
	body[14] = byte(h)
	body[15] = byte(sec)
	return s.send(apcp.MsgVdiskRequest2, body)
}

// Geometry returns cylinders/heads/sectors for a disk image like
// LocalDrive.queryCHS: heads and sectors-per-track from the boot sector's
// BPB when it has a plausible one, standard floppy geometries by size,
// otherwise 255/63; cylinders from the block count; images over 8 GB
// report 16383/16/63.
func (m *Media) Geometry() (cyl, heads, sectors int) {
	blocks := m.blocks
	if blocks > 16450560 {
		return 16383, 16, 63
	}
	switch blocks {
	case 2880:
		heads, sectors = 2, 18 // 1.44 MB
	case 5760:
		heads, sectors = 2, 36 // 2.88 MB
	case 2400:
		heads, sectors = 2, 15 // 1.2 MB
	case 1440:
		heads, sectors = 2, 9 // 720 KB
	}
	if heads == 0 && m.f != nil {
		bs := make([]byte, 512)
		if n, _ := m.f.ReadAt(bs, 0); n == 512 && bs[510] == 0x55 && bs[511] == 0xAA {
			spt := int(binary.LittleEndian.Uint16(bs[0x18:0x1A]))
			nh := int(binary.LittleEndian.Uint16(bs[0x1A:0x1C]))
			if spt >= 1 && spt <= 63 && nh >= 1 && nh <= 255 {
				heads, sectors = nh, spt
			}
		}
	}
	if heads == 0 {
		heads, sectors = 255, 63
	}
	cyl = int(blocks / int64(heads*sectors))
	if cyl < 1 {
		cyl = 1
	}
	if cyl > 65535 {
		cyl = 65535
	}
	return cyl, heads, sectors
}

// sendVdiskRequestCD is deprecated, use sendVdiskRequest.
func (s *Session) sendVdiskRequestCD(diskID uint16, numDrives int) error {
	return s.sendVdiskRequest(diskID)
}

// sendVdiskRequestUSB is deprecated, use sendVdiskRequest.
func (s *Session) sendVdiskRequestUSB(diskID uint16) error {
	return s.sendVdiskRequest(diskID)
}

// sendVdiskRelease tells the BMC to unmount the disk.
func (s *Session) sendVdiskRelease(diskID uint16) error {
	body := make([]byte, 2)
	binary.BigEndian.PutUint16(body[0:2], diskID)
	return s.send(apcp.MsgVdiskRelease, body)
}

// sendVdiskReadData sends a chunk of sector data back to the BMC.
// Layout (PacketAVMP.setVDiskReadDataFields):
//
//	payload[0..1] : disk id
//	payload[2..5] : start block
//	payload[6..9] : number of blocks
//	payload[10..] : sector data (nBlocks * blockSize bytes)
func (s *Session) sendVdiskReadData(diskID uint16, startBlk, nBlks int, data []byte) error {
	body := make([]byte, 10+len(data))
	binary.BigEndian.PutUint16(body[0:2], diskID)
	binary.BigEndian.PutUint32(body[2:6], uint32(startBlk))
	binary.BigEndian.PutUint32(body[6:10], uint32(nBlks))
	copy(body[10:], data)
	return s.send(apcp.MsgVdiskReadData, body)
}

// sendClientStatus signals success (0), busy (1), error (2), access-denied (3).
func (s *Session) sendClientStatus(diskID uint16, status uint32) error {
	body := make([]byte, 6)
	binary.BigEndian.PutUint16(body[0:2], diskID)
	binary.BigEndian.PutUint32(body[2:6], status)
	return s.send(apcp.MsgClientStatus, body)
}

// send writes an AVMP frame under the shared write lock.
func (s *Session) send(msgType uint16, body []byte) error {
	frame := apcp.Frame{Type: msgType, Payload: body}
	return s.sendFrame(frame)
}

// sendFrame writes a pre-built frame under the shared write lock.
func (s *Session) sendFrame(frame apcp.Frame) error {
	buf := frame.Encode()
	s.WriteMu.Lock()
	defer s.WriteMu.Unlock()
	_, err := s.Conn.Write(buf)
	return err
}

func (s *Session) debug(fmt string, args ...any) {
	if s.log != nil {
		s.log.Printf(fmt, args...)
	}
}

// SetLogger sets the logger used for debug messages.
func (s *Session) SetLogger(l *log.Logger) { s.log = l }

// pathBase returns the last component of a filesystem path.
func pathBase(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			return p[i+1:]
		}
	}
	return p
}
