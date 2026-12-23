//go:build windows

package main

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"heckel.io/ntfy/v2/client"
	"heckel.io/ntfy/v2/log"
)

// Popup notification window implementation.
//
// Each notification is a borderless layered window anchored to the bottom-right
// corner of the primary work area (above the taskbar). Display behavior is
// configurable via the pager config:
//
//   - mode=temp:   the popup disappears automatically after notify.duration seconds
//   - mode=sticky: the popup stays visible until the user clicks "Close"
//   - topmost:     when enabled, the popup is kept above all other windows
//
// Clicking the message body opens the message's click URL (if any); clicking a
// temporary popup anywhere else closes it early.

const (
	popupClassName = "NtfyPagerPopupWindow"

	popupWidth        = 400
	popupMargin       = 12
	popupBodyHeight   = 64
	popupButtonHeight = 30
	popupPadding      = 14
	popupTitleHeight  = 22
	popupFooterHeight = 20

	swShowNoActivate = 4
	closeButtonWidth = 90
	closeButtonText  = "Close"
	popupAlpha       = 250
)

// colors (BGR)
const (
	clrBackground = 0xFFFFFF
	clrHint       = 0x808080
	clrBorder     = 0xA0A0A0
	clrBtnFill    = 0xF0F0F0
)

type popupInfo struct {
	title    string
	body     string
	topic    string
	timeStr  string
	clickURL string
	sticky   bool
	duration time.Duration
	topmost  bool
	onDone   func()
}

var (
	popupMu     sync.Mutex
	popupMap    = map[windows.HWND]*popupInfo{}
	popupFont   windows.Handle
	popupBold   windows.Handle
	popupBrush  uintptr
	popupOnce   sync.Once
	popupClosed chan struct{} // non-nil while quitting; closed when last popup was destroyed
)

func initPopupResources() {
	popupOnce.Do(func() {
		popupFont = createUIMessageFont(12)
		popupBold = createBoldFont(14)
		popupBrush, _, _ = procCreateSolidBrush.Call(uintptr(clrBackground))
	})
}

// displayNotification creates one popup window on the GUI thread and returns a
// done channel that is closed once the popup was closed or timed out.
// NOTE: must be called from the GUI (main) thread.
func displayNotification(m *client.Message, conf *Config) <-chan struct{} {
	done := make(chan struct{})
	postGuiTask(func() {
		initPopupResources()
		registerWindowClass(popupClassName, windows.NewCallback(popupWndProc), windows.Handle(popupBrush))

		info := &popupInfo{
			title:    popupTitle(m),
			body:     popupBody(m),
			topic:    m.Topic,
			timeStr:  time.Unix(m.Time, 0).Format("15:04"),
			clickURL: m.Click,
			sticky:   conf.isSticky(),
			duration: time.Duration(conf.Notify.Duration) * time.Second,
			topmost:  conf.isTopmost(),
			onDone:   func() { close(done) },
		}

		instance, _, _ := procGetModuleHandleW.Call(0)
		hwnd := createWindowEx(
			wsExLayered|wsExToolWindow,
			popupClassName, appName,
			wsPopup,
			0, 0, popupWidth, popupTotalHeight(info),
			0, 0, instance)
		if hwnd == 0 {
			log.Warn("Failed to create popup window")
			close(done)
			return
		}

		popupMu.Lock()
		popupMap[hwnd] = info
		popupMu.Unlock()

		procSetLayeredWindowAttributes.Call(uintptr(hwnd), 0, popupAlpha, lwaAlpha)
		positionPopup(hwnd, info)
		if info.topmost {
			setWindowPos(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
		}
		showWindow(hwnd, swShowNoActivate)
		updateWindow(hwnd)

		if !info.sticky {
			ms := uint32(info.duration / time.Millisecond)
			if ms < 1000 {
				ms = 1000
			}
			procSetTimer.Call(uintptr(hwnd), timerAutoHide, uintptr(ms), 0)
		}
	})
	return done
}

func popupTitle(m *client.Message) string {
	t := m.Title
	if t == "" {
		t = m.Topic
	}
	switch m.Priority {
	case 4:
		return "! " + t // high
	case 5:
		return "!! " + t // urgent/max
	}
	return t
}

func popupBody(m *client.Message) string {
	b := m.Message
	if b == "" && m.Attachment != nil {
		b = "File: " + m.Attachment.Name
	}
	if b == "" {
		b = "(no text)"
	}
	return b
}

func popupTotalHeight(info *popupInfo) int {
	h := popupPadding + popupTitleHeight + popupBodyHeight + 4 + popupFooterHeight + popupPadding
	if info.sticky {
		h += popupButtonHeight + 6
	}
	return h
}

// positionPopup places the window in the bottom-right corner of the work area,
// stacking it just above any already visible popups
func positionPopup(hwnd windows.HWND, info *popupInfo) {
	ax, ay, aw, ah := workArea()
	w := popupWidth
	h := popupTotalHeight(info)

	popupMu.Lock()
	stackY := 0
	for other := range popupMap {
		if other == hwnd {
			continue
		}
		var rc rectStruct
		if ret, _, _ := procGetWindowRect.Call(uintptr(other), uintptr(unsafe.Pointer(&rc))); ret != 0 {
			stackY = maxInt(stackY, int(rc.bottom-rc.top)+8)
		}
	}
	popupMu.Unlock()

	x := ax + aw - w - popupMargin
	y := ay + ah - h - popupMargin - stackY
	setWindowPos(hwnd, 0, x, y, w, h, swpNoZorder|swpNoActivate)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// closePopupWindows destroys all currently visible popups (used at shutdown).
// Safe to call from any goroutine.
func closePopupWindows() {
	popupMu.Lock()
	if popupClosed == nil {
		popupClosed = make(chan struct{})
	}
	handles := make([]windows.HWND, 0, len(popupMap))
	for h := range popupMap {
		handles = append(handles, h)
	}
	popupMu.Unlock()
	for _, h := range handles {
		go postMessage(h, wmClose, 0, 0)
	}
}

// popupWndProc is the window procedure for notification popups (GUI thread).
func popupWndProc(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	popupMu.Lock()
	info := popupMap[hwnd]
	popupMu.Unlock()

	switch msg {
	case wmPaint:
		paintPopup(hwnd, info)
		return 0

	case wmEraseBkgnd:
		return 1 // we paint everything ourselves

	case wmLButtonDown:
		if info != nil {
			x, y := lParamPoint(lParam)
			width, height := popupWidth, popupTotalHeight(info)
			if info.sticky {
				btn := closeButtonRect(width, height)
				if x >= int(btn.left) && x < int(btn.right) && y >= int(btn.top) && y < int(btn.bottom) {
					destroyWindow(hwnd)
					return 0
				}
			}
			bodyTop := popupPadding + popupTitleHeight
			if y >= bodyTop && y < bodyTop+popupBodyHeight && info.clickURL != "" {
				openURL(info.clickURL)
				return 0
			}
			if !info.sticky {
				destroyWindow(hwnd) // dismiss temporary popup on click
				return 0
			}
		}
		return 0

	case wmTimer:
		if wParam == timerAutoHide {
			procKillTimer.Call(uintptr(hwnd), timerAutoHide)
			destroyWindow(hwnd)
			return 0
		}

	case wmNcLButtonDown:
		// allow dragging the popup by grabbing anywhere on it
		const htCaption = 2
		ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), wmNcHitTest, htCaption, lParam)
		return ret

	case wmDestroy:
		popupMu.Lock()
		var done func()
		if info != nil {
			done = info.onDone
			delete(popupMap, hwnd)
		}
		remaining := len(popupMap)
		closedCh := popupClosed
		popupMu.Unlock()
		if done != nil {
			go done()
		}
		if remaining == 0 && closedCh != nil {
			select {
			case <-closedCh:
			default:
				close(closedCh)
			}
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func lParamPoint(lParam uintptr) (int, int) {
	return int(int16(uint16(lParam & 0xFFFF))), int(int16(uint16((lParam >> 16) & 0xFFFF)))
}

func closeButtonRect(width, height int) rectStruct {
	return rectStruct{
		left:   int32(width - popupPadding - closeButtonWidth),
		top:    int32(height - popupPadding - popupButtonHeight),
		right:  int32(width - popupPadding),
		bottom: int32(height - popupPadding),
	}
}

func paintPopup(hwnd windows.HWND, info *popupInfo) {
	var ps paintstruct
	hdc, _, _ := procBeginPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))

	var rc rectStruct
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rc)))
	width := int(rc.right)
	height := int(rc.bottom)

	// background + frame
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), popupBrush)
	drawFrame(hdc, 0, 0, width-1, height-1)

	if info == nil {
		return
	}

	// title
	procSelectObject.Call(hdc, uintptr(popupBold))
	procSetTextColor.Call(hdc, 0x000000)
	titleRect := rectStruct{left: popupPadding, top: popupPadding, right: int32(width - popupPadding), bottom: popupPadding + popupTitleHeight}
	drawTextW(hdc, info.title, &titleRect, dtLeft|dtTop|dtEndEllipsis|dtNoPrefix|dtSingleLine)

	// body (word-wrapped)
	procSelectObject.Call(hdc, uintptr(popupFont))
	procSetTextColor.Call(hdc, 0x202020)
	bodyRect := rectStruct{left: popupPadding, top: popupPadding + popupTitleHeight, right: int32(width - popupPadding), bottom: popupPadding + popupTitleHeight + popupBodyHeight}
	drawTextW(hdc, info.body, &bodyRect, dtLeft|dtTop|dtWordbreak|dtEditControl|dtNoPrefix)

	// footer: topic · time
	footerTop := height - popupPadding - popupFooterHeight
	if info.sticky {
		footerTop -= popupButtonHeight + 6
	}
	procSetTextColor.Call(hdc, clrHint)
	hint := info.topic + " \u00b7 " + info.timeStr
	hintRect := rectStruct{left: popupPadding, top: int32(footerTop), right: int32(width - popupPadding), bottom: int32(footerTop + popupFooterHeight)}
	drawTextW(hdc, hint, &hintRect, dtLeft|dtTop|dtEndEllipsis|dtNoPrefix|dtSingleLine)

	// sticky: draw the Close button
	if info.sticky {
		btn := closeButtonRect(width, height)
		btnBrush, _, _ := procCreateSolidBrush.Call(clrBtnFill)
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&btn)), btnBrush)
		procDeleteObject.Call(btnBrush)
		drawFrameRect(hdc, btn)
		procSetTextColor.Call(hdc, 0x000000)
		textRect := btn
		drawTextW(hdc, closeButtonText, &textRect, dtCenter|dtVCenter|dtNoPrefix|dtSingleLine)
	}
}

func drawFrame(hdc uintptr, x1, y1, x2, y2 int) {
	pen, _, _ := procCreatePen.Call(0 /*PS_SOLID*/, 1, clrBorder)
	oldPen, _, _ := procSelectObject.Call(hdc, pen)
	nullBrush, _, _ := procGetStockObject.Call(5 /*NULL_BRUSH*/)
	oldBrush, _, _ := procSelectObject.Call(hdc, nullBrush)
	procRectangle.Call(hdc, uintptr(x1), uintptr(y1), uintptr(x2), uintptr(y2))
	procSelectObject.Call(hdc, oldPen)
	procSelectObject.Call(hdc, oldBrush)
	procDeleteObject.Call(pen)
}

func drawFrameRect(hdc uintptr, rc rectStruct) {
	drawFrame(hdc, int(rc.left), int(rc.top), int(rc.right), int(rc.bottom))
}

func drawTextW(hdc uintptr, s string, rc *rectStruct, flags uint32) {
	u := windows.StringToUTF16(s)
	if len(u) == 0 {
		return
	}
	length := uintptr(len(u) - 1) // exclude terminating NUL
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&u[0])), length, uintptr(unsafe.Pointer(rc)), uintptr(flags))
}
