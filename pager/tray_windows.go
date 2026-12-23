//go:build windows

package main

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"heckel.io/ntfy/v2/log"
)

// System tray icon for the pager. The app has no taskbar window, so the tray
// icon is the only persistent UI affordance:
//   - icon shows connection state (green = connected, red = error, gray = waiting),
//   - tooltip shows the current status line,
//   - double click opens the settings window,
//   - right-click menu: Settings / Show test notification / Quit.

const (
	trayMessageID  = wmUser + 100
	trayIconUID    = 1
	trayMenuSettin = 100
	trayMenuTest   = 101
	trayMenuStatus = 102
	trayMenuQuit   = 103
)

var (
	shell32T       = windows.NewLazySystemDLL("shell32.dll")
	procNotifyIcon = shell32T.NewProc("Shell_NotifyIconW")
	procLoadIconW  = user32.NewProc("LoadIconW")
	procCreateIcon = user32.NewProc("CreateIcon")
	procGetCursorPos = user32.NewProc("GetCursorPos")
	procCreatePopupMenu = user32.NewProc("CreatePopupMenu")
	procAppendMenuW     = user32.NewProc("AppendMenuW")
	procTrackPopupMenuEx = user32.NewProc("TrackPopupMenuEx")
	procDestroyMenu      = user32.NewProc("DestroyMenu")

	trayHwnd     windows.HWND
	trayAdded    bool
	trayMu       sync.Mutex
	appInstance  *App // set once in main; used by tray handlers & downloads
)

type notifyIconData struct {
	Size           uint32
	HWnd           windows.HWND
	UID            uint32
	Flags          uint32
	ShowCmd        uint32
	Icon           windows.Handle
	Tip            [128]uint16
	Info           [256]uint16
	Version        uint32
	GuidItem       [16]byte
	BalloonFlags   uint32
}

const (
	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x0001
	nifIcon    = 0x0002
	nifTip     = 0x0004

	nimSelect  = 0x0010 // NIM_SELECT? not needed
	wmTrayLBADouble = 0x0203
	wmTrayRBUp      = 0x0205
	wmTrayLBUp      = 0x0202

	tpmRightButton = 0x0004
	tpmRetain      = 0x0024
	tpmReturnCmdFlag = 0x0100 // TPM_RETURNCMD: TrackPopupMenuEx returns the chosen command id
	mfString       = 0x0000
	mfSeparator    = 0x0008
	imageIcon      = 1
)

// trayWndProc handles the hidden message window that receives tray callbacks
func trayWndProc(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case trayMessageID:
		switch uint32(lParam) {
		case wmTrayLBADouble:
			if appInstance != nil {
				openSettingsDialog(appInstance)
			}
		case wmTrayRBUp, wmTrayLBUp:
			showTrayMenu(hwnd)
		}
		return 0
	case wmDestroy:
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func showTrayMenu(hwnd windows.HWND) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	procAppendMenuW.Call(menu, mfString, trayMenuSettin, uintptr(unsafe.Pointer(utf16ptr("Настройки…"))))
	procAppendMenuW.Call(menu, mfString, trayMenuTest, uintptr(unsafe.Pointer(utf16ptr("Показать тестовое уведомление"))))
	status := currentStatus()
	if status == "" {
		status = "нет данных"
	}
	procAppendMenuW.Call(menu, mfString|0x0004 /*MF_DISABLED*/, trayMenuStatus, uintptr(unsafe.Pointer(utf16ptr("Статус: "+status))))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	procAppendMenuW.Call(menu, mfString, trayMenuQuit, uintptr(unsafe.Pointer(utf16ptr("Выход"))))

	var pt struct{ x, y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// SetForegroundWindow is required so the menu closes when clicking elsewhere
	procSetForegroundWindow.Call(uintptr(hwnd))
	trayReturnCmd = 0
	ret, _, _ := procTrackPopupMenuEx.Call(menu, tpmRightButton|tpmReturnCmdFlag, uintptr(pt.x), uintptr(pt.y), uintptr(hwnd), 0)
	trayReturnCmd = ret

	switch {
	case lastTrayCommand(trayMenuSettin):
		if appInstance != nil {
			openSettingsDialog(appInstance)
		}
	case lastTrayCommand(trayMenuTest):
		pushStatus("Тестовое уведомление: так выглядят всплывающие сообщения пейджера.")
	case lastTrayCommand(trayMenuQuit):
		if appInstance != nil {
			appInstance.requestQuit()
		}
	}
}

// TrackPopupMenuEx is synchronous and returns the command id via WM_COMMAND to
// our wndproc; simpler approach: remember it here. We instead poll the return:
// since our pump window class does not get WM_COMMAND routed specially, we use
// a small trick — TrackPopupMenuEx with TPM_RETURNCMD (0x0100).
func lastTrayCommand(id uintptr) bool { return trayReturnCmd == id }

var trayReturnCmd uintptr

// startTrayIcon creates the hidden tray message window and adds the icon.
// Must be called on the GUI (main) thread after guiReady or from a posted task.
func startTrayIcon(app *App) {
	appInstance = app
	runtime.LockOSThread()
	const trayClass = "NtfyPagerTrayWindow"
	registerWindowClass(trayClass, windows.NewCallback(trayWndProc), 0)
	instance, _, _ := procGetModuleHandleW.Call(0)
	hwnd := createWindowEx(0, trayClass, appName, wsPopup, 0, 0, 0, 0, 0, 0, instance)
	if hwnd == 0 {
		log.Warn("tray: cannot create hidden window")
		return
	}
	trayHwnd = hwnd
	setTrayIcon(0) // gray/waiting
	log.Info("tray: icon added")
}

// setTrayIcon updates the tray icon color and tooltip; state: 0 gray, 1 green, 2 red
func setTrayIcon(state int) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayHwnd == 0 {
		return
	}
	icon := makeTrayIcon(state)
	tip := currentStatus()
	if tip == "" {
		tip = appName
	}
	if len(tip) > 60 {
		tip = tip[:60] + "…"
	}
	nid := notifyIconData{}
	nid.Size = uint32(unsafe.Sizeof(nid))
	nid.HWnd = trayHwnd
	nid.UID = trayIconUID
	nid.Flags = nifMessage | nifIcon | nifTip
	nid.ShowCmd = 1 // NIF_SHOWTIP-ish; uCallout flags unused
	nid.Icon = icon
	copyUTF16Fixed(nid.Tip[:], "ntfy Pager: "+tip)

	msg := uint32(nimAdd)
	if trayAdded {
		msg = nimModify
	}
	ret, _, _ := procNotifyIcon.Call(uintptr(msg), uintptr(unsafe.Pointer(&nid)))
	if ret != 0 {
		trayAdded = true
	}
}

func copyUTF16Fixed(dst []uint16, s string) {
	u := windows.StringToUTF16(s)
	copy(dst, u)
	if len(dst) > 0 {
		dst[len(dst)-1] = 0
	}
}

// makeTrayIcon draws a simple 16x16 colored circle icon (no external resources)
func makeTrayIcon(state int) windows.Handle {
	var clr uint32
	switch state {
	case 1:
		clr = 0x00C832 // green (BGR)
	case 2:
		clr = 0x0000DC // red
	default:
		clr = 0x909090 // gray
	}
	user32 := user32
	gdi := gdi32
	dc, _, _ := procGetDC_Call(0)
	memdc, _, _ := gdi.NewProc("CreateCompatibleDC").Call(dc)
	bitmap, _, _ := gdi.NewProc("CreateCompatibleBitmap").Call(dc, 16, 16)
	oldBmp, _, _ := procSelectObject.Call(memdc, bitmap)

	// background transparent-ish: fill white then draw circle
	white, _, _ := procCreateSolidBrush.Call(0xFFFFFF)
	var rc rectStruct
	rc.right, rc.bottom = 16, 16
	procFillRect.Call(memdc, uintptr(unsafe.Pointer(&rc)), white)
	brush, _, _ := procCreateSolidBrush.Call(uintptr(clr))
	oldBr, _, _ := procSelectObject.Call(memdc, brush)
	nullPen, _, _ := procGetStockObject.Call(5)
	oldPen, _, _ := procSelectObject.Call(memdc, nullPen)
	gdi.NewProc("Ellipse").Call(memdc, 1, 1, 15, 15)
	procSelectObject.Call(memdc, oldPen)
	procSelectObject.Call(memdc, oldBr)
	procDeleteObject.Call(brush)
	procDeleteObject.Call(white)

	// build icon info
	type iconDir struct {
		width, height       byte
		colorCount, reserved byte
		planes, bitCount    uint16
		bytesInRes          uint32
		image               uintptr
	}
	_ = iconDir{}

	ii := struct {
		fType         uint32
		width        uint32
		height       uint32
		colorCount   uint32
		reserved     uint32
		xHotspot     uint32
		yHotspot     uint32
		hbmMask      windows.Handle
		hbmColor     windows.Handle
	}{}
	mask, _, _ := gdi.NewProc("CreateBitmap").Call(16, 16, 1, 1, 0)
	ii.fType = 1 // RT_ICON-ish for CreateIconIndirect (IMAGE_ICON)
	ii.width = 16
	ii.height = 16
	ii.hbmMask = windows.Handle(mask)
	ii.hbmColor = windows.Handle(bitmap)
	icon, _, _ := user32.NewProc("CreateIconIndirect").Call(uintptr(unsafe.Pointer(&ii)))

	procSelectObject.Call(memdc, oldBmp)
	procDeleteObject.Call(bitmap)
	procDeleteDC(memdc)
	if dc != 0 {
		user32.NewProc("ReleaseDC").Call(0, dc)
	}
	if icon == 0 {
		// fallback: default application icon
		ret, _, _ := procLoadIconW.Call(0, 32515) // IDI_APPLICATION
		return windows.Handle(ret)
	}
	return windows.Handle(icon)
}

func procGetDC_Call(hwnd uintptr) (uintptr, uintptr, error) {
	ret, _, err := user32.NewProc("GetDC").Call(hwnd)
	return ret, 0, err
}

func procDeleteDC(hdc uintptr) {
	gdi32.NewProc("DeleteDC").Call(hdc)
}

// trayRefreshLoop periodically updates the tray icon from the current status
func trayRefreshLoop() {
	last := ""
	state := -1
	for {
		time.Sleep(2 * time.Second)
		s := stringsLower(currentStatus())
		newState := 0
		switch {
		case stringsContains(s, "установлено") || stringsContains(s, "подписка"):
			newState = 1
		case stringsContains(s, "не удалось"), stringsContains(s, "ошибка"), stringsContains(s, "отверг"), stringsContains(s, "таймаут"), stringsContains(s, "отклонил"):
			newState = 2
		}
		if s != last || newState != state {
			last, state = s, newState
			postGuiTask(func() { setTrayIcon(newState) })
		}
	}
}

func stringsLower(s string) string { return toLowerASCII(s) }

// toLowerASCII lowercases ASCII letters only (status text is matched on
// lowercase Russian words that never contain ASCII, so this is sufficient).
func toLowerASCII(s string) string {
	b := []byte(s)
	changed := false
	for i := 0; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
			changed = true
		}
	}
	if !changed {
		return s
	}
	return string(b)
}

// stringsContains reports whether substr is within s.
func stringsContains(s, substr string) bool {
	if substr == "" {
		return true
	}
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
