//go:build windows

package main

// Light / dark theme for the native windows.
//
// "auto" (the default) follows Windows' "Choose your app mode" setting
// (HKCU\...\Themes\Personalize\AppsUseLightTheme) and switches live when it
// changes. Dark mode uses the same mechanisms Windows' own apps and
// Notepad++ do: a dark DWM title bar, uxtheme's app-wide dark menus, the
// DarkMode_Explorer / DarkMode_CFD control themes, WM_CTLCOLOR* colours, and
// owner-drawing of the classic menu bar (WM_UAHDRAWMENU*), which Windows
// otherwise always paints light.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modDwmapi  = syscall.NewLazyDLL("dwmapi.dll")
	modUxtheme = syscall.NewLazyDLL("uxtheme.dll")

	procDwmSetWindowAttribute = modDwmapi.NewProc("DwmSetWindowAttribute")
	procSetWindowTheme        = modUxtheme.NewProc("SetWindowTheme")
	procRegGetValueW          = modAdvapi32.NewProc("RegGetValueW")
	procRegisterWindowMessage = modUser32.NewProc("RegisterWindowMessageW")
	procGetMenuBarInfo        = modUser32.NewProc("GetMenuBarInfo")
	procGetMenuItemInfoW      = modUser32.NewProc("GetMenuItemInfoW")
	procGetWindowRect         = modUser32.NewProc("GetWindowRect")
	procGetWindowDC           = modUser32.NewProc("GetWindowDC")
	procReleaseDC             = modUser32.NewProc("ReleaseDC")
	procMapWindowPoints       = modUser32.NewProc("MapWindowPoints")
	procRedrawWindow          = modUser32.NewProc("RedrawWindow")
	procGetSysColorBrush      = modUser32.NewProc("GetSysColorBrush")
	procSetBkColor            = modGdi32.NewProc("SetBkColor")
	procLoadLibraryW          = modKernel32.NewProc("LoadLibraryW")
	procGetProcAddress        = modKernel32.NewProc("GetProcAddress")
)

const (
	wmSettingChange    = 0x001A
	wmNcPaint          = 0x0085
	wmNcActivate       = 0x0086
	wmUAHDrawMenu      = 0x0091
	wmUAHDrawMenuItem  = 0x0092
	wmCtlColorEdit     = 0x0133
	wmCtlColorListBox  = 0x0134
	wmCtlColorBtn      = 0x0135
	wmCtlColorStatic   = 0x0138
	hwndBroadcast      = 0xFFFF
	swpFrameChanged    = 0x0020
	swpNoMove          = 0x0002
	swpNoSize          = 0x0001
	rdwInvalidate      = 0x0001
	rdwErase           = 0x0004
	rdwAllChildren     = 0x0080
	rdwFrame           = 0x0400
	objidMenu          = 0xFFFFFFFD
	miimString         = 0x00000040
	odsSelected        = 0x0001
	odsGrayed          = 0x0002
	odsDisabled        = 0x0004
	odsHotlight        = 0x0040
	odsInactive        = 0x0080
	odsNoAccel         = 0x0100
	dtCenter           = 0x0001
	dtHidePrefix       = 0x00100000
	colorBtnFace       = 15
	colorWindow        = 5
	colorWindowText    = 8
	colorHighlight     = 13
	colorHighlightText = 14
	wmMeasureItem      = 0x002C
	wmDrawItem         = 0x002B
	hkeyCurrentUser    = 0x80000001
	rrfRtRegDword      = 0x00000010
	dwmaUseDarkMode    = 20
	dwmaUseDarkModeOld = 19
)

// Theme modes stored in app-settings.json.
const (
	themeAuto  = "auto"
	themeLight = "light"
	themeDark  = "dark"
)

type appSettings struct {
	Theme string `json:"theme"`
}

func appSettingsPath(dataDir string) string { return filepath.Join(dataDir, "app-settings.json") }

func loadThemeMode(dataDir string) string {
	var s appSettings
	if b, err := os.ReadFile(appSettingsPath(dataDir)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	switch s.Theme {
	case themeLight, themeDark:
		return s.Theme
	}
	return themeAuto
}

func saveThemeMode(dataDir, mode string) {
	b, _ := json.MarshalIndent(appSettings{Theme: mode}, "", "  ")
	tmp := appSettingsPath(dataDir) + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, appSettingsPath(dataDir))
	}
	// Tell every open IPMI Console window (manager and consoles).
	postMsg(hwndBroadcast, themeChangedMsg(), 0, 0)
}

var themeMsgID, quitMsgID uint32

// quitConsoleMsg asks a console window to close without prompting (the
// manager's Disconnect), so it can release mounted media before exiting.
func quitConsoleMsg() uint32 {
	if quitMsgID == 0 {
		r, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(u16("IPMIConsole.Quit"))))
		quitMsgID = uint32(r)
	}
	return quitMsgID
}

// themeChangedMsg is a registered message broadcast when the setting changes.
func themeChangedMsg() uint32 {
	if themeMsgID == 0 {
		r, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(u16("IPMIConsole.ThemeChanged"))))
		themeMsgID = uint32(r)
	}
	return themeMsgID
}

// systemPrefersDark reads Windows' app mode (Settings → Personalization →
// Colors → "Choose your app mode").
func systemPrefersDark() bool {
	var v, size uint32 = 1, 4
	r, _, _ := procRegGetValueW.Call(hkeyCurrentUser,
		uintptr(unsafe.Pointer(u16(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`))),
		uintptr(unsafe.Pointer(u16("AppsUseLightTheme"))), rrfRtRegDword, 0,
		uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&size)))
	return r == 0 && v == 0
}

func isDark(mode string) bool {
	switch mode {
	case themeDark:
		return true
	case themeLight:
		return false
	}
	return systemPrefersDark()
}

// isColorSetChange reports whether a WM_SETTINGCHANGE is the app-mode switch.
func isColorSetChange(lParam uintptr) bool {
	if lParam == 0 {
		return false
	}
	var buf []uint16
	for i := uintptr(0); i < 64; i++ { // read only up to the terminating NUL
		c := *ptrFromLParam[uint16](lParam + i*2)
		if c == 0 {
			break
		}
		buf = append(buf, c)
	}
	return strings.EqualFold(syscall.UTF16ToString(buf), "ImmersiveColorSet")
}

// ---- colours ----

type palette struct {
	dark                          bool
	bg, panel, menu, hot, line    uintptr // brushes
	bgRGB, panelRGB, text, dimmed uintptr // COLORREFs
}

func newPalette(dark bool) *palette {
	p := &palette{dark: dark}
	if dark {
		p.bgRGB, p.panelRGB = rgb(32, 32, 32), rgb(43, 43, 43)
		p.text, p.dimmed = rgb(230, 230, 230), rgb(140, 140, 140)
		p.bg, _, _ = procCreateSolidBrush.Call(p.bgRGB)
		p.panel, _, _ = procCreateSolidBrush.Call(p.panelRGB)
		p.menu, _, _ = procCreateSolidBrush.Call(rgb(43, 43, 43))
		p.hot, _, _ = procCreateSolidBrush.Call(rgb(65, 65, 65))
		p.line = p.menu
	} else {
		p.bg, _, _ = procGetSysColorBrush.Call(colorBtnFace)
		p.text, p.dimmed = rgb(0, 0, 0), rgb(110, 110, 110)
	}
	return p
}

func (p *palette) free() {
	if p != nil && p.dark {
		for _, b := range []uintptr{p.bg, p.panel, p.menu, p.hot} {
			procDeleteObject.Call(b)
		}
	}
}

// ---- process / window level switches ----

var (
	uxOrdinalsOnce                                                                  bool
	uxSetPreferredAppMode, uxAllowDarkForWindow, uxFlushMenuThemes, uxRefreshPolicy uintptr
)

func loadUxOrdinals() {
	if uxOrdinalsOnce {
		return
	}
	uxOrdinalsOnce = true
	h, _, _ := procLoadLibraryW.Call(uintptr(unsafe.Pointer(u16("uxtheme.dll"))))
	if h == 0 {
		return
	}
	get := func(ord uintptr) uintptr { a, _, _ := procGetProcAddress.Call(h, ord); return a }
	uxRefreshPolicy = get(104)       // RefreshImmersiveColorPolicyState
	uxAllowDarkForWindow = get(133)  // AllowDarkModeForWindow
	uxSetPreferredAppMode = get(135) // SetPreferredAppMode (Windows 10 1903+)
	uxFlushMenuThemes = get(136)     // FlushMenuThemes
}

// applyAppTheme switches popup menus and other uxtheme-drawn parts.
func applyAppTheme(dark bool) {
	loadUxOrdinals()
	if uxSetPreferredAppMode != 0 {
		mode := uintptr(3) // ForceLight
		if dark {
			mode = 2 // ForceDark
		}
		syscall.SyscallN(uxSetPreferredAppMode, mode)
	}
	if uxRefreshPolicy != 0 {
		syscall.SyscallN(uxRefreshPolicy)
	}
	if uxFlushMenuThemes != 0 {
		syscall.SyscallN(uxFlushMenuThemes)
	}
}

// applyWindowTheme sets the title bar colour and repaints the frame.
func applyWindowTheme(hwnd uintptr, dark bool) {
	loadUxOrdinals()
	v := uint32(0)
	if dark {
		v = 1
	}
	if uxAllowDarkForWindow != 0 {
		syscall.SyscallN(uxAllowDarkForWindow, hwnd, uintptr(v))
	}
	if procDwmSetWindowAttribute.Find() == nil {
		if r, _, _ := procDwmSetWindowAttribute.Call(hwnd, dwmaUseDarkMode, uintptr(unsafe.Pointer(&v)), 4); r != 0 {
			procDwmSetWindowAttribute.Call(hwnd, dwmaUseDarkModeOld, uintptr(unsafe.Pointer(&v)), 4)
		}
	}
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpFrameChanged|swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate)
	procDrawMenuBar.Call(hwnd)
	procRedrawWindow.Call(hwnd, 0, 0, rdwInvalidate|rdwErase|rdwFrame|rdwAllChildren)
}

// setControlTheme gives a child control the dark or default visual style.
// kind: "edit" and "combo" use DarkMode_CFD (dark field + border),
// "check" drops visual styles in dark mode so its label honours
// WM_CTLCOLORSTATIC, everything else uses DarkMode_Explorer.
func setControlTheme(hwnd uintptr, dark bool, kind string) {
	if procSetWindowTheme.Find() != nil {
		return
	}
	loadUxOrdinals()
	if uxAllowDarkForWindow != 0 {
		v := uintptr(0)
		if dark {
			v = 1
		}
		syscall.SyscallN(uxAllowDarkForWindow, hwnd, v)
	}
	if !dark {
		procSetWindowTheme.Call(hwnd, 0, 0)
		return
	}
	switch kind {
	case "edit", "combo":
		procSetWindowTheme.Call(hwnd, uintptr(unsafe.Pointer(u16("DarkMode_CFD"))), 0)
	case "check":
		empty := u16("")
		procSetWindowTheme.Call(hwnd, uintptr(unsafe.Pointer(empty)), uintptr(unsafe.Pointer(empty)))
	default:
		procSetWindowTheme.Call(hwnd, uintptr(unsafe.Pointer(u16("DarkMode_Explorer"))), 0)
	}
}

// ctlColor answers WM_CTLCOLOR* in dark mode (0 = let Windows decide).
func (p *palette) ctlColor(msg uint32, hdc uintptr) uintptr {
	if p == nil || !p.dark {
		return 0
	}
	procSetTextColor.Call(hdc, p.text)
	switch msg {
	case wmCtlColorEdit, wmCtlColorListBox:
		procSetBkColor.Call(hdc, p.panelRGB)
		return p.panel
	}
	procSetBkColor.Call(hdc, p.bgRGB)
	return p.bg
}

// ---- dark menu bar (owner-drawn via the undocumented UAH messages) ----

type uahMenu struct {
	HMenu   uintptr
	Hdc     uintptr
	DwFlags uint32
}

type drawItemStruct struct {
	CtlType    uint32
	CtlID      uint32
	ItemID     uint32
	ItemAction uint32
	ItemState  uint32
	HwndItem   uintptr
	HDC        uintptr
	RcItem     rect
	ItemData   uintptr
}

type measureItemStruct struct {
	CtlType    uint32
	CtlID      uint32
	ItemID     uint32
	ItemWidth  uint32
	ItemHeight uint32
	ItemData   uintptr
}

type uahMenuItem struct {
	IPosition int32
	Umim      [8]uint32 // UAHMENUITEMMETRICS (32 bytes)
	Umpm      [5]uint32 // UAHMENUPOPUPMETRICS (20 bytes)
}

type uahDrawMenuItem struct {
	Dis drawItemStruct
	Um  uahMenu
	Umi uahMenuItem
}

type menuBarInfo struct {
	CbSize   uint32
	RcBar    rect
	HMenu    uintptr
	HwndMenu uintptr
	Flags    uint32
}

type menuItemInfoW struct {
	CbSize        uint32
	FMask         uint32
	FType         uint32
	FState        uint32
	WID           uint32
	HSubMenu      uintptr
	HbmpChecked   uintptr
	HbmpUnchecked uintptr
	DwItemData    uintptr
	DwTypeData    *uint16
	Cch           uint32
	HbmpItem      uintptr
}

// menuBarMessage paints the menu bar dark. Returns handled=false in light
// mode or for other messages.
func (p *palette) menuBarMessage(hwnd uintptr, msg uint32, wParam, lParam uintptr) (uintptr, bool) {
	if p == nil || !p.dark {
		return 0, false
	}
	switch msg {
	case wmUAHDrawMenu:
		um := ptrFromLParam[uahMenu](lParam)
		mbi := menuBarInfo{}
		mbi.CbSize = uint32(unsafe.Sizeof(mbi))
		procGetMenuBarInfo.Call(hwnd, objidMenu, 0, uintptr(unsafe.Pointer(&mbi)))
		var wr rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		r := mbi.RcBar
		r.Left -= wr.Left
		r.Right -= wr.Left
		r.Top -= wr.Top
		r.Bottom -= wr.Top
		procFillRect.Call(um.Hdc, uintptr(unsafe.Pointer(&r)), p.menu)
		return 1, true
	case wmUAHDrawMenuItem:
		di := ptrFromLParam[uahDrawMenuItem](lParam)
		var buf [256]uint16
		mii := menuItemInfoW{FMask: miimString, DwTypeData: &buf[0], Cch: uint32(len(buf) - 1)}
		mii.CbSize = uint32(unsafe.Sizeof(mii))
		procGetMenuItemInfoW.Call(di.Um.HMenu, uintptr(di.Umi.IPosition), 1, uintptr(unsafe.Pointer(&mii)))
		bg, fg := p.menu, p.text
		st := di.Dis.ItemState
		if st&(odsHotlight|odsSelected) != 0 {
			bg = p.hot
		}
		if st&(odsInactive|odsDisabled|odsGrayed) != 0 {
			fg = p.dimmed
		}
		flags := uintptr(dtCenter | dtSingleLine | dtVCenter)
		if st&odsNoAccel != 0 {
			flags |= dtHidePrefix
		}
		r := di.Dis.RcItem
		procFillRect.Call(di.Um.Hdc, uintptr(unsafe.Pointer(&r)), bg)
		procSetBkMode.Call(di.Um.Hdc, transparent)
		procSetTextColor.Call(di.Um.Hdc, fg)
		procDrawTextW.Call(di.Um.Hdc, uintptr(unsafe.Pointer(&buf[0])), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
		return 1, true
	case wmNcPaint, wmNcActivate:
		// Let Windows draw the frame, then cover the 1-px light line it
		// leaves between the menu bar and the client area.
		res, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		cr := clientRect(hwnd)
		procMapWindowPoints.Call(hwnd, 0, uintptr(unsafe.Pointer(&cr)), 2)
		var wr rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		line := rect{cr.Left - wr.Left, cr.Top - wr.Top - 1, cr.Right - wr.Left, cr.Top - wr.Top}
		hdc, _, _ := procGetWindowDC.Call(hwnd)
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), p.line)
		procReleaseDC.Call(hwnd, hdc)
		return res, true
	}
	return 0, false
}
