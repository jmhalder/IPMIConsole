//go:build windows

package main

// Native Windows connection manager: a small dialog-style window with the
// saved connections on the left and the selected one's details on the right.
// It reuses the web manager's storage (connections.json, Windows Credential
// Manager, certificate pinning) and starts one console process per BMC,
// exactly as before — only the presentation is native.

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	managerClass = "IPMIConsoleManager"

	idList       = 1001
	idNew        = 1002
	idDelete     = 1003
	idName       = 1010
	idHost       = 1011
	idPort       = 1012
	idUser       = 1013
	idPass       = 1014
	idRemember   = 1015
	idIPMIMode   = 1016
	idIPMIUser   = 1017
	idIPMIPass   = 1018
	idCertText   = 1019
	idForget     = 1020
	idConnect    = 1 // IDOK: Enter anywhere in the window presses Connect
	idSave       = 1021
	idDisconnect = 1022
	idStatus     = 1023
	idLogs       = 1024
	idThemeLabel = 1030
	idThemeCombo = 1031
	idVMCrypto   = 1032

	esNumber = 0x2000
)

type ctlSpec struct {
	id         int
	class      string
	text       string
	style, ex  uintptr
	x, y, w, h int32
	bold       bool
}

// Layout at 96 DPI; scaled for the monitor.
var managerLayout = []ctlSpec{
	{1100, "STATIC", "Saved connections", ssLeft, 0, 12, 10, 220, 18, true},
	{idList, "LISTBOX", "", wsTabStop | wsVScroll | lbsNotify | lbsNoIntegralHeight | lbsOwnerDrawFixed | lbsHasStrings, wsExClientEdge, 12, 32, 220, 330, false},
	{idNew, "BUTTON", "&New", wsTabStop | bsPushButton, 0, 12, 370, 106, 28, false},
	{idDelete, "BUTTON", "&Delete", wsTabStop | bsPushButton, 0, 126, 370, 106, 28, false},
	{idLogs, "BUTTON", "Open &logs folder", wsTabStop | bsPushButton, 0, 12, 404, 220, 26, false},
	{idThemeLabel, "STATIC", "Theme", ssLeft, 0, 12, 446, 52, 18, false},
	{idThemeCombo, "COMBOBOX", "", wsTabStop | cbsDropDownList | wsVScroll, 0, 66, 442, 166, 200, false},

	{1101, "STATIC", "Connection", ssLeft, 0, 250, 10, 300, 18, true},
	{1102, "STATIC", "Name", ssLeft, 0, 250, 40, 105, 18, false},
	{idName, "EDIT", "", wsTabStop | esAutoHScroll, wsExClientEdge, 360, 36, 320, 24, false},
	{1103, "STATIC", "Address", ssLeft, 0, 250, 72, 105, 18, false},
	{idHost, "EDIT", "", wsTabStop | esAutoHScroll, wsExClientEdge, 360, 68, 220, 24, false},
	{1104, "STATIC", "Port", ssLeft, 0, 590, 72, 30, 18, false},
	{idPort, "EDIT", "2068", wsTabStop | esAutoHScroll | esNumber, wsExClientEdge, 622, 68, 58, 24, false},
	{1105, "STATIC", "Username", ssLeft, 0, 250, 104, 105, 18, false},
	{idUser, "EDIT", "admin", wsTabStop | esAutoHScroll, wsExClientEdge, 360, 100, 320, 24, false},
	{1106, "STATIC", "Password", ssLeft, 0, 250, 136, 105, 18, false},
	{idPass, "EDIT", "", wsTabStop | esAutoHScroll | esPassword, wsExClientEdge, 360, 132, 320, 24, false},
	{idRemember, "BUTTON", "&Remember password (Windows Credential Manager)", wsTabStop | bsAutoCheckBox, 0, 360, 162, 320, 22, false},
	{1107, "STATIC", "IPMI login", ssLeft, 0, 250, 196, 105, 18, false},
	{idIPMIMode, "COMBOBOX", "", wsTabStop | cbsDropDownList | wsVScroll, 0, 360, 192, 320, 200, false},
	{1108, "STATIC", "IPMI username", ssLeft, 0, 250, 228, 105, 18, false},
	{idIPMIUser, "EDIT", "", wsTabStop | esAutoHScroll, wsExClientEdge, 360, 224, 320, 24, false},
	{1109, "STATIC", "IPMI password", ssLeft, 0, 250, 260, 105, 18, false},
	{idIPMIPass, "EDIT", "", wsTabStop | esAutoHScroll | esPassword, wsExClientEdge, 360, 256, 320, 24, false},
	{1111, "STATIC", "Media encryption", ssLeft, 0, 250, 292, 105, 18, false},
	{idVMCrypto, "COMBOBOX", "", wsTabStop | cbsDropDownList | wsVScroll, 0, 360, 288, 320, 200, false},
	{1110, "STATIC", "Certificate", ssLeft, 0, 250, 324, 105, 18, false},
	{idCertText, "STATIC", "", ssLeft | ssNoPrefix, 0, 360, 324, 248, 36, false},
	{idForget, "BUTTON", "&Forget", wsTabStop | bsPushButton, 0, 614, 320, 66, 26, false},
	{idConnect, "BUTTON", "&Connect", wsTabStop | bsDefPushButton, 0, 360, 370, 104, 30, false},
	{idSave, "BUTTON", "&Save", wsTabStop | bsPushButton, 0, 472, 370, 92, 30, false},
	{idDisconnect, "BUTTON", "D&isconnect", wsTabStop | bsPushButton, 0, 572, 370, 108, 30, false},
	{idStatus, "STATIC", "", ssLeft | ssNoPrefix, 0, 250, 410, 430, 56, false},
}

const managerClientW, managerClientH = 696, 478

var themeChoices = []struct{ value, label string }{
	{themeAuto, "Follow Windows setting"},
	{themeLight, "Light"},
	{themeDark, "Dark"},
}

var vmCryptoModes = []struct{ value, label string }{
	{"", "Normal (strongest the BMC offers)"},
	{"fast", "Fast (lighter cipher, login still encrypted)"},
	{"none", "None (fastest; login is NOT encrypted)"},
}

var ipmiModes = []struct{ value, label string }{
	{"same", "Same as console login"},
	{"separate", "Separate IPMI login"},
	{"off", "Off (console and virtual media only)"},
}

type nsession struct {
	name    string
	pid     int
	cmd     *exec.Cmd
	state   string // connecting | running
	logPath string
}

type nativeManager struct {
	l        *launcher // profile storage
	hwnd     uintptr
	ui       uiQueue
	dpi      int
	font     uintptr
	fontBold uintptr
	ctl      map[int]uintptr
	selID    string
	listIDs  []string
	sessions map[string]*nsession // UI thread only
	busy     bool

	themeMode string
	pal       *palette
	vmSel     int // current Media encryption choice, to undo a declined "None"
}

var (
	theManager    *nativeManager
	managerProcCb = syscall.NewCallback(managerWndProc)
	enumWindowsCb = syscall.NewCallback(enumWindowsProc)
	enumWantPID   uint32
	enumFoundHwnd uintptr
)

func runNativeManager() {
	dataDir := appDataDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0o700); err != nil {
		fatalDialog("Cannot create data folder %s: %v", dataDir, err)
	}
	// One manager at a time: a second launch brings the first to the front.
	if h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(u16(managerClass))), 0); h != 0 {
		procShowWindow.Call(h, swRestore)
		procSetForegroundWindow.Call(h)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fatalDialog("Cannot locate own executable: %v", err)
	}
	m := &nativeManager{
		l:        &launcher{dataDir: dataDir, sessions: map[string]*session{}, exe: exe},
		ctl:      map[int]uintptr{},
		sessions: map[string]*nsession{},
	}
	_ = m.l.loadProfiles()
	theManager = m

	runtime.LockOSThread()
	initNativeUI(dataDir)
	m.themeMode = loadThemeMode(dataDir)
	applyAppTheme(isDark(m.themeMode))
	registerClass(managerClass, managerProcCb, 16 /* COLOR_BTNFACE+1 */)

	style := uintptr(wsOverlapped | wsCaption | wsSysMenu | wsMinimizeBox | wsClipChildren)
	hwnd := createWindow(wsExControlParent, managerClass, "IPMI Console", style,
		int32(cwUseDefault), int32(cwUseDefault), managerClientW, managerClientH, 0, 0)
	if hwnd == 0 {
		fatalDialog("Could not create the main window.")
	}
	m.hwnd = hwnd
	m.ui.hwnd, m.ui.msg = hwnd, msgUICall
	m.dpi = windowDPI(hwnd)
	m.makeFonts()
	m.createControls()
	m.layout(true)

	for _, mode := range ipmiModes {
		sendMsg(m.ctl[idIPMIMode], cbAddString, 0, uintptr(unsafe.Pointer(u16(mode.label))))
	}
	for _, mode := range vmCryptoModes {
		sendMsg(m.ctl[idVMCrypto], cbAddString, 0, uintptr(unsafe.Pointer(u16(mode.label))))
	}
	sendMsg(m.ctl[idVMCrypto], cbSetCurSel, 0, 0)
	for i, t := range themeChoices {
		sendMsg(m.ctl[idThemeCombo], cbAddString, 0, uintptr(unsafe.Pointer(u16(t.label))))
		if t.value == m.themeMode {
			sendMsg(m.ctl[idThemeCombo], cbSetCurSel, uintptr(i), 0)
		}
	}
	m.applyTheme()
	m.refreshList()
	if len(m.l.profiles) > 0 {
		m.selectProfile(m.l.profiles[0].ID)
	} else {
		m.newProfile()
	}
	procShowWindow.Call(hwnd, swShowNormal)
	procUpdateWindow.Call(hwnd)
	messageLoop(hwnd)
}

func (m *nativeManager) makeFonts() {
	if m.font != 0 {
		procDeleteObject.Call(m.font)
		procDeleteObject.Call(m.fontBold)
	}
	m.font = newFont(9, m.dpi, fwNormal)
	m.fontBold = newFont(9, m.dpi, fwSemiBold)
}

// listItemHeight is the row height of the owner-drawn "Saved connections"
// list for the current DPI.
func (m *nativeManager) listItemHeight() int32 {
	if m == nil || m.dpi == 0 {
		return 20
	}
	return m.sc(20)
}

// drawListItem paints one row of the saved-connections list. The list is
// owner-drawn because the dark Explorer theme paints selected rows near-white
// while WM_CTLCOLORLISTBOX keeps the text light, which made the selection
// unreadable.
func (m *nativeManager) drawListItem(di *drawItemStruct) {
	r := di.RcItem
	dark := m.pal != nil && m.pal.dark
	selected := di.ItemState&odsSelected != 0
	var bgRGB, fg uintptr
	switch {
	case selected && dark:
		bgRGB, fg = rgb(0, 95, 184), rgb(255, 255, 255)
	case selected:
		bgRGB, _, _ = procGetSysColor.Call(colorHighlight)
		fg, _, _ = procGetSysColor.Call(colorHighlightText)
	case dark:
		bgRGB, fg = m.pal.panelRGB, m.pal.text
	default:
		bgRGB, _, _ = procGetSysColor.Call(colorWindow)
		fg, _, _ = procGetSysColor.Call(colorWindowText)
	}
	br, _, _ := procCreateSolidBrush.Call(bgRGB)
	procFillRect.Call(di.HDC, uintptr(unsafe.Pointer(&r)), br)
	procDeleteObject.Call(br)
	if int32(di.ItemID) < 0 { // empty list: only the background
		return
	}
	n, _, _ := procSendMessageW.Call(di.HwndItem, lbGetTextLen, uintptr(di.ItemID), 0)
	if int(int32(n)) <= 0 {
		return
	}
	buf := make([]uint16, n+1)
	procSendMessageW.Call(di.HwndItem, lbGetText, uintptr(di.ItemID), uintptr(unsafe.Pointer(&buf[0])))
	old, _, _ := procSelectObject.Call(di.HDC, m.font)
	procSetBkMode.Call(di.HDC, transparent)
	procSetTextColor.Call(di.HDC, fg)
	r.Left += m.sc(6)
	r.Right -= m.sc(4)
	procDrawTextW.Call(di.HDC, uintptr(unsafe.Pointer(&buf[0])), ^uintptr(0), uintptr(unsafe.Pointer(&r)),
		dtSingleLine|dtVCenter|dtNoPrefix|dtEndEllipsis)
	procSelectObject.Call(di.HDC, old)
}

func (m *nativeManager) sc(v int32) int32 { return v * int32(m.dpi) / 96 }

func (m *nativeManager) createControls() {
	for _, s := range managerLayout {
		h := createWindow(s.ex, s.class, s.text, wsChild|wsVisible|s.style, 0, 0, 10, 10, m.hwnd, uintptr(s.id))
		m.ctl[s.id] = h
	}
}

// layout positions every control for the current DPI and (optionally)
// resizes the window to fit.
func (m *nativeManager) layout(resizeWindow bool) {
	for _, s := range managerLayout {
		procSetWindowPos.Call(m.ctl[s.id], 0, uintptr(m.sc(s.x)), uintptr(m.sc(s.y)), uintptr(m.sc(s.w)), uintptr(m.sc(s.h)), swpNoZOrder|swpNoActivate)
		f := m.font
		if s.bold {
			f = m.fontBold
		}
		sendMsg(m.ctl[s.id], wmSetFont, f, 1)
	}
	sendMsg(m.ctl[idList], lbSetItemHeight, 0, uintptr(m.listItemHeight()))
	if resizeWindow {
		r := rect{0, 0, m.sc(managerClientW), m.sc(managerClientH)}
		procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), wsOverlapped|wsCaption|wsSysMenu|wsMinimizeBox, 0, wsExControlParent)
		wa := workArea()
		x := wa.Left + (wa.w()-r.w())/2
		y := wa.Top + (wa.h()-r.h())/3
		procSetWindowPos.Call(m.hwnd, 0, uintptr(x), uintptr(y), uintptr(r.w()), uintptr(r.h()), swpNoZOrder)
	}
}

func managerWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	m := theManager
	if m == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return r
	}
	if uint32(msg) == themeChangedMsg() && themeChangedMsg() != 0 {
		m.themeMode = loadThemeMode(m.l.dataDir)
		for i, t := range themeChoices {
			if t.value == m.themeMode {
				sendMsg(m.ctl[idThemeCombo], cbSetCurSel, uintptr(i), 0)
			}
		}
		m.applyTheme()
		return 0
	}
	switch uint32(msg) {
	case wmSettingChange:
		if m.themeMode == themeAuto && isColorSetChange(lParam) {
			m.applyTheme()
		}
	case wmCtlColorEdit, wmCtlColorListBox, wmCtlColorBtn, wmCtlColorStatic:
		if br := m.pal.ctlColor(uint32(msg), wParam); br != 0 {
			return br
		}
	case wmMeasureItem:
		if mi := ptrFromLParam[measureItemStruct](lParam); mi != nil && mi.CtlID == idList {
			mi.ItemHeight = uint32(m.listItemHeight())
			return 1
		}
	case wmDrawItem:
		if di := ptrFromLParam[drawItemStruct](lParam); di != nil && di.CtlID == idList {
			m.drawListItem(di)
			return 1
		}
	case wmEraseBkgnd:
		if m.pal != nil {
			r := clientRect(hwnd)
			procFillRect.Call(wParam, uintptr(unsafe.Pointer(&r)), m.pal.bg)
			return 1
		}
	case msgUICall:
		m.ui.drain()
		return 0
	case wmCommand:
		m.onCommand(int(loword(wParam)), int(hiword(wParam)))
		return 0
	case wmDpiChanged:
		m.dpi = int(hiword(wParam))
		m.makeFonts()
		m.layout(false)
		if r := ptrFromLParam[rect](lParam); r != nil {
			procSetWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.w()), uintptr(r.h()), swpNoZOrder|swpNoActivate)
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd) // open consoles keep running on their own
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func (m *nativeManager) onCommand(id, code int) {
	switch id {
	case idList:
		if code == lbnSelChange || code == lbnDblClk {
			i, _, _ := procSendMessageW.Call(m.ctl[idList], lbGetCurSel, 0, 0)
			if i != lbErr && int(i) < len(m.listIDs) {
				m.selectProfile(m.listIDs[i])
				if code == lbnDblClk {
					m.connect()
				}
			}
		}
	case idIPMIMode:
		if code == cbnSelChange {
			m.syncIPMIFields()
		}
	case idVMCrypto:
		if code == cbnSelChange {
			m.changeVMCrypto()
		}
	case idNew:
		m.newProfile()
	case idDelete:
		m.deleteProfile()
	case idSave:
		if code == bnClicked {
			if p, err := m.saveForm(); err != nil {
				m.status(err.Error())
			} else {
				m.status("Saved " + p.Name + ".")
			}
		}
	case idConnect:
		m.connect()
	case idDisconnect:
		m.disconnect()
	case idForget:
		m.forgetPin()
	case idLogs:
		shellOpen(filepath.Join(m.l.dataDir, "logs"))
	case idThemeCombo:
		if code == cbnSelChange {
			i, _, _ := procSendMessageW.Call(m.ctl[idThemeCombo], cbGetCurSel, 0, 0)
			if int(i) >= 0 && int(i) < len(themeChoices) {
				m.themeMode = themeChoices[i].value
				saveThemeMode(m.l.dataDir, m.themeMode) // broadcast reaches consoles too
				m.applyTheme()
			}
		}
	}
}

// applyTheme (re)applies light/dark to the window and every control.
func (m *nativeManager) applyTheme() {
	dark := isDark(m.themeMode)
	old := m.pal
	m.pal = newPalette(dark)
	applyAppTheme(dark)
	for _, s := range managerLayout {
		kind := ""
		switch {
		case s.class == "EDIT":
			kind = "edit"
		case s.class == "COMBOBOX":
			kind = "combo"
		case s.class == "BUTTON" && s.style&bsAutoCheckBox == bsAutoCheckBox:
			kind = "check"
		case s.class == "BUTTON" || s.class == "LISTBOX":
			kind = "explorer"
		default:
			continue
		}
		setControlTheme(m.ctl[s.id], dark, kind)
	}
	applyWindowTheme(m.hwnd, dark)
	old.free()
}

// ---- form ----

func (m *nativeManager) status(s string) { setText(m.ctl[idStatus], s) }

func (m *nativeManager) profileByID(id string) (profile, bool) {
	m.l.mu.Lock()
	defer m.l.mu.Unlock()
	if _, p := m.l.findLocked(id); p != nil {
		return *p, true
	}
	return profile{}, false
}

func (m *nativeManager) refreshList() {
	lb := m.ctl[idList]
	sendMsg(lb, lbResetContent, 0, 0)
	m.l.mu.Lock()
	ps := append([]profile(nil), m.l.profiles...)
	m.l.mu.Unlock()
	m.listIDs = m.listIDs[:0]
	sel := -1
	for i, p := range ps {
		label := p.Name
		if s := m.sessions[p.ID]; s != nil {
			if s.state == "running" {
				label += "   — connected"
			} else {
				label += "   — connecting…"
			}
		}
		sendMsg(lb, lbAddString, 0, uintptr(unsafe.Pointer(u16(label))))
		m.listIDs = append(m.listIDs, p.ID)
		if p.ID == m.selID {
			sel = i
		}
	}
	sendMsg(lb, lbSetCurSel, uintptr(sel), 0)
	m.syncButtons()
}

func (m *nativeManager) syncButtons() {
	s := m.sessions[m.selID]
	running := s != nil && s.state == "running"
	if running {
		setText(m.ctl[idConnect], "Show &console")
	} else {
		setText(m.ctl[idConnect], "&Connect")
	}
	enable := func(id int, on bool) {
		v := uintptr(0)
		if on {
			v = 1
		}
		procEnableWindow.Call(m.ctl[id], v)
	}
	enable(idConnect, !m.busy && (s == nil || running))
	enable(idSave, !m.busy)
	enable(idDisconnect, s != nil && !m.busy)
	enable(idDelete, m.selID != "" && !m.busy)
	p, ok := m.profileByID(m.selID)
	enable(idForget, ok && p.Pin != "" && s == nil)
}

func (m *nativeManager) syncIPMIFields() {
	i, _, _ := procSendMessageW.Call(m.ctl[idIPMIMode], cbGetCurSel, 0, 0)
	sep := int(i) == 1
	v := uintptr(0)
	if sep {
		v = 1
	}
	procEnableWindow.Call(m.ctl[idIPMIUser], v)
	procEnableWindow.Call(m.ctl[idIPMIPass], v)
}

func (m *nativeManager) setCue(id int, s string) {
	sendMsg(m.ctl[id], emSetCueBanner, 1, uintptr(unsafe.Pointer(u16(s))))
}

func (m *nativeManager) newProfile() {
	m.selID = ""
	setText(m.ctl[1101], "New connection")
	setText(m.ctl[idName], "")
	setText(m.ctl[idHost], "")
	setText(m.ctl[idPort], "2068")
	setText(m.ctl[idUser], "admin")
	setText(m.ctl[idPass], "")
	setText(m.ctl[idIPMIUser], "")
	setText(m.ctl[idIPMIPass], "")
	m.setCue(idPass, "")
	m.setCue(idIPMIPass, "")
	sendMsg(m.ctl[idRemember], bmSetCheck, 0, 0)
	sendMsg(m.ctl[idIPMIMode], cbSetCurSel, 0, 0)
	sendMsg(m.ctl[idVMCrypto], cbSetCurSel, 0, 0)
	m.vmSel = 0
	m.syncIPMIFields()
	m.showCert(profile{})
	m.refreshList()
	m.status("Enter the BMC's address and login, then Connect.")
	procSetFocus.Call(m.ctl[idHost])
}

func (m *nativeManager) selectProfile(id string) {
	p, ok := m.profileByID(id)
	if !ok {
		return
	}
	m.selID = id
	setText(m.ctl[1101], p.Name)
	setText(m.ctl[idName], p.Name)
	setText(m.ctl[idHost], p.Host)
	setText(m.ctl[idPort], strconv.Itoa(p.Port))
	setText(m.ctl[idUser], p.User)
	setText(m.ctl[idPass], "")
	setText(m.ctl[idIPMIUser], p.IPMIUser)
	setText(m.ctl[idIPMIPass], "")
	saved := credExists(credTarget(p.ID, "bmc"))
	if saved {
		m.setCue(idPass, "saved — leave blank to use it")
	} else {
		m.setCue(idPass, "")
	}
	if credExists(credTarget(p.ID, "ipmi")) {
		m.setCue(idIPMIPass, "saved — leave blank to use it")
	} else {
		m.setCue(idIPMIPass, "")
	}
	chk := uintptr(0)
	if saved {
		chk = 1
	}
	sendMsg(m.ctl[idRemember], bmSetCheck, chk, 0)
	for i, mode := range ipmiModes {
		if mode.value == p.IPMIMode {
			sendMsg(m.ctl[idIPMIMode], cbSetCurSel, uintptr(i), 0)
		}
	}
	m.vmSel = 0
	for i, mode := range vmCryptoModes {
		if mode.value == p.VMCrypto {
			m.vmSel = i
		}
	}
	sendMsg(m.ctl[idVMCrypto], cbSetCurSel, uintptr(m.vmSel), 0)
	m.syncIPMIFields()
	m.showCert(p)
	m.refreshList()
	if s := m.sessions[id]; s != nil && s.state == "running" {
		m.status("Connected. Use Show console to bring its window to the front.")
	} else {
		m.status("")
	}
}

func (m *nativeManager) showCert(p profile) {
	if p.Pin == "" {
		setText(m.ctl[idCertText], "Not trusted yet. You'll be asked to confirm it on the first connect.")
		return
	}
	fp := strings.ToUpper(p.Pin)
	short := fp[:2] + ":" + fp[2:4] + ":" + fp[4:6] + ":" + fp[6:8] + " … " + fp[56:58] + ":" + fp[58:60] + ":" + fp[60:62] + ":" + fp[62:64]
	setText(m.ctl[idCertText], "Trusted ✓  SHA-256 "+short)
}

// changeVMCrypto records a new Media encryption choice, confirming "None"
// first because it exposes the BMC login.
func (m *nativeManager) changeVMCrypto() {
	i, _, _ := procSendMessageW.Call(m.ctl[idVMCrypto], cbGetCurSel, 0, 0)
	n := int(i)
	if n < 0 || n >= len(vmCryptoModes) || n == m.vmSel {
		return
	}
	if vmCryptoModes[n].value == "none" && msgBox(m.hwnd,
		"With no encryption, mounted images AND this BMC's username and password cross the network unencrypted "+
			"every time you mount media, so anyone who can capture that traffic can read them.\n\n"+
			"Use this only on a network you trust. If the BMC refuses cleartext, IPMI Console uses normal encryption.\n\n"+
			"Turn off encryption for virtual media on this connection?",
		"IPMI Console", mbYesNo|mbIconWarning|mbDefButton2) != idYes {
		sendMsg(m.ctl[idVMCrypto], cbSetCurSel, uintptr(m.vmSel), 0)
		return
	}
	m.vmSel = n
	m.status("Media encryption takes effect the next time you connect to this BMC.")
}

// saveForm validates and stores the form, like the web manager's Save.
func (m *nativeManager) saveForm() (profile, error) {
	port, _ := strconv.Atoi(strings.TrimSpace(getText(m.ctl[idPort])))
	i, _, _ := procSendMessageW.Call(m.ctl[idIPMIMode], cbGetCurSel, 0, 0)
	mode := "same"
	if int(i) >= 0 && int(i) < len(ipmiModes) {
		mode = ipmiModes[i].value
	}
	p := profile{
		ID:       m.selID,
		Name:     getText(m.ctl[idName]),
		Host:     getText(m.ctl[idHost]),
		Port:     port,
		User:     getText(m.ctl[idUser]),
		IPMIMode: mode,
		IPMIUser: getText(m.ctl[idIPMIUser]),
		VMCrypto: vmCryptoModes[m.vmSel].value,
	}
	p.normalize()
	if p.Host == "" {
		procSetFocus.Call(m.ctl[idHost])
		return p, errors.New("Enter the BMC's IP address or hostname.")
	}
	if p.User == "" {
		procSetFocus.Call(m.ctl[idUser])
		return p, errors.New("Enter a username.")
	}
	m.l.mu.Lock()
	if p.ID == "" {
		p.ID = randomHex(8)
	} else if _, old := m.l.findLocked(p.ID); old != nil {
		if strings.EqualFold(old.Host, p.Host) && old.Port == p.Port {
			p.Pin, p.PinInfo = old.Pin, old.PinInfo
		}
	}
	if i, _ := m.l.findLocked(p.ID); i >= 0 {
		m.l.profiles[i] = p
	} else {
		m.l.profiles = append(m.l.profiles, p)
	}
	err := m.l.saveProfilesLocked()
	m.l.mu.Unlock()
	if err != nil {
		return p, fmt.Errorf("Could not save: %v", err)
	}
	pass, ipmiPass := getText(m.ctl[idPass]), getText(m.ctl[idIPMIPass])
	if r, _, _ := procSendMessageW.Call(m.ctl[idRemember], bmGetCheck, 0, 0); r == 1 {
		if pass != "" {
			if err := credWrite(credTarget(p.ID, "bmc"), p.User, pass); err != nil {
				return p, fmt.Errorf("Saved, but the password could not be stored: %v", err)
			}
		}
		if p.IPMIMode == "separate" && ipmiPass != "" {
			_ = credWrite(credTarget(p.ID, "ipmi"), p.IPMIUser, ipmiPass)
		} else if p.IPMIMode != "separate" {
			_ = credDelete(credTarget(p.ID, "ipmi"))
		}
	} else {
		_ = credDelete(credTarget(p.ID, "bmc"))
		_ = credDelete(credTarget(p.ID, "ipmi"))
	}
	m.selID = p.ID
	setText(m.ctl[1101], p.Name)
	m.showCert(p)
	m.refreshList()
	return p, nil
}

func (m *nativeManager) deleteProfile() {
	p, ok := m.profileByID(m.selID)
	if !ok {
		return
	}
	if msgBox(m.hwnd, "Delete the connection \""+p.Name+"\" and any saved password?", "IPMI Console", mbYesNo|mbIconQuestion|mbDefButton2) != idYes {
		return
	}
	m.killSession(p.ID)
	m.l.mu.Lock()
	if i, _ := m.l.findLocked(p.ID); i >= 0 {
		m.l.profiles = append(m.l.profiles[:i], m.l.profiles[i+1:]...)
	}
	_ = m.l.saveProfilesLocked()
	m.l.mu.Unlock()
	_ = credDelete(credTarget(p.ID, "bmc"))
	_ = credDelete(credTarget(p.ID, "ipmi"))
	if len(m.l.profiles) > 0 {
		m.selectProfile(m.l.profiles[0].ID)
	} else {
		m.newProfile()
	}
	m.status("Deleted " + p.Name + ".")
}

func (m *nativeManager) forgetPin() {
	p, ok := m.profileByID(m.selID)
	if !ok || p.Pin == "" {
		return
	}
	if msgBox(m.hwnd, "Forget the trusted certificate for "+p.Name+"? You'll be asked to confirm it again on the next connect.",
		"IPMI Console", mbYesNo|mbIconQuestion) != idYes {
		return
	}
	m.setPin(p.ID, "", "")
	p.Pin = ""
	m.showCert(p)
	m.syncButtons()
}

func (m *nativeManager) setPin(id, pin, info string) {
	m.l.mu.Lock()
	if _, p := m.l.findLocked(id); p != nil {
		p.Pin, p.PinInfo = pin, info
	}
	_ = m.l.saveProfilesLocked()
	m.l.mu.Unlock()
}

// ---- connecting ----

func (m *nativeManager) setBusy(b bool, msg string) {
	m.busy = b
	if msg != "" {
		m.status(msg)
	}
	m.syncButtons()
}

func (m *nativeManager) connect() {
	if s := m.sessions[m.selID]; s != nil {
		if s.state == "running" {
			m.showConsole(s)
		}
		return
	}
	if m.busy {
		return
	}
	typedPass, typedIPMI := getText(m.ctl[idPass]), getText(m.ctl[idIPMIPass])
	p, err := m.saveForm()
	if err != nil {
		m.status(err.Error())
		return
	}
	pass := typedPass
	if pass == "" {
		pass, _ = credRead(credTarget(p.ID, "bmc"))
	}
	if pass == "" {
		m.status("Enter the password for " + p.User + ".")
		procSetFocus.Call(m.ctl[idPass])
		return
	}
	ipmiUser, ipmiPass := "", ""
	switch p.IPMIMode {
	case "same":
		ipmiUser, ipmiPass = p.User, pass
	case "separate":
		ipmiUser, ipmiPass = p.IPMIUser, typedIPMI
		if ipmiPass == "" {
			ipmiPass, _ = credRead(credTarget(p.ID, "ipmi"))
		}
		if ipmiUser == "" || ipmiPass == "" {
			m.status("Enter the IPMI username and password, or set IPMI login to \"Same as console login\".")
			return
		}
	}
	if p.Pin == "" {
		m.trustThenConnect(p, pass, ipmiUser, ipmiPass, false)
		return
	}
	m.launch(p, pass, ipmiUser, ipmiPass)
}

// trustThenConnect reads the BMC's certificate, asks the user to confirm
// it, stores the pin and connects.
func (m *nativeManager) trustThenConnect(p profile, pass, ipmiUser, ipmiPass string, changed bool) {
	m.setBusy(true, "Reading "+p.Host+"'s certificate…")
	go func() {
		fp, info, err := fetchPin(p.Host, p.Port)
		m.ui.post(func() {
			m.setBusy(false, "")
			if err != nil {
				_, msg := classifyFailure(err.Error())
				m.status(fmt.Sprintf("Could not reach %s:%d.\n%s", p.Host, p.Port, firstLine(msg)))
				return
			}
			lead := p.Host + ":" + strconv.Itoa(p.Port) + " presented this certificate (SHA-256):"
			title := "First connection to " + p.Name
			icon := uintptr(mbIconQuestion)
			if changed {
				title = "The certificate for " + p.Name + " has changed"
				lead = "The BMC now presents a different certificate than the one you trusted. That's expected after a BMC firmware update, reset or replacement, and suspicious otherwise.\n\nNew certificate (SHA-256):"
				icon = mbIconWarning
			}
			text := lead + "\n\n" + formatFingerprint(fp) + "\n\n" + info +
				"\n\nThese BMCs use a self-signed certificate, so it can't be checked against a certificate authority. IPMI Console remembers this fingerprint and refuses to connect if it ever changes.\n\nTrust it and connect?"
			if msgBox(m.hwnd, text, title, mbYesNo|icon|mbDefButton2) != idYes {
				m.status("Not connected: the certificate was not trusted.")
				return
			}
			m.setPin(p.ID, fp, info)
			p.Pin, p.PinInfo = fp, info
			m.showCert(p)
			m.launch(p, pass, ipmiUser, ipmiPass)
		})
	}()
}

func firstLine(s string) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// launch starts a console process for p and waits (off the UI thread) for
// it to report that the BMC session is up.
func (m *nativeManager) launch(p profile, pass, ipmiUser, ipmiPass string) {
	logPath := filepath.Join(m.l.dataDir, "logs", safeName(p.Name)+".log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		m.status("Cannot write the log file: " + err.Error())
		return
	}
	fmt.Fprintf(logf, "=== %s  %s → %s:%d (user %s, ipmi %s) ===\n",
		time.Now().Format(time.RFC3339), p.Name, p.Host, p.Port, p.User, p.IPMIMode)
	pr, pw, err := os.Pipe()
	if err != nil {
		logf.Close()
		m.status(err.Error())
		return
	}
	cmd := exec.Command(m.l.exe,
		"--host", p.Host,
		"--port", strconv.Itoa(p.Port),
		"--res", "1024x768", // what the Avocent client always requests; the real size comes from the BMC
		"--ipmi-user="+ipmiUser, // explicit empty disables IPMI
	)
	cmd.Env = append(filteredEnv(),
		"BMC_HOST="+p.Host, "BMC_USER="+p.User, "BMC_PASS="+pass, "BMC_PIN="+p.Pin,
		"BMC_VM_CRYPTO="+p.VMCrypto,
		"BMC_IPMI_USER="+ipmiUser, "BMC_IPMI_PASS="+ipmiPass,
		"BEEFKVM_UI=native", "BEEFKVM_TITLE="+p.Name,
		"BEEFKVM_DATADIR="+m.l.dataDir, "BEEFKVM_LOGPATH="+logPath,
	)
	cmd.Stdout = pw
	cmd.Stderr = logf
	// No console window for the debug (console-subsystem) build's children.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	// Let the console's window come to the front when it opens.
	procAllowSetForegroundWindow.Call(0xFFFFFFFF)
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		logf.Close()
		m.status("Could not start the console: " + err.Error())
		return
	}
	pw.Close() // the child holds the write end now
	s := &nsession{name: p.Name, pid: cmd.Process.Pid, cmd: cmd, state: "connecting", logPath: logPath}
	m.sessions[p.ID] = s
	m.setBusy(true, "Connecting to "+p.Name+" ("+p.Host+")…")
	m.refreshList()

	ready := make(chan struct{})
	exited := make(chan error, 1)
	go func() { // stdout: wait for the ready line, then drain to EOF
		sc := bufio.NewScanner(pr)
		signalled := false
		for sc.Scan() {
			if !signalled && strings.TrimSpace(sc.Text()) == nativeReadyLine {
				signalled = true
				close(ready)
			}
		}
		pr.Close()
	}()
	go func() {
		exited <- cmd.Wait()
		logf.Close()
	}()
	go func() {
		select {
		case <-ready:
			m.ui.post(func() {
				s.state = "running"
				m.setBusy(false, p.Name+" is connected. Its console window is open.")
				m.refreshList()
			})
			err := <-exited
			m.ui.post(func() {
				if m.sessions[p.ID] == s {
					delete(m.sessions, p.ID)
				}
				if m.selID == p.ID && !m.busy {
					m.status(p.Name + "'s console was closed.")
				}
				_ = err
				m.refreshList()
			})
		case err := <-exited:
			kind, msg := classifyFailure(lastFatal(logPath, err))
			m.ui.post(func() {
				if m.sessions[p.ID] == s {
					delete(m.sessions, p.ID)
				}
				m.setBusy(false, "")
				m.refreshList()
				m.connectFailed(p, pass, ipmiUser, ipmiPass, kind, msg)
			})
		case <-time.After(60 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
			m.ui.post(func() {
				delete(m.sessions, p.ID)
				m.setBusy(false, "Timed out after 60 s waiting for "+p.Host+" to accept the console session.")
				m.refreshList()
			})
		}
	}()
}

func (m *nativeManager) connectFailed(p profile, pass, ipmiUser, ipmiPass, kind, msg string) {
	switch kind {
	case "pin":
		if msgBox(m.hwnd, msg+"\n\nCheck the BMC's certificate again?", "Certificate changed — "+p.Name,
			mbYesNo|mbIconWarning|mbDefButton2) == idYes {
			m.trustThenConnect(p, pass, ipmiUser, ipmiPass, true)
			return
		}
		m.status("Not connected: certificate mismatch.")
	case "auth":
		m.status("The BMC rejected the login. Check the username and password.")
		procSetFocus.Call(m.ctl[idPass])
	default:
		m.status(firstLine(msg) + "\n(Open logs folder for details.)")
		if len(msg) > 0 {
			msgBox(m.hwnd, msg, "Could not connect to "+p.Name, mbOK|mbIconError)
		}
	}
}

func (m *nativeManager) disconnect() {
	s := m.sessions[m.selID]
	if s == nil {
		return
	}
	if msgBox(m.hwnd, "Disconnect "+s.name+"? Its console window closes, and any mounted virtual disk is removed from the server.",
		"IPMI Console", mbYesNo|mbIconQuestion|mbDefButton2) != idYes {
		return
	}
	m.killSession(m.selID)
	m.status("Disconnected " + s.name + ".")
	m.refreshList()
}

// killSession ends a console: ask its window to close (it then releases any
// mounted image, so the BMC doesn't keep the drive attached), and kill the
// process only if it hasn't exited after a few seconds.
func (m *nativeManager) killSession(id string) {
	s := m.sessions[id]
	if s == nil {
		return
	}
	delete(m.sessions, id)
	enumWantPID, enumFoundHwnd = uint32(s.pid), 0
	procEnumWindows.Call(enumWindowsCb, 0)
	if h := enumFoundHwnd; h != 0 && s.state == "running" {
		postMsg(h, quitConsoleMsg(), 0, 0)
		proc := s.cmd.Process
		go func() {
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				if !processAlive(proc.Pid) {
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
			_ = proc.Kill()
		}()
		return
	}
	_ = s.cmd.Process.Kill()
}

var (
	procOpenProcess        = modKernel32.NewProc("OpenProcess")
	procGetExitCodeProcess = modKernel32.NewProc("GetExitCodeProcess")
	procCloseHandle        = modKernel32.NewProc("CloseHandle")
)

// processAlive reports whether pid is still running (STILL_ACTIVE = 259).
func processAlive(pid int) bool {
	h, _, _ := procOpenProcess.Call(0x1000 /* PROCESS_QUERY_LIMITED_INFORMATION */, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	var code uint32
	if r, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&code))); r == 0 {
		return false
	}
	return code == 259
}

// showConsole brings a running console's window to the front.
func (m *nativeManager) showConsole(s *nsession) {
	enumWantPID, enumFoundHwnd = uint32(s.pid), 0
	procEnumWindows.Call(enumWindowsCb, 0)
	if h := enumFoundHwnd; h != 0 {
		if r, _, _ := procIsIconic.Call(h); r != 0 {
			procShowWindow.Call(h, swRestore)
		}
		procSetForegroundWindow.Call(h)
	}
}

func enumWindowsProc(hwnd, _ uintptr) uintptr {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == enumWantPID {
		if v, _, _ := procIsWindowVisible.Call(hwnd); v != 0 {
			enumFoundHwnd = hwnd
			return 0 // stop
		}
	}
	return 1
}
