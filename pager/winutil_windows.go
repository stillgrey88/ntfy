//go:build windows

package main

import (
	"strconv"
	"strings"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 APIs used by the pager GUI (user32.dll / gdi32.dll / shell32.dll / kernel32.dll)
var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	gdi32                = windows.NewLazySystemDLL("gdi32.dll")
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	shell32              = windows.NewLazySystemDLL("shell32.dll")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procExitProcess      = kernel32.NewProc("ExitProcess")

	procRegisterClassExW           = user32.NewProc("RegisterClassExW")
	procCreateWindowExW            = user32.NewProc("CreateWindowExW")
	procDefWindowProcW             = user32.NewProc("DefWindowProcW")
	procDestroyWindow              = user32.NewProc("DestroyWindow")
	procGetMessageW                = user32.NewProc("GetMessageW")
	procTranslateMessage           = user32.NewProc("TranslateMessage")
	procDispatchMessageW           = user32.NewProc("DispatchMessageW")
	procPostMessageW               = user32.NewProc("PostMessageW")
	procSendMessageW               = user32.NewProc("SendMessageW")
	procShowWindow                 = user32.NewProc("ShowWindow")
	procUpdateWindow               = user32.NewProc("UpdateWindow")
	procSetWindowPos               = user32.NewProc("SetWindowPos")
	procGetSystemMetrics           = user32.NewProc("GetSystemMetrics")
	procSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	procSetTimer                   = user32.NewProc("SetTimer")
	procKillTimer                  = user32.NewProc("KillTimer")
	procLoadCursorW                = user32.NewProc("LoadCursorW")
	procSetWindowTextW             = user32.NewProc("SetWindowTextW")
	procGetWindowTextLengthW       = user32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW             = user32.NewProc("GetWindowTextW")
	procInvalidateRect             = user32.NewProc("InvalidateRect")
	procSystemParametersInfoW      = user32.NewProc("SystemParametersInfoW")
	procBeginPaint                 = user32.NewProc("BeginPaint")
	procEndPaint                   = user32.NewProc("EndPaint")
	procGetClientRect              = user32.NewProc("GetClientRect")
	procGetWindowRect              = user32.NewProc("GetWindowRect")
	procSetForegroundWindow        = user32.NewProc("SetForegroundWindow")
	procSetFocus                   = user32.NewProc("SetFocus")
	procEnableWindow               = user32.NewProc("EnableWindow")

	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procFillRect         = gdi32.NewProc("FillRect")
	procDrawTextW        = gdi32.NewProc("DrawTextW")
	procCreateFontW      = gdi32.NewProc("CreateFontW")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procCreatePen        = gdi32.NewProc("CreatePen")
	procRectangle        = gdi32.NewProc("Rectangle")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procGetStockObject   = gdi32.NewProc("GetStockObject")
	procGetDlgItem       = user32.NewProc("GetDlgItem")

	procShellExecuteW = shell32.NewProc("ShellExecuteW")
)

const (
	wsPopup    = 0x80000000
	wsVisible  = 0x10000000
	wsChild    = 0x40000000
	wsBorder   = 0x00800000
	wsCaption  = 0x00C00000
	wsSysmenu  = 0x00080000
	wsVscroll  = 0x00200000
	wsGroup    = 0x00020000
	wsTabStop  = 0x00010000
	wsDisabled = 0x08000000

	wsExToolWindow = 0x00000080
	wsExTopmost    = 0x00000008
	wsExLayered    = 0x00080000
	wsExStaticEdge = 0x00000200
	wsExAppWindow  = 0x00040000

	csHredraw = 0x0002
	csVredraw = 0x0001

	swHide    = 0
	swShow    = 5
	swRestore = 9

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZorder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020

	hwndTopmost   = ^uintptr(0) // HWND_TOPMOST (-1)
	hwndNotopmost = uintptr(1)  // HWND_NOTOPMOST (-2)

	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmPaint         = 0x000F
	wmEraseBkgnd    = 0x0014
	wmLButtonDown   = 0x0201
	wmNcLButtonDown = 0x00A1
	wmNcHitTest     = 0x0084
	wmCommand       = 0x0111
	wmTimer         = 0x0113
	wmKeyDown       = 0x0100
	wmUser          = 0x0400

	timerAutoHide = 101

	dtLeft        = 0x0000
	dtCenter      = 0x0001
	dtTop         = 0x0004
	dtVCenter     = 0x0004
	dtWordbreak   = 0x0010
	dtSingleLine  = 0x0020
	dtEditControl = 0x0020
	dtEndEllipsis = 0x0080
	dtNoPrefix    = 0x0200

	smCxScreen = 0
	smCyScreen = 1

	lwaAlpha = 0x00000002

	defaultCursor = 32512 // IDC_ARROW

	trueTypeFont   = 49
	charsetDefault = 1

	bnClicked  = 0
	wmSetFont  = 0x0030
	emSetSel   = 0x00B1
	bmSetCheck = 0x00F1
	bmGetCheck = 0x00F2

	bsPushbutton = 0x0000
	bsCheckbox   = 0x0003
	bsRadio      = 0x0004
	bsGroupbox   = 0x0007

	esMultiline   = 0x00000004
	esAutoHscroll = 0x00000080
	esAutoVscroll = 0x00000200
	esWantReturn  = 0x00001000
	esReadonly    = 0x00000800

	cbDropDownList = 0x0002 // CBS_DROPDOWNLIST
	cbAddString    = 0x0140 // CB_ADDSTRING
	cbGetCurSel    = 0x0147 // CB_GETCURSEL
	cbSetCurSel    = 0x014E // CB_SETCURSEL

	keyEscape = 0x1B

	spiGetWorkArea = 0x0030
)

type wndclassexW struct {
	size          uint32
	style         uint32
	lpfnWndProc   uintptr
	cbsizeCls     int32
	cbnceWnd      int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type msgStruct struct {
	hwnd    windows.HWND
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type rectStruct struct {
	left, top, right, bottom int32
}

type paintstruct struct {
	hdc         windows.Handle
	fErase      int32
	rcPaint     rectStruct
	nccalcPaint int32
}

func utf16ptr(s string) *uint16 {
	if s == "" {
		return nil
	}
	return windows.StringToUTF16Ptr(s)
}

func getEditText(hwnd windows.HWND) string {
	n, _, _ := procGetWindowTextLengthW.Call(uintptr(hwnd))
	buf := make([]uint16, n+2)
	procGetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func setEditText(hwnd windows.HWND, text string) {
	procSetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(utf16ptr(text))))
}

// registerWindowClass registers a window class once per name (GUI thread only)
var registeredClasses = map[string]bool{}

func registerWindowClass(name string, wndProc uintptr, background windows.Handle) {
	if registeredClasses[name] {
		return
	}
	instance, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, defaultCursor)
	wc := wndclassexW{
		style:         csHredraw | csVredraw,
		lpfnWndProc:   wndProc,
		hInstance:     windows.Handle(instance),
		hCursor:       windows.Handle(cursor),
		hbrBackground: background,
		lpszClassName: utf16ptr(name),
	}
	wc.size = uint32(unsafe.Sizeof(wc))
	// ret==0 means failure OR already registered; either way we can proceed,
	// because CreateWindowEx will tell us if the class is really unusable.
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	registeredClasses[name] = true
}

func createWindowEx(exStyle uintptr, className, title string, style uintptr,
	x, y, w, h int, parent windows.HWND, menu uintptr, instance uintptr) windows.HWND {
	ret, _, _ := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(utf16ptr(className))),
		uintptr(unsafe.Pointer(utf16ptr(title))),
		style,
		uintptr(int32(x)), uintptr(int32(y)), uintptr(int32(w)), uintptr(int32(h)),
		uintptr(parent), menu, instance, 0)
	return windows.HWND(ret)
}

func showWindow(hwnd windows.HWND, cmd int) {
	procShowWindow.Call(uintptr(hwnd), uintptr(cmd))
}

func updateWindow(hwnd windows.HWND) {
	procUpdateWindow.Call(uintptr(hwnd))
}

func destroyWindow(hwnd windows.HWND) {
	procDestroyWindow.Call(uintptr(hwnd))
}

func setWindowPos(hwnd windows.HWND, insertAfter uintptr, x, y, cx, cy int, flags uintptr) {
	procSetWindowPos.Call(uintptr(hwnd), insertAfter,
		uintptr(int32(x)), uintptr(int32(y)), uintptr(int32(cx)), uintptr(int32(cy)), flags)
}

func postMessage(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) bool {
	ret, _, _ := procPostMessageW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret != 0
}

func sendMessage(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	ret, _, _ := procSendMessageW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

// workArea returns the primary monitor work area (excludes taskbar)
func workArea() (int, int, int, int) {
	var rc rectStruct
	if ret, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&rc)), 0); ret != 0 {
		return int(rc.left), int(rc.top), int(rc.right - rc.left), int(rc.bottom - rc.top)
	}
	cx, _, _ := procGetSystemMetrics.Call(smCxScreen)
	cy, _, _ := procGetSystemMetrics.Call(smCyScreen)
	return 0, 0, int(cx), int(cy)
}

// openURL opens a URL with the default browser
func openURL(url string) {
	if url == "" {
		return
	}
	procShellExecuteW.Call(0,
		uintptr(unsafe.Pointer(utf16ptr("open"))),
		uintptr(unsafe.Pointer(utf16ptr(url))),
		0, 0, uintptr(swShow))
}

// createUIMessageFont creates a Segoe UI font of the given pixel size
func createUIMessageFont(height int) windows.Handle {
	ret, _, _ := procCreateFontW.Call(
		uintptr(int32(-height)), 0, 0, 0, 400 /*FW_NORMAL*/, 0, 0, 0,
		charsetDefault, 0, 0, trueTypeFont, 0, uintptr(unsafe.Pointer(utf16ptr("Segoe UI"))))
	return windows.Handle(ret)
}

func createBoldFont(height int) windows.Handle {
	ret, _, _ := procCreateFontW.Call(
		uintptr(int32(-height)), 0, 0, 0, 700 /*FW_BOLD*/, 0, 0, 0,
		charsetDefault, 0, 0, trueTypeFont, 0, uintptr(unsafe.Pointer(utf16ptr("Segoe UI"))))
	return windows.Handle(ret)
}

// ---------------------------------------------------------------------------
// GUI main loop (main thread) + cross-thread task posting
// ---------------------------------------------------------------------------

const (
	wmAppQuit      = wmUser + 1
	wmAppTask      = wmUser + 2
	pumpMsgClassID = wmUser + 3
)

var (
	mainThreadHWND windows.HWND
	guiReady       = make(chan struct{})
	quitOnce       sync.Once
)

// guiTask carries a Go func through a Win32 LPARAM
var (
	tasksMu sync.Mutex
	tasks   = map[uintptr]func(){}
	nextKey uintptr = 1
)

func packGuiTask(f func()) uintptr {
	tasksMu.Lock()
	defer tasksMu.Unlock()
	key := nextKey
	nextKey++
	tasks[key] = f
	return key
}

func runGuiTask(key uintptr) {
	tasksMu.Lock()
	f := tasks[key]
	delete(tasks, key)
	tasksMu.Unlock()
	if f != nil {
		f()
	}
}

// postGuiTask schedules f to run on the GUI thread. Safe from any goroutine.
func postGuiTask(f func()) {
	<-guiReady
	postMessage(mainThreadHWND, wmAppTask, 0, packGuiTask(f))
}

// pumpWndProc is a hidden message-only window that pumps queued tasks
func pumpWndProc(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmAppTask {
		runGuiTask(lParam)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

// runGUIMainLoop runs the Win32 message loop on the current (main) thread.
// It returns after requestQuit/postMainLoopQuit was processed.
func runGUIMainLoop(app *App) {
	const pumpClass = "NtfyPagerPumpWindow"
	registerWindowClass(pumpClass, windows.NewCallback(pumpWndProc), 0)
	instance, _, _ := procGetModuleHandleW.Call(0)
	hwnd := createWindowEx(0, pumpClass, appName, wsPopup, 0, 0, 0, 0, 0, 0, instance)
	mainThreadHWND = hwnd
	close(guiReady)

	for {
		var m msgStruct
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) == 0 || m.message == wmAppQuit {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// postMainLoopQuit asks the GUI main loop (running on the main thread) to exit.
// It is safe to call from any goroutine. The retry loop plus ExitProcess guard
// makes sure the app terminates even if the loop is stuck somewhere.
func postMainLoopQuit() {
	quitOnce.Do(func() {
		go func() {
			<-guiReady
			for i := 0; i < 100; i++ {
				postMessage(mainThreadHWND, wmAppQuit, 0, 0)
				time.Sleep(100 * time.Millisecond)
			}
			procExitProcess.Call(0)
		}()
	})
}

// guiEnsureMainThread locks the current goroutine to the OS thread
func guiEnsureMainThread() {
	runtime.LockOSThread()
}

// additional Win32 APIs and messages used by the rich popup windows
var (
procSetCursor    = user32.NewProc("SetCursor")
procGetTextMetricsW = gdi32.NewProc("GetTextMetricsW")
)

const (
wmMouseMove   = 0x0200
wmNotify      = 0x004E
wmSetCursor   = 0x0020
swpShowWindow = 0x0040
bsPushbuttonX = bsPushbutton
)

// small helpers used by the rich popup windows
func setWindowText(hwnd windows.HWND, text string) {
procSetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(utf16ptr(text))))
}

func itoa(n int) string {
return strconv.Itoa(n)
}

func trimFloat(f float64) string {
s := strconv.FormatFloat(f, 'f', 1, 64)
s = strings.TrimSuffix(s, ".0")
return s
}
