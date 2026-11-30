//go:build windows

package main

// Native Windows console window: draws the BMC framebuffer directly with GDI
// (StretchDIBits — the framebuffer's ARGB words are already in the BGRA order
// a 32-bit DIB expects, so no conversion), forwards keyboard and mouse as USB
// HID events, and puts power, keyboard macros, virtual media and view options
// in a normal menu bar. No browser, no HTTP server, no WebSocket.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/zheng1/beefkvm/internal/input"
)

func nativeUIAvailable() bool { return true }

const (
	consoleClass = "IPMIConsoleScreen"
	msgUICall    = wmApp + 1

	timerFrame  = 1
	timerStatus = 2

	idPowerOn    = 100
	idPowerOff   = 101
	idPowerReset = 102
	idPowerCycle = 103
	idPowerSoft  = 104
	idBootBase   = 110 // + index into bootDevices

	idMacroBase   = 200 // + index into keyMacros
	idTypeClip    = 250
	idCaptureKeys = 251

	idMountCD       = 300
	idMountUSB      = 301
	idMountUSBRW    = 302
	idMountFloppy   = 303
	idMountFloppyRW = 304
	idUnmount       = 310
	idRecentBase    = 320 // + index into recent list

	idViewFit     = 400
	idViewActual  = 401
	idViewRefresh = 402
	idViewLog     = 403
	idThemeAuto   = 410
	idThemeLight  = 411
	idThemeDark   = 412
)

var bootDevices = []struct{ label, dev string }{
	{"Default (no override)", "none"},
	{"Network (PXE)", "pxe"},
	{"CD/DVD (virtual media)", "cd"},
	{"Hard disk", "hdd"},
	{"BIOS setup", "bios"},
}

type nativeConsole struct {
	b       *bridge
	hwnd    uintptr
	ui      uiQueue
	title   string
	dataDir string
	logPath string

	menu, menuPower, menuBoot, menuKeys, menuMedia, menuRecent, menuView uintptr

	fit     bool
	capture bool
	dpi     int
	font    uintptr
	bgBrush uintptr
	sbBrush uintptr
	sbText  uintptr

	// Where the image was last drawn (client coordinates) and its source size.
	dx, dy, dw, dh int
	fbW, fbH       int
	statusText     string
	lastTitle      string

	held     map[uint16]bool
	mouseX   int
	mouseY   int
	mouseBtn byte
	mouseIn  bool

	power    atomic.Value // "on" | "off" | "" (unknown / no IPMI)
	busy     atomic.Bool  // a mount/unmount is in progress
	pasting  atomic.Bool
	recent   []recentMedia
	hook     uintptr
	settings consoleSettings

	themeMode string
	pal       *palette
	menuTheme uintptr
}

// consoleSettings persist per user (all connections) in the data folder.
type consoleSettings struct {
	Fit     bool `json:"fit"`
	Capture bool `json:"capture"`
}

var (
	theConsole     *nativeConsole
	consoleProcCb  = syscall.NewCallback(consoleWndProc)
	keyboardHookCb = syscall.NewCallback(lowLevelKeyboardProc)
)

func runNativeConsole(b *bridge) {
	dataDir := os.Getenv("BEEFKVM_DATADIR")
	if dataDir == "" {
		dataDir = appDataDir()
	}
	title := os.Getenv("BEEFKVM_TITLE")
	if title == "" {
		title = b.host
	}
	c := &nativeConsole{
		b: b, title: title, dataDir: dataDir, logPath: os.Getenv("BEEFKVM_LOGPATH"),
		held: map[uint16]bool{},
	}
	c.settings = loadConsoleSettings(dataDir)
	c.fit, c.capture = c.settings.Fit, c.settings.Capture
	c.recent = loadRecentMedia(dataDir)
	c.power.Store("")
	theConsole = c

	// All window work happens on this one locked OS thread.
	runtime.LockOSThread()
	initNativeUI(dataDir)
	c.themeMode = loadThemeMode(dataDir)
	applyAppTheme(isDark(c.themeMode)) // before menus exist, so popups match

	c.bgBrush, _, _ = procCreateSolidBrush.Call(rgb(16, 16, 16))
	c.sbBrush, _, _ = procCreateSolidBrush.Call(rgb(32, 32, 32))
	registerClass(consoleClass, consoleProcCb, 0)
	c.buildMenus()

	// Initial size: the remote screen at 100% of the monitor's scaling, plus
	// the status bar, capped to the work area.
	b.fbMu.Lock()
	fbW, fbH := b.fb.W, b.fb.H
	b.fbMu.Unlock()
	wa := workArea()
	hwnd := createWindow(0, consoleClass, c.windowTitle(), wsOverlappedWindow,
		int32(cwUseDefault), int32(cwUseDefault), 1100, 860, 0, c.menu)
	if hwnd == 0 {
		fatalDialog("Could not create the console window.")
	}
	c.hwnd = hwnd
	c.ui.hwnd, c.ui.msg = hwnd, msgUICall
	c.applyTheme()
	c.onDPI(windowDPI(hwnd))
	c.resizeForScreen(fbW, fbH, wa)

	c.hook, _, _ = procSetWindowsHookExW.Call(whKeyboardLL, keyboardHookCb, moduleHandle(), 0)
	procSetTimer.Call(hwnd, timerFrame, 33, 0) // ≤30 repaints/s; the BMC sends fewer
	procSetTimer.Call(hwnd, timerStatus, 500, 0)
	procShowWindow.Call(hwnd, swShowNormal)
	procUpdateWindow.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	go c.pollPower()
	log.Printf("native console: window open for %s", title)
	messageLoop(0)

	if c.hook != 0 {
		procUnhookWindowsHookEx.Call(c.hook)
	}
	// Release a mounted image first, so the BMC doesn't keep the slot
	// attached ("drive already attached" on the next connect).
	if m := b.currentMount(); m != nil {
		log.Printf("native console: releasing %s before exit", filepath.Base(m.media.Path))
		_ = b.unmountMedia(m.driveID)
		time.Sleep(300 * time.Millisecond)
	}
	b.teardownSession()
	log.Printf("native console: window closed, session ended")
	os.Exit(0)
}

func (c *nativeConsole) windowTitle() string {
	t := c.title + " — IPMI Console"
	if s := c.b.connStateString(); s != "connected" {
		t += " (" + s + ")"
	}
	return t
}

// resizeForScreen sizes the window so the remote screen shows at 100% of the
// monitor's scale factor, capped to 95% of the work area.
func (c *nativeConsole) resizeForScreen(fbW, fbH int, wa rect) {
	scale := float64(c.dpi) / 96
	cw := int32(float64(fbW) * scale)
	ch := int32(float64(fbH)*scale) + c.statusH()
	r := rect{0, 0, cw, ch}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), wsOverlappedWindow, 1, 0)
	w, h := r.w(), r.h()
	if max := wa.w() * 95 / 100; w > max {
		w = max
	}
	if max := wa.h() * 95 / 100; h > max {
		h = max
	}
	x := wa.Left + (wa.w()-w)/2
	y := wa.Top + (wa.h()-h)/2
	procSetWindowPos.Call(c.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder)
}

func (c *nativeConsole) statusH() int32 { return int32(24 * c.dpi / 96) }

func (c *nativeConsole) onDPI(dpi int) {
	if dpi <= 0 {
		dpi = 96
	}
	c.dpi = dpi
	if c.font != 0 {
		procDeleteObject.Call(c.font)
	}
	c.font = newFont(9, dpi, fwNormal)
}

func (c *nativeConsole) buildMenus() {
	mk := func() uintptr { h, _, _ := procCreatePopupMenu.Call(); return h }
	c.menu, _, _ = procCreateMenu.Call()

	c.menuPower = mk()
	appendMenu(c.menuPower, mfString, idPowerOn, "Power &on")
	appendMenu(c.menuPower, mfString, idPowerSoft, "&Shut down (ACPI soft off)")
	appendMenu(c.menuPower, mfSeparator, 0, "")
	appendMenu(c.menuPower, mfString, idPowerReset, "&Reset")
	appendMenu(c.menuPower, mfString, idPowerCycle, "Power &cycle")
	appendMenu(c.menuPower, mfString, idPowerOff, "Power o&ff (hard)")
	appendMenu(c.menuPower, mfSeparator, 0, "")
	c.menuBoot = mk()
	for i, d := range bootDevices {
		appendMenu(c.menuBoot, mfString, uintptr(idBootBase+i), d.label)
	}
	appendMenu(c.menuPower, mfPopup, c.menuBoot, "&Next boot from")

	c.menuKeys = mk()
	for i, m := range keyMacros {
		appendMenu(c.menuKeys, mfString, uintptr(idMacroBase+i), "Send "+m.Label)
		if i == 0 || i == 5 {
			appendMenu(c.menuKeys, mfSeparator, 0, "")
		}
	}
	appendMenu(c.menuKeys, mfSeparator, 0, "")
	appendMenu(c.menuKeys, mfString, idTypeClip, "&Type clipboard text")
	appendMenu(c.menuKeys, mfSeparator, 0, "")
	appendMenu(c.menuKeys, mfString, idCaptureKeys, "&Capture Windows key, Alt+Tab, Alt+Esc, Ctrl+Esc")

	c.menuMedia = mk()
	appendMenu(c.menuMedia, mfString, idMountCD, "Mount &CD/DVD image (.iso)…")
	appendMenu(c.menuMedia, mfString, idMountUSB, "Mount &USB disk image (read-only)…")
	appendMenu(c.menuMedia, mfString, idMountUSBRW, "Mount USB disk image (&writable)…")
	appendMenu(c.menuMedia, mfString, idMountFloppy, "Mount &floppy image (read-only)…")
	appendMenu(c.menuMedia, mfString, idMountFloppyRW, "Mount floppy image (wr&itable)…")
	appendMenu(c.menuMedia, mfSeparator, 0, "")
	c.menuRecent = mk()
	appendMenu(c.menuMedia, mfPopup, c.menuRecent, "&Recent images")
	appendMenu(c.menuMedia, mfSeparator, 0, "")
	appendMenu(c.menuMedia, mfString, idUnmount, "U&nmount")
	c.rebuildRecentMenu()

	c.menuView = mk()
	appendMenu(c.menuView, mfString, idViewFit, "&Fit to window")
	appendMenu(c.menuView, mfString, idViewActual, "&Actual size (sharpest)")
	appendMenu(c.menuView, mfSeparator, 0, "")
	appendMenu(c.menuView, mfString, idViewRefresh, "&Refresh screen")
	appendMenu(c.menuView, mfSeparator, 0, "")
	appendMenu(c.menuView, mfString, idViewLog, "Open &log")
	appendMenu(c.menuView, mfSeparator, 0, "")
	c.menuTheme = mk()
	appendMenu(c.menuTheme, mfString, idThemeAuto, "Follow &Windows setting")
	appendMenu(c.menuTheme, mfString, idThemeLight, "&Light")
	appendMenu(c.menuTheme, mfString, idThemeDark, "&Dark")
	appendMenu(c.menuView, mfPopup, c.menuTheme, "&Theme")

	appendMenu(c.menu, mfPopup, c.menuPower, "&Power")
	appendMenu(c.menu, mfPopup, c.menuKeys, "&Keyboard")
	appendMenu(c.menu, mfPopup, c.menuMedia, "&Media")
	appendMenu(c.menu, mfPopup, c.menuView, "&View")
}

func (c *nativeConsole) rebuildRecentMenu() {
	for {
		n, _, _ := procGetMenuItemCount.Call(c.menuRecent)
		if int32(n) <= 0 {
			break
		}
		procDeleteMenu.Call(c.menuRecent, 0, mfByPos)
	}
	if len(c.recent) == 0 {
		appendMenu(c.menuRecent, mfString|mfGrayed, idRecentBase+99, "(none yet)")
		return
	}
	for i, r := range c.recent {
		label := fmt.Sprintf("&%d  %s  —  %s", i+1, filepath.Base(r.Path), mediaKindLabel(r.Kind))
		appendMenu(c.menuRecent, mfString, uintptr(idRecentBase+i), label)
	}
}

// updateMenus sets enabled/checked state just before a menu opens.
func (c *nativeConsole) updateMenus() {
	hasIPMI := c.b.ipmi != nil
	for _, id := range []uintptr{idPowerOn, idPowerOff, idPowerReset, idPowerCycle, idPowerSoft} {
		enableMenu(c.menuPower, id, hasIPMI)
	}
	for i := range bootDevices {
		enableMenu(c.menuBoot, uintptr(idBootBase+i), hasIPMI)
	}
	mounted := c.b.currentMount() != nil
	busy := c.busy.Load()
	for _, id := range []uintptr{idMountCD, idMountUSB, idMountUSBRW, idMountFloppy, idMountFloppyRW} {
		enableMenu(c.menuMedia, id, !mounted && !busy)
	}
	for i := range c.recent {
		enableMenu(c.menuRecent, uintptr(idRecentBase+i), !mounted && !busy)
	}
	enableMenu(c.menuMedia, idUnmount, mounted && !busy)
	enableMenu(c.menuKeys, idTypeClip, !c.pasting.Load())
	checkMenu(c.menuKeys, idCaptureKeys, c.capture)
	checkMenu(c.menuView, idViewFit, c.fit)
	checkMenu(c.menuView, idViewActual, !c.fit)
	enableMenu(c.menuView, idViewLog, c.logPath != "")
	checkMenu(c.menuTheme, idThemeAuto, c.themeMode == themeAuto)
	checkMenu(c.menuTheme, idThemeLight, c.themeMode == themeLight)
	checkMenu(c.menuTheme, idThemeDark, c.themeMode == themeDark)
}

// applyTheme (re)applies the light/dark theme to this window.
func (c *nativeConsole) applyTheme() {
	dark := isDark(c.themeMode)
	old := c.pal
	c.pal = newPalette(dark)
	applyAppTheme(dark)
	applyWindowTheme(c.hwnd, dark)
	if dark {
		c.sbText = rgb(200, 200, 200)
		procDeleteObject.Call(c.sbBrush)
		c.sbBrush, _, _ = procCreateSolidBrush.Call(rgb(32, 32, 32))
	} else {
		c.sbText = rgb(32, 32, 32)
		procDeleteObject.Call(c.sbBrush)
		c.sbBrush, _, _ = procCreateSolidBrush.Call(rgb(240, 240, 240))
	}
	old.free()
	invalidate(c.hwnd, nil)
}

func consoleWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	c := theConsole
	if c == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return r
	}
	if r, ok := c.pal.menuBarMessage(hwnd, uint32(msg), wParam, lParam); ok {
		return r
	}
	if uint32(msg) == themeChangedMsg() && themeChangedMsg() != 0 {
		c.themeMode = loadThemeMode(c.dataDir)
		c.applyTheme()
		return 0
	}
	if uint32(msg) == quitConsoleMsg() && quitConsoleMsg() != 0 {
		procDestroyWindow.Call(hwnd) // asked by the manager's Disconnect: no prompt
		return 0
	}
	switch uint32(msg) {
	case wmSettingChange:
		if c.themeMode == themeAuto && isColorSetChange(lParam) {
			c.applyTheme()
		}
	case msgUICall:
		c.ui.drain()
		return 0
	case wmTimer:
		switch wParam {
		case timerFrame:
			c.onFrameTimer()
		case timerStatus:
			c.onStatusTimer()
		}
		return 0
	case wmPaint:
		c.paint(hwnd)
		return 0
	case wmEraseBkgnd:
		return 1 // paint() covers every pixel; skipping the erase avoids flicker
	case wmSize:
		invalidate(hwnd, nil)
		return 0
	case wmKeyDown, wmSysKeyDown:
		c.onKey(uint32(wParam), lParam, true)
		return 0 // never let Alt/F10 open the menu: they belong to the server
	case wmKeyUp, wmSysKeyUp:
		c.onKey(uint32(wParam), lParam, false)
		return 0
	case wmChar, wmSysChar:
		return 0
	case wmKillFocus:
		c.releaseAll()
		return 0
	case wmActivate:
		if loword(wParam) == 0 {
			c.releaseAll()
		}
	case wmMouseMove, wmLButtonDown, wmLButtonUp, wmRButtonDown, wmRButtonUp, wmMButtonDown, wmMButtonUp:
		c.onMouse(uint32(msg), wParam, lParam)
		return 0
	case wmMouseWheel:
		c.onWheel(wParam)
		return 0
	case wmInitMenuPopup:
		c.updateMenus()
		return 0
	case wmCommand:
		if hiword(wParam) == 0 { // menu
			c.onCommand(int(loword(wParam)))
			return 0
		}
	case wmDpiChanged:
		c.onDPI(int(hiword(wParam)))
		if r := ptrFromLParam[rect](lParam); r != nil {
			procSetWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.w()), uintptr(r.h()), swpNoZOrder|swpNoActivate)
		}
		invalidate(hwnd, nil)
		return 0
	case wmClose:
		if m := c.b.currentMount(); m != nil {
			if msgBox(hwnd, "A virtual disk is still mounted ("+filepath.Base(m.media.Path)+").\n\nClosing ends the session and the server loses that disk. Close anyway?",
				c.title, mbYesNo|mbIconWarning|mbDefButton2) != idYes {
				return 0
			}
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procKillTimer.Call(hwnd, timerFrame)
		procKillTimer.Call(hwnd, timerStatus)
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

// ---- drawing ----

func (c *nativeConsole) imageArea() rect {
	cr := clientRect(c.hwnd)
	cr.Bottom -= c.statusH()
	if cr.Bottom < cr.Top {
		cr.Bottom = cr.Top
	}
	return cr
}

func (c *nativeConsole) onFrameTimer() {
	b := c.b
	b.fbMu.Lock()
	dirty := b.fb.Dirty
	b.fb.Dirty = false
	w, h := b.fb.W, b.fb.H
	b.fbMu.Unlock()
	if w != c.fbW || h != c.fbH {
		invalidate(c.hwnd, nil) // resolution change: redo layout and margins
		return
	}
	if dirty {
		a := c.imageArea()
		invalidate(c.hwnd, &a)
	}
}

func (c *nativeConsole) onStatusTimer() {
	s := c.buildStatus()
	if s != c.statusText {
		c.statusText = s
		cr := clientRect(c.hwnd)
		r := rect{0, cr.Bottom - c.statusH(), cr.Right, cr.Bottom}
		invalidate(c.hwnd, &r)
	}
	if t := c.windowTitle(); t != c.lastTitle {
		c.lastTitle = t
		setText(c.hwnd, t)
	}
}

func (c *nativeConsole) buildStatus() string {
	var parts []string
	state := c.b.connStateString()
	parts = append(parts, "● "+strings.ToUpper(state[:1])+state[1:])
	c.b.fbMu.Lock()
	parts = append(parts, fmt.Sprintf("%d×%d", c.b.fb.W, c.b.fb.H))
	c.b.fbMu.Unlock()
	switch c.power.Load().(string) {
	case "on":
		parts = append(parts, "Power: on")
	case "off":
		parts = append(parts, "Power: off")
	}
	if m := c.b.currentMount(); m != nil {
		parts = append(parts, fmt.Sprintf("%s: %s (%s read)", strings.ToUpper(m.media.Type()), filepath.Base(m.media.Path), fmtBytes(m.media.BytesRead())))
	} else if c.busy.Load() {
		parts = append(parts, "Media: working…")
	}
	if c.pasting.Load() {
		parts = append(parts, "Typing clipboard…")
	}
	if c.capture {
		parts = append(parts, "Win/Alt+Tab go to server")
	}
	return strings.Join(parts, "    ·    ")
}

func fmtBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func (c *nativeConsole) paint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	cr := clientRect(hwnd)
	area := c.imageArea()
	b := c.b

	b.fbMu.Lock()
	fbW, fbH := b.fb.W, b.fb.H
	x, y, w, h := placeImage(int(area.w()), int(area.h()), fbW, fbH, c.fit)
	if fbW > 0 && fbH > 0 && len(b.fb.Pixels) >= fbW*fbH {
		bih := bitmapInfoHeader{BiWidth: int32(fbW), BiHeight: -int32(fbH), BiPlanes: 1, BiBitCount: 32, BiCompression: biRGB}
		bih.BiSize = uint32(unsafe.Sizeof(bih))
		mode := uintptr(colorOnColor) // whole-number scales: crisp pixels
		if w%fbW != 0 || h%fbH != 0 {
			mode = halftone // fractional scale: smooth
		}
		procSetStretchBltMode.Call(hdc, mode)
		procSetBrushOrgEx.Call(hdc, 0, 0, 0)
		procStretchDIBits.Call(hdc, uintptr(x), uintptr(y), uintptr(w), uintptr(h),
			0, 0, uintptr(fbW), uintptr(fbH),
			uintptr(unsafe.Pointer(&b.fb.Pixels[0])), uintptr(unsafe.Pointer(&bih)), dibRGBColors, srcCopy)
	}
	b.fbMu.Unlock()
	c.dx, c.dy, c.dw, c.dh, c.fbW, c.fbH = x, y, w, h, fbW, fbH

	// Margins around the image.
	fill := func(r rect) {
		if r.w() > 0 && r.h() > 0 {
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&r)), c.bgBrush)
		}
	}
	X, Y, W, H := int32(x), int32(y), int32(w), int32(h)
	fill(rect{0, 0, area.Right, Y})
	fill(rect{0, Y + H, area.Right, area.Bottom})
	fill(rect{0, Y, X, Y + H})
	fill(rect{X + W, Y, area.Right, Y + H})

	// Status bar.
	sb := rect{0, cr.Bottom - c.statusH(), cr.Right, cr.Bottom}
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&sb)), c.sbBrush)
	old, _, _ := procSelectObject.Call(hdc, c.font)
	procSetBkMode.Call(hdc, transparent)
	procSetTextColor.Call(hdc, c.sbText)
	if c.statusText == "" {
		c.statusText = c.buildStatus()
	}
	pad := int32(10 * c.dpi / 96)
	tr := rect{sb.Left + pad, sb.Top, sb.Right - pad, sb.Bottom}
	txt := u16(c.statusText)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0), uintptr(unsafe.Pointer(&tr)),
		dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis|dtNoPrefix)
	procSelectObject.Call(hdc, old)
}

// ---- keyboard ----

func (c *nativeConsole) sendKey(hid uint16, pressed bool) {
	if hid == 0 {
		return
	}
	if err := c.b.sendInput(input.KeyEvent(hid, pressed)); err != nil {
		return
	}
	if pressed {
		c.held[hid] = true
	} else {
		delete(c.held, hid)
		// The BMC's emulated USB keyboard occasionally drops a frame; a lost
		// release leaves the key stuck (auto-repeating). Releases are
		// idempotent, so send it twice, as the web console did.
		go func() {
			time.Sleep(12 * time.Millisecond)
			_ = c.b.sendInput(input.KeyEvent(hid, false))
		}()
	}
}

func (c *nativeConsole) onKey(vk uint32, lParam uintptr, pressed bool) {
	scan := uint32(lParam>>16) & 0xFF
	ext := (lParam>>24)&1 == 1
	if pressed && (lParam>>30)&1 == 1 {
		return // Windows auto-repeat: the server's OS repeats a held HID key itself
	}
	c.sendKey(keyToHID(vk, scan, ext), pressed)
}

// releaseAll lets go of every key we pressed, e.g. when focus leaves the
// window while a key is held (otherwise it would stay down on the server).
func (c *nativeConsole) releaseAll() {
	for hid := range c.held {
		c.sendKey(hid, false)
	}
}

// lowLevelKeyboardProc grabs keys Windows would otherwise act on itself
// (Windows key, Alt+Tab, Alt+Esc, Alt+Space, Ctrl+Esc, Print Screen) while
// the console window is in front and capture is on, and sends them to the
// server instead. Ctrl+Alt+Del cannot be intercepted by any program; use
// Keyboard → Send Ctrl+Alt+Del.
func lowLevelKeyboardProc(nCode, wParam, lParam uintptr) uintptr {
	c := theConsole
	if int32(nCode) >= 0 && c != nil && c.capture {
		if fg, _, _ := procGetForegroundWindow.Call(); fg == c.hwnd {
			k := ptrFromLParam[kbdLLHookStruct](lParam)
			alt := k.Flags&llkhfAltDown != 0
			grab := false
			switch k.VkCode {
			case vkLWin, vkRWin, vkApps, vkSnapshot:
				grab = true
			case vkTab, vkSpace:
				grab = alt
			case vkEscape:
				grab = alt || keyDown(vkControl)
			}
			if grab {
				up := k.Flags&llkhfUp != 0
				c.sendKey(keyToHID(k.VkCode, k.ScanCode, k.Flags&llkhfExtended != 0), !up)
				return 1
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

func (c *nativeConsole) playStrokes(strokes []keyStroke, step time.Duration) {
	for _, s := range strokes {
		_ = c.b.sendInput(input.KeyEvent(s.HID, s.Pressed))
		time.Sleep(step)
	}
}

func (c *nativeConsole) sendMacro(i int) {
	if i < 0 || i >= len(keyMacros) {
		return
	}
	c.releaseAll()
	strokes := comboStrokes(keyMacros[i].Keys...)
	go c.playStrokes(strokes, 20*time.Millisecond)
}

func (c *nativeConsole) typeClipboard() {
	text := clipboardText(c.hwnd)
	if text == "" {
		msgBox(c.hwnd, "The clipboard has no text to type.", c.title, mbOK|mbIconInfo)
		return
	}
	strokes, skipped := textToStrokes(text)
	if len(strokes) == 0 {
		msgBox(c.hwnd, "None of the clipboard characters can be typed on a US keyboard layout.", c.title, mbOK|mbIconInfo)
		return
	}
	if n := len([]rune(text)); n > 2000 && msgBox(c.hwnd, fmt.Sprintf("Type %d characters into the server? This takes about %d seconds.", n, len(strokes)*14/1000+1),
		c.title, mbYesNo|mbIconQuestion) != idYes {
		return
	}
	c.releaseAll()
	c.pasting.Store(true)
	go func() {
		c.playStrokes(strokes, 14*time.Millisecond) // paced: a burst makes the BMC drop keys
		c.pasting.Store(false)
		if skipped > 0 {
			c.ui.post(func() {
				msgBox(c.hwnd, fmt.Sprintf("%d character(s) were skipped because they aren't on a US keyboard layout.", skipped), c.title, mbOK|mbIconInfo)
			})
		}
	}()
}

// ---- mouse ----

func (c *nativeConsole) onMouse(msg uint32, wParam, lParam uintptr) {
	px, py := lparamXY(lParam)
	var btn byte
	if wParam&mkLButton != 0 {
		btn |= input.ButtonLeft
	}
	if wParam&mkRButton != 0 {
		btn |= input.ButtonRight
	}
	if wParam&mkMButton != 0 {
		btn |= input.ButtonMiddle
	}
	switch msg {
	case wmLButtonDown, wmRButtonDown, wmMButtonDown:
		procSetCapture.Call(c.hwnd)
	case wmLButtonUp, wmRButtonUp, wmMButtonUp:
		if btn == 0 {
			procReleaseCapture.Call()
		}
	}
	inside := int(px) >= c.dx && int(px) < c.dx+c.dw && int(py) >= c.dy && int(py) < c.dy+c.dh
	if !inside && btn == 0 && c.mouseBtn == 0 {
		c.mouseIn = false
		return
	}
	x, y := toFramebuffer(int(px), int(py), c.dx, c.dy, c.dw, c.dh, c.fbW, c.fbH)
	if x == c.mouseX && y == c.mouseY && btn == c.mouseBtn && c.mouseIn {
		return
	}
	c.mouseX, c.mouseY, c.mouseBtn, c.mouseIn = x, y, btn, true
	_ = c.b.sendInput(input.MouseAbsolute(x, y, btn, 0))
}

func (c *nativeConsole) onWheel(wParam uintptr) {
	delta := int16(hiword(wParam))
	wheel := -1
	if delta > 0 {
		wheel = 1
	}
	_ = c.b.sendInput(input.MouseAbsolute(c.mouseX, c.mouseY, c.mouseBtn, wheel))
}

// ---- commands ----

func (c *nativeConsole) onCommand(id int) {
	switch {
	case id >= idPowerOn && id <= idPowerSoft:
		c.powerAction(id)
	case id >= idBootBase && id < idBootBase+len(bootDevices):
		c.setBoot(bootDevices[id-idBootBase])
	case id >= idMacroBase && id < idMacroBase+len(keyMacros):
		c.sendMacro(id - idMacroBase)
	case id == idTypeClip:
		c.typeClipboard()
	case id == idCaptureKeys:
		c.capture = !c.capture
		c.saveSettings()
		c.onStatusTimer()
	case id >= idMountCD && id <= idMountFloppyRW:
		kind := map[int]string{idMountCD: "cd", idMountUSB: "usb", idMountUSBRW: "usb-rw", idMountFloppy: "floppy", idMountFloppyRW: "floppy-rw"}[id]
		c.browseAndMount(kind)
	case id >= idRecentBase && id < idRecentBase+len(c.recent):
		r := c.recent[id-idRecentBase]
		c.mount(r.Path, r.Kind)
	case id == idUnmount:
		c.unmount()
	case id == idViewFit, id == idViewActual:
		c.fit = id == idViewFit
		c.saveSettings()
		invalidate(c.hwnd, nil)
	case id == idViewRefresh:
		c.b.requestScreenRefresh()
	case id == idViewLog:
		if c.logPath != "" {
			shellOpen(c.logPath)
		}
	case id == idThemeAuto, id == idThemeLight, id == idThemeDark:
		c.themeMode = map[int]string{idThemeAuto: themeAuto, idThemeLight: themeLight, idThemeDark: themeDark}[id]
		saveThemeMode(c.dataDir, c.themeMode) // broadcast also updates the other windows
		c.applyTheme()
	}
}

func (c *nativeConsole) powerAction(id int) {
	if c.b.ipmi == nil {
		return
	}
	labels := map[int]string{idPowerOn: "Power on", idPowerOff: "Power off (hard)", idPowerReset: "Reset",
		idPowerCycle: "Power cycle", idPowerSoft: "Shut down (ACPI)"}
	if id != idPowerOn {
		if msgBox(c.hwnd, labels[id]+" "+c.title+"?\n\nAnything unsaved on the server may be lost.", c.title,
			mbYesNo|mbIconWarning|mbDefButton2) != idYes {
			return
		}
	}
	go func() {
		err := c.withIPMI(func(cl ipmiClient) error {
			switch id {
			case idPowerOn:
				return cl.PowerOn()
			case idPowerOff:
				return cl.PowerOff()
			case idPowerReset:
				return cl.PowerReset()
			case idPowerCycle:
				return cl.PowerCycle()
			}
			return cl.PowerSoftShutdown()
		})
		if err != nil {
			c.ui.post(func() { msgBox(c.hwnd, labels[id]+" failed:\n\n"+err.Error(), c.title, mbOK|mbIconError) })
		}
		time.Sleep(2 * time.Second)
		c.refreshPower()
	}()
}

func (c *nativeConsole) setBoot(d struct{ label, dev string }) {
	if c.b.ipmi == nil {
		return
	}
	go func() {
		err := c.withIPMI(func(cl ipmiClient) error { return cl.SetOneTimeBoot(d.dev) })
		c.ui.post(func() {
			if err != nil {
				msgBox(c.hwnd, "Setting the next boot device failed:\n\n"+err.Error(), c.title, mbOK|mbIconError)
			} else if d.dev != "none" {
				msgBox(c.hwnd, "The server will boot from "+d.label+" next time it starts (once).", c.title, mbOK|mbIconInfo)
			}
		})
	}()
}

// ipmiClient is the subset of *ipmi.Client the console uses.
type ipmiClient interface {
	PowerOn() error
	PowerOff() error
	PowerReset() error
	PowerCycle() error
	PowerSoftShutdown() error
	SetOneTimeBoot(string) error
}

func (c *nativeConsole) withIPMI(fn func(ipmiClient) error) error {
	cl, err := c.b.ipmi.ensureClient()
	if err != nil {
		return err
	}
	c.b.ipmi.mu.Lock()
	defer c.b.ipmi.mu.Unlock()
	return fn(cl)
}

func (c *nativeConsole) refreshPower() {
	if c.b.ipmi == nil {
		return
	}
	cl, err := c.b.ipmi.ensureClient()
	if err != nil {
		c.power.Store("")
		return
	}
	c.b.ipmi.mu.Lock()
	st, err := cl.PowerStatus()
	c.b.ipmi.mu.Unlock()
	switch {
	case err != nil:
		c.power.Store("")
	case st.PowerOn:
		c.power.Store("on")
	default:
		c.power.Store("off")
	}
}

func (c *nativeConsole) pollPower() {
	for {
		c.refreshPower()
		time.Sleep(5 * time.Second)
	}
}

// ---- virtual media ----

func (c *nativeConsole) browseAndMount(kind string) {
	base, _ := splitMediaKind(kind)
	dir := ""
	if len(c.recent) > 0 {
		dir = filepath.Dir(c.recent[0].Path)
	}
	path, err := pickMediaFile(base, dir)
	if err != nil {
		msgBox(c.hwnd, err.Error(), c.title, mbOK|mbIconError)
		return
	}
	if path != "" {
		c.mount(path, kind)
	}
}

func (c *nativeConsole) mount(path, kind string) {
	base, writable := splitMediaKind(kind)
	if writable && msgBox(c.hwnd, "The server will be able to change "+filepath.Base(path)+" on this PC. Continue?",
		c.title, mbYesNo|mbIconWarning|mbDefButton2) != idYes {
		return
	}
	if !c.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.busy.Store(false)
		media, err := openLocalMedia(base, path, writable)
		if err == nil {
			if _, err = c.b.mountMediaSubchannel(media); err != nil {
				media.Close()
			}
		}
		c.ui.post(func() {
			if err != nil {
				msgBox(c.hwnd, "Could not mount "+path+":\n\n"+err.Error(), c.title, mbOK|mbIconError)
				return
			}
			c.recent = addRecentMedia(c.dataDir, path, kind)
			c.rebuildRecentMenu()
			c.onStatusTimer()
		})
	}()
}

func (c *nativeConsole) unmount() {
	m := c.b.currentMount()
	if m == nil {
		return
	}
	if msgBox(c.hwnd, "Unmount "+filepath.Base(m.media.Path)+"? The server will see the disk disappear.", c.title,
		mbYesNo|mbIconQuestion) != idYes {
		return
	}
	if !c.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.busy.Store(false)
		err := c.b.unmountMedia(m.driveID)
		// The subchannel's Run loop removes the mount asynchronously.
		for i := 0; i < 50 && c.b.currentMount() != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		c.ui.post(func() {
			if err != nil {
				msgBox(c.hwnd, "Unmount: "+err.Error(), c.title, mbOK|mbIconError)
			}
			c.onStatusTimer()
		})
	}()
}

// ---- settings ----

func loadConsoleSettings(dataDir string) consoleSettings {
	s := consoleSettings{Fit: true, Capture: true}
	if b, err := os.ReadFile(filepath.Join(dataDir, "console-settings.json")); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (c *nativeConsole) saveSettings() {
	c.settings = consoleSettings{Fit: c.fit, Capture: c.capture}
	if b, err := json.Marshal(c.settings); err == nil {
		_ = os.WriteFile(filepath.Join(c.dataDir, "console-settings.json"), b, 0o600)
	}
}
