//go:build windows

package main

// Minimal Win32 bindings for the native UI, using only the standard library's
// syscall package (no cgo, no third-party GUI toolkit, no browser engine).

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modGdi32    = syscall.NewLazyDLL("gdi32.dll")
	modComctl32 = syscall.NewLazyDLL("comctl32.dll")
	modShell32  = syscall.NewLazyDLL("shell32.dll")

	procRegisterClassExW              = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW               = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW                = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow                 = modUser32.NewProc("DestroyWindow")
	procShowWindow                    = modUser32.NewProc("ShowWindow")
	procUpdateWindow                  = modUser32.NewProc("UpdateWindow")
	procGetMessageW                   = modUser32.NewProc("GetMessageW")
	procTranslateMessage              = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW              = modUser32.NewProc("DispatchMessageW")
	procIsDialogMessageW              = modUser32.NewProc("IsDialogMessageW")
	procPostQuitMessage               = modUser32.NewProc("PostQuitMessage")
	procPostMessageW                  = modUser32.NewProc("PostMessageW")
	procSendMessageW                  = modUser32.NewProc("SendMessageW")
	procLoadCursorW                   = modUser32.NewProc("LoadCursorW")
	procLoadIconW                     = modUser32.NewProc("LoadIconW")
	procLoadImageW                    = modUser32.NewProc("LoadImageW")
	procGetSystemMetrics              = modUser32.NewProc("GetSystemMetrics")
	procGetSysColor                   = modUser32.NewProc("GetSysColor")
	procBeginPaint                    = modUser32.NewProc("BeginPaint")
	procEndPaint                      = modUser32.NewProc("EndPaint")
	procInvalidateRect                = modUser32.NewProc("InvalidateRect")
	procGetClientRect                 = modUser32.NewProc("GetClientRect")
	procSetTimer                      = modUser32.NewProc("SetTimer")
	procKillTimer                     = modUser32.NewProc("KillTimer")
	procSetWindowTextW                = modUser32.NewProc("SetWindowTextW")
	procGetWindowTextW                = modUser32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW          = modUser32.NewProc("GetWindowTextLengthW")
	procCreateMenu                    = modUser32.NewProc("CreateMenu")
	procCreatePopupMenu               = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = modUser32.NewProc("AppendMenuW")
	procDeleteMenu                    = modUser32.NewProc("DeleteMenu")
	procGetMenuItemCount              = modUser32.NewProc("GetMenuItemCount")
	procSetMenu                       = modUser32.NewProc("SetMenu")
	procCheckMenuItem                 = modUser32.NewProc("CheckMenuItem")
	procEnableMenuItem                = modUser32.NewProc("EnableMenuItem")
	procDrawMenuBar                   = modUser32.NewProc("DrawMenuBar")
	procSetCapture                    = modUser32.NewProc("SetCapture")
	procReleaseCapture                = modUser32.NewProc("ReleaseCapture")
	procSetWindowsHookExW             = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx           = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx                = modUser32.NewProc("CallNextHookEx")
	procSetForegroundWindow           = modUser32.NewProc("SetForegroundWindow")
	procAllowSetForegroundWindow      = modUser32.NewProc("AllowSetForegroundWindow")
	procEnableWindow                  = modUser32.NewProc("EnableWindow")
	procSetFocus                      = modUser32.NewProc("SetFocus")
	procGetDpiForWindow               = modUser32.NewProc("GetDpiForWindow")
	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = modUser32.NewProc("SetProcessDPIAware")
	procFillRect                      = modUser32.NewProc("FillRect")
	procDrawTextW                     = modUser32.NewProc("DrawTextW")
	procSystemParametersInfoW         = modUser32.NewProc("SystemParametersInfoW")
	procAdjustWindowRectEx            = modUser32.NewProc("AdjustWindowRectEx")
	procSetWindowPos                  = modUser32.NewProc("SetWindowPos")
	procEnumWindows                   = modUser32.NewProc("EnumWindows")
	procGetWindowThreadProcessId      = modUser32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible               = modUser32.NewProc("IsWindowVisible")
	procIsIconic                      = modUser32.NewProc("IsIconic")
	procFindWindowW                   = modUser32.NewProc("FindWindowW")
	procOpenClipboard                 = modUser32.NewProc("OpenClipboard")
	procCloseClipboard                = modUser32.NewProc("CloseClipboard")
	procGetClipboardData              = modUser32.NewProc("GetClipboardData")
	procGetKeyState                   = modUser32.NewProc("GetKeyState")
	procScreenToClient                = modUser32.NewProc("ScreenToClient")

	procStretchDIBits     = modGdi32.NewProc("StretchDIBits")
	procSetStretchBltMode = modGdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgEx     = modGdi32.NewProc("SetBrushOrgEx")
	procCreateSolidBrush  = modGdi32.NewProc("CreateSolidBrush")
	procDeleteObject      = modGdi32.NewProc("DeleteObject")
	procCreateFontW       = modGdi32.NewProc("CreateFontW")
	procSelectObject      = modGdi32.NewProc("SelectObject")
	procSetBkMode         = modGdi32.NewProc("SetBkMode")
	procSetTextColor      = modGdi32.NewProc("SetTextColor")

	procGetModuleHandleW = modKernel32.NewProc("GetModuleHandleW")
	procGlobalLock       = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock     = modKernel32.NewProc("GlobalUnlock")
	procCreateActCtxW    = modKernel32.NewProc("CreateActCtxW")
	procActivateActCtx   = modKernel32.NewProc("ActivateActCtx")

	procInitCommonControlsEx = modComctl32.NewProc("InitCommonControlsEx")
	procShellExecuteW        = modShell32.NewProc("ShellExecuteW")
)

// Window messages and constants used by the native UI.
const (
	wmCreate        = 0x0001
	wmDestroy       = 0x0002
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmSetFocus      = 0x0007
	wmKillFocus     = 0x0008
	wmPaint         = 0x000F
	wmClose         = 0x0010
	wmEraseBkgnd    = 0x0014
	wmSetFont       = 0x0030
	wmGetMinMaxInfo = 0x0024
	wmKeyDown       = 0x0100
	wmKeyUp         = 0x0101
	wmChar          = 0x0102
	wmSysKeyDown    = 0x0104
	wmSysKeyUp      = 0x0105
	wmSysChar       = 0x0106
	wmCommand       = 0x0111
	wmTimer         = 0x0113
	wmInitMenuPopup = 0x0117
	wmMouseMove     = 0x0200
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmRButtonDown   = 0x0204
	wmRButtonUp     = 0x0205
	wmMButtonDown   = 0x0207
	wmMButtonUp     = 0x0208
	wmMouseWheel    = 0x020A
	wmDpiChanged    = 0x02E0
	wmApp           = 0x8000

	wsOverlapped       = 0x00000000
	wsCaption          = 0x00C00000
	wsSysMenu          = 0x00080000
	wsThickFrame       = 0x00040000
	wsMinimizeBox      = 0x00020000
	wsMaximizeBox      = 0x00010000
	wsOverlappedWindow = wsOverlapped | wsCaption | wsSysMenu | wsThickFrame | wsMinimizeBox | wsMaximizeBox
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	wsGroup            = 0x00020000
	wsVScroll          = 0x00200000
	wsBorder           = 0x00800000
	wsClipChildren     = 0x02000000
	wsExClientEdge     = 0x00000200
	wsExControlParent  = 0x00010000

	csHRedraw = 0x0002
	csVRedraw = 0x0001

	swShow        = 5
	swShowNormal  = 1
	swRestore     = 9
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	cwUseDefault int32 = -0x80000000

	idcArrow       = 32512
	idiApplication = 32512
	appIconID      = 1 // RT_GROUP_ICON resource ID in rsrc_windows_*.syso
	imageIcon      = 1
	smCxIcon       = 11
	smCyIcon       = 12
	smCxSmIcon     = 49
	smCySmIcon     = 50

	mfString    = 0x0000
	mfPopup     = 0x0010
	mfSeparator = 0x0800
	mfChecked   = 0x0008
	mfUnchecked = 0x0000
	mfEnabled   = 0x0000
	mfGrayed    = 0x0001
	mfByCommand = 0x0000
	mfByPos     = 0x0400

	mbOK           = 0x0000
	mbYesNo        = 0x0004
	mbIconError    = 0x0010
	mbIconWarning  = 0x0030
	mbIconInfo     = 0x0040
	mbIconQuestion = 0x0020
	mbDefButton2   = 0x0100
	idYes          = 6

	whKeyboardLL  = 13
	llkhfExtended = 0x01
	llkhfAltDown  = 0x20
	llkhfUp       = 0x80

	mkLButton = 0x0001
	mkRButton = 0x0002
	mkMButton = 0x0010

	vkTab      = 0x09
	vkShift    = 0x10
	vkControl  = 0x11
	vkMenu     = 0x12
	vkPause    = 0x13
	vkEscape   = 0x1B
	vkSpace    = 0x20
	vkSnapshot = 0x2C
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkApps     = 0x5D
	vkF4       = 0x73
	vkNumLock  = 0x90

	halftone     = 4
	colorOnColor = 3
	biRGB        = 0
	dibRGBColors = 0
	srcCopy      = 0x00CC0020

	transparent   = 1
	dtLeft        = 0x0000
	dtVCenter     = 0x0004
	dtSingleLine  = 0x0020
	dtEndEllipsis = 0x8000
	dtNoPrefix    = 0x0800
	dtWordBreak   = 0x0010

	cfUnicodeText  = 13
	spiGetWorkArea = 0x0030

	bsPushButton        = 0x0000
	bsDefPushButton     = 0x0001
	bsAutoCheckBox      = 0x0003
	esAutoHScroll       = 0x0080
	esPassword          = 0x0020
	lbsNotify           = 0x0001
	lbsNoIntegralHeight = 0x0100
	lbsOwnerDrawFixed   = 0x0010
	lbsHasStrings       = 0x0040
	cbsDropDownList     = 0x0003
	ssLeft              = 0x0000
	ssNoPrefix          = 0x0080
	ssEndEllipsis       = 0x4000

	bmGetCheck      = 0x00F0
	bmSetCheck      = 0x00F1
	lbAddString     = 0x0180
	lbGetText       = 0x0189
	lbGetTextLen    = 0x018A
	lbSetItemHeight = 0x01A0
	lbResetContent  = 0x0184
	lbSetCurSel     = 0x0186
	lbGetCurSel     = 0x0188
	cbAddString     = 0x0143
	cbGetCurSel     = 0x0147
	cbSetCurSel     = 0x014E
	emSetCueBanner  = 0x1501
	bnClicked       = 0
	lbnSelChange    = 1
	lbnDblClk       = 2
	cbnSelChange    = 1
	lbErr           = ^uintptr(0)

	defaultCharset   = 1
	clearTypeQuality = 5
	fwNormal         = 400
	fwSemiBold       = 600
)

type point struct{ X, Y int32 }

type rect struct{ Left, Top, Right, Bottom int32 }

func (r rect) w() int32 { return r.Right - r.Left }
func (r rect) h() int32 { return r.Bottom - r.Top }

type msgW struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type paintStruct struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     rect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type kbdLLHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type actCtxW struct {
	CbSize                 uint32
	DwFlags                uint32
	LpSource               *uint16
	WProcessorArchitecture uint16
	WLangID                uint16
	LpAssemblyDirectory    *uint16
	LpResourceName         *uint16
	LpApplicationName      *uint16
	HModule                uintptr
}

type initCommonControlsExT struct {
	DwSize uint32
	DwICC  uint32
}

func u16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}

func loword(v uintptr) uint16 { return uint16(v & 0xFFFF) }
func hiword(v uintptr) uint16 { return uint16((v >> 16) & 0xFFFF) }

// lparamXY extracts signed client coordinates from a mouse message lParam.
func lparamXY(l uintptr) (int32, int32) {
	return int32(int16(loword(l))), int32(int16(hiword(l)))
}

// ptrFromLParam reinterprets an lParam as a pointer without the
// uintptr→unsafe.Pointer conversion pattern go vet flags.
func ptrFromLParam[T any](l uintptr) *T {
	return *(**T)(unsafe.Pointer(&l))
}

func moduleHandle() uintptr {
	h, _, _ := procGetModuleHandleW.Call(0)
	return h
}

func sendMsg(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	r, _, _ := procSendMessageW.Call(hwnd, uintptr(msg), w, l)
	return r
}

func postMsg(hwnd uintptr, msg uint32, w, l uintptr) {
	procPostMessageW.Call(hwnd, uintptr(msg), w, l)
}

func setText(hwnd uintptr, s string) {
	procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(u16(s))))
}

func getText(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}

func msgBox(owner uintptr, text, title string, flags uintptr) int {
	r, _, _ := procMessageBoxW.Call(owner, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(title))), flags)
	return int(r)
}

func invalidate(hwnd uintptr, r *rect) {
	if r == nil {
		procInvalidateRect.Call(hwnd, 0, 0)
		return
	}
	procInvalidateRect.Call(hwnd, uintptr(unsafe.Pointer(r)), 0)
}

func clientRect(hwnd uintptr) rect {
	var r rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func windowDPI(hwnd uintptr) int {
	if procGetDpiForWindow.Find() == nil && hwnd != 0 {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d != 0 {
			return int(d)
		}
	}
	return 96
}

func workArea() rect {
	var r rect
	procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	return r
}

func shellOpen(path string) {
	procShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16("open"))), uintptr(unsafe.Pointer(u16(path))), 0, 0, swShowNormal)
}

// newFont creates the Windows UI font (Segoe UI) at pt points for dpi.
func newFont(pt int, dpi int, weight int) uintptr {
	h := -int32(pt * dpi / 72)
	f, _, _ := procCreateFontW.Call(uintptr(h), 0, 0, 0, uintptr(weight), 0, 0, 0,
		defaultCharset, 0, 0, clearTypeQuality, 0, uintptr(unsafe.Pointer(u16("Segoe UI"))))
	return f
}

func rgb(r, g, b byte) uintptr { return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16 }

// initNativeUI makes the process per-monitor DPI aware and activates the
// Common Controls v6 visual styles. Without a manifest, Windows draws
// controls in the Windows 95 "classic" style; an activation context built
// from a small manifest file gives the normal modern look without needing a
// resource compiler at build time.
var initUIOnce sync.Once

func initNativeUI(dataDir string) {
	initUIOnce.Do(func() {
		const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
		if procSetProcessDpiAwarenessContext.Find() == nil {
			if r, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorV2); r == 0 {
				procSetProcessDPIAware.Call()
			}
		} else {
			procSetProcessDPIAware.Call()
		}
		manifest := filepath.Join(dataDir, "IPMIConsole.manifest")
		_ = os.MkdirAll(dataDir, 0o700)
		_ = os.WriteFile(manifest, []byte(commonControlsManifest), 0o600)
		ctx := actCtxW{LpSource: u16(manifest)}
		ctx.CbSize = uint32(unsafe.Sizeof(ctx))
		h, _, _ := procCreateActCtxW.Call(uintptr(unsafe.Pointer(&ctx)))
		if h != 0 && h != ^uintptr(0) {
			var cookie uintptr
			procActivateActCtx.Call(h, uintptr(unsafe.Pointer(&cookie)))
		}
		icc := initCommonControlsExT{DwICC: 0x0000FFFF}
		icc.DwSize = uint32(unsafe.Sizeof(icc))
		procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))
	})
}

const commonControlsManifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
</assembly>
`

// uiQueue runs closures on the UI thread. Background goroutines (BMC I/O,
// IPMI calls, child-process waits) must never touch windows directly.
type uiQueue struct {
	mu   sync.Mutex
	fns  []func()
	hwnd uintptr
	msg  uint32
}

func (q *uiQueue) post(fn func()) {
	q.mu.Lock()
	q.fns = append(q.fns, fn)
	h := q.hwnd
	q.mu.Unlock()
	if h != 0 {
		postMsg(h, q.msg, 0, 0)
	}
}

func (q *uiQueue) drain() {
	q.mu.Lock()
	fns := q.fns
	q.fns = nil
	q.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// messageLoop pumps messages until WM_QUIT. dialogHwnd, when non-zero, gets
// IsDialogMessage handling (Tab between controls, Enter = default button).
func messageLoop(dialogHwnd uintptr) {
	var m msgW
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		if dialogHwnd != 0 {
			if h, _, _ := procIsDialogMessageW.Call(dialogHwnd, uintptr(unsafe.Pointer(&m))); h != 0 {
				continue
			}
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func registerClass(name string, proc uintptr, bg uintptr) {
	cur, _, _ := procLoadCursorW.Call(0, idcArrow)
	icon, small := appIcons()
	wc := wndClassExW{
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   proc,
		HInstance:     moduleHandle(),
		HIcon:         icon,
		HCursor:       cur,
		HbrBackground: bg,
		LpszClassName: u16(name),
		HIconSm:       small,
	}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
}

// appIcons returns the large and small window icons: the embedded resource
// icon (ID 1, see rsrc_windows_*.syso / tools/mksyso.py), or the stock
// application icon if the resource is missing.
func appIcons() (big, small uintptr) {
	inst := moduleHandle()
	cx, _, _ := procGetSystemMetrics.Call(smCxIcon)
	cy, _, _ := procGetSystemMetrics.Call(smCyIcon)
	sx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	sy, _, _ := procGetSystemMetrics.Call(smCySmIcon)
	big, _, _ = procLoadImageW.Call(inst, appIconID, imageIcon, cx, cy, 0)
	small, _, _ = procLoadImageW.Call(inst, appIconID, imageIcon, sx, sy, 0)
	if big == 0 {
		big, _, _ = procLoadIconW.Call(0, idiApplication)
	}
	if small == 0 {
		small = big
	}
	return big, small
}

func createWindow(exStyle uintptr, class, title string, style uintptr, x, y, w, h int32, parent, id uintptr) uintptr {
	hwnd, _, _ := procCreateWindowExW.Call(exStyle,
		uintptr(unsafe.Pointer(u16(class))), uintptr(unsafe.Pointer(u16(title))),
		style, uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, id, moduleHandle(), 0)
	return hwnd
}

func appendMenu(menu uintptr, flags uintptr, id uintptr, text string) {
	if flags&mfSeparator != 0 {
		procAppendMenuW.Call(menu, flags, 0, 0)
		return
	}
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(u16(text))))
}

func checkMenu(menu uintptr, id uintptr, on bool) {
	f := uintptr(mfByCommand | mfUnchecked)
	if on {
		f = mfByCommand | mfChecked
	}
	procCheckMenuItem.Call(menu, id, f)
}

func enableMenu(menu uintptr, id uintptr, on bool) {
	f := uintptr(mfByCommand | mfEnabled)
	if !on {
		f = mfByCommand | mfGrayed
	}
	procEnableMenuItem.Call(menu, id, f)
}

// clipboardText returns the clipboard's Unicode text, if any.
func clipboardText(owner uintptr) string {
	if r, _, _ := procOpenClipboard.Call(owner); r == 0 {
		return ""
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)
	// Walk the NUL-terminated UTF-16 buffer.
	var out []uint16
	for i := uintptr(0); i < 1<<22; i++ {
		c := *ptrFromLParam[uint16](p + i*2)
		if c == 0 {
			break
		}
		out = append(out, c)
	}
	return syscall.UTF16ToString(out)
}

func keyDown(vk uintptr) bool {
	r, _, _ := procGetKeyState.Call(vk)
	return r&0x8000 != 0
}
