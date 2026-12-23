//go:build windows

package main

import (
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Settings dialog: lets the user configure the topics to listen to and how
// popup notifications are displayed. There is intentionally NO field for
// writing/sending a message — the pager is receive-only.

const (
	settingsClass = "NtfyPagerSettingsWindow"

	idcTopics     = 1001
	idcBaseURL    = 1002
	idcUser       = 1003
	idcToken      = 1004
	idcSince      = 1005
	idcPriority   = 1006
	idcModeTemp   = 1007
	idcModeSticky = 1008
	idcDuration   = 1009
	idcTopmost    = 1010
	idcSave       = 1011
	idcCancel     = 1012
	idcQuit       = 1013
	idcStatus     = 1014

	wmAppSettings = wmUser + 10 // bring an already-open settings window to front
)

type settingsState struct {
	app      *App
	hwnd     windows.HWND
	controls map[int]windows.HWND
	mu       sync.Mutex
}

var (
	settingsMu     sync.Mutex
	settingsOpen   *settingsState
	settingsFont   windows.Handle
	settingsBold   windows.Handle
	settingsStatic uintptr // wndproc callback pointer (kept alive)
)

func newStaticText(hwnd windows.HWND, text string, x, y, w, h int) windows.HWND {
	instance, _, _ := procGetModuleHandleW.Call(0)
	return createWindowEx(0, "STATIC", text, wsChild|wsVisible|ssLeft, x, y, w, h, hwnd, 0, instance)
}

func newEdit(hwnd windows.HWND, text string, x, y, w, h int, id int, multiline bool) windows.HWND {
	style := uintptr(wsChild | wsVisible | wsBorder | esAutoHscroll)
	if multiline {
		style |= esMultiline | esWantReturn | esAutoVscroll
	} else {
		style |= esAutoVscroll
	}
	instance, _, _ := procGetModuleHandleW.Call(0)
	hwndEdit := createWindowEx(wsExClientEdge, "EDIT", text, style, x, y, w, h, hwnd, uintptr(id), instance)
	if settingsFont != 0 {
		sendMessage(hwndEdit, wmSetFont, 0, uintptr(settingsFont))
	}
	return hwndEdit
}

func newButton(hwnd windows.HWND, text string, x, y, w, h, id int, style uintptr) windows.HWND {
	instance, _, _ := procGetModuleHandleW.Call(0)
	b := createWindowEx(0, "BUTTON", text, wsChild|wsVisible|wsTabStop|style, x, y, w, h, hwnd, uintptr(id), instance)
	if settingsFont != 0 {
		sendMessage(b, wmSetFont, 0, uintptr(settingsFont))
	}
	return b
}

const (
	ssLeft         = 0x0000
	wsExClientEdge = 0x00000200
)

// openSettingsDialog shows (or focuses) the settings window. Safe to call from
// any goroutine; the window itself is created on the GUI thread.
func openSettingsDialog(app *App) {
	postGuiTask(func() { showSettingsDialog(app) })
}

func showSettingsDialog(app *App) {
	settingsMu.Lock()
	defer settingsMu.Unlock()

	if settingsOpen != nil && settingsOpen.hwnd != 0 {
		// already open: just focus it
		showWindow(settingsOpen.hwnd, swRestore)
		setForeground(settingsOpen.hwnd)
		return
	}

	if settingsFont == 0 {
		settingsFont = createUIMessageFont(15)
		settingsBold = createBoldFont(16)
	}
	if settingsStatic == 0 {
		settingsStatic = windows.NewCallback(settingsWndProc)
	}
	registerWindowClass(settingsClass, settingsStatic, clrBtnFill)

	const dlgW, dlgH = 480, 560
	sx, sy, sw, sh := workArea()
	x := sx + (sw-dlgW)/2
	y := sy + (sh-dlgH)/2

	instance, _, _ := procGetModuleHandleW.Call(0)
	hwnd := createWindowEx(0, settingsClass, appName+" — Settings",
		wsPopup|wsCaption|wsSysmenu, x, y, dlgW, dlgH, 0, 0, instance)
	if hwnd == 0 {
		return
	}

	st := &settingsState{app: app, hwnd: hwnd, controls: map[int]windows.HWND{}}
	conf := app.config()

	lx := 20
	lw := 130
	fx := 160
	fw := dlgW - fx - 20
	cy := 18

	// title
	title := newStaticText(hwnd, "ntfy Pager — receive-only client (no sending)", lx, cy, dlgW-2*lx, 20)
	sendMessage(title, wmSetFont, 0, uintptr(settingsBold))
	cy += 32

	newStaticText(hwnd, "Topics (one per line):", lx, cy+4, lw, 18)
	st.controls[idcTopics] = newEdit(hwnd, strings.Join(conf.Topics, "\r\n"), fx, cy, fw, 90, idcTopics, true)
	cy += 100

	newStaticText(hwnd, "Base URL:", lx, cy+4, lw, 18)
	st.controls[idcBaseURL] = newEdit(hwnd, conf.BaseURL, fx, cy, fw, 24, idcBaseURL, false)
	cy += 34

	newStaticText(hwnd, "User (optional):", lx, cy+4, lw, 18)
	st.controls[idcUser] = newEdit(hwnd, conf.User, fx, cy, fw, 24, idcUser, false)
	cy += 34

	newStaticText(hwnd, "Token (optional):", lx, cy+4, lw, 18)
	st.controls[idcToken] = newEdit(hwnd, conf.Token, fx, cy, fw, 24, idcToken, false)
	cy += 34

	newStaticText(hwnd, "Since:", lx, cy+4, lw, 18)
	st.controls[idcSince] = newEdit(hwnd, conf.Since, fx, cy, fw, 24, idcSince, false)
	cy += 34

	newStaticText(hwnd, "Min priority:", lx, cy+4, lw, 18)
	prioCombo := newButton(hwnd, "", fx, cy, 120, 24, idcPriority, cbDropDownList)
	for _, p := range []string{"any", "1", "2", "3", "4", "5"} {
		sendMessage(prioCombo, cbAddString, 0, uintptr(unsafe.Pointer(utf16ptr(p))))
	}
	idx := 0
	switch conf.FilterPriority {
	case "1":
		idx = 1
	case "2":
		idx = 2
	case "3":
		idx = 3
	case "4":
		idx = 4
	case "5":
		idx = 5
	}
	sendMessage(prioCombo, cbSetCurSel, uintptr(idx), 0)
	st.controls[idcPriority] = prioCombo
	cy += 40

	// notification mode
	newStaticText(hwnd, "Notifications:", lx, cy+4, lw, 18)
	rbTemp := newButton(hwnd, "Temporary (auto-hide after N sec)", fx, cy, fw, 22, idcModeTemp, bsRadio)
	rbSticky := newButton(hwnd, "Sticky (until closed)", fx, cy+26, fw, 22, idcModeSticky, bsRadio)
	if conf.isSticky() {
		sendMessage(rbSticky, bmSetCheck, 1, 0)
	} else {
		sendMessage(rbTemp, bmSetCheck, 1, 0)
	}
	st.controls[idcModeTemp] = rbTemp
	st.controls[idcModeSticky] = rbSticky
	cy += 58

	newStaticText(hwnd, "Auto-hide after (sec):", lx, cy+4, lw+30, 18)
	durEdit := newEdit(hwnd, strconv.Itoa(conf.Notify.Duration), fx+150, cy, 60, 24, idcDuration, false)
	st.controls[idcDuration] = durEdit
	cy += 36

	cbTopmost := newButton(hwnd, "Show above all windows", fx, cy, fw, 22, idcTopmost, bsCheckbox)
	if conf.isTopmost() {
		sendMessage(cbTopmost, bmSetCheck, 1, 0)
	}
	st.controls[idcTopmost] = cbTopmost
	cy += 40

	status := newStaticText(hwnd, "This pager only receives messages.", lx, cy, dlgW-2*lx, 18)
	sendMessage(status, wmSetFont, 0, uintptr(settingsFont))
	st.controls[idcStatus] = status
	cy += 30

	btnY := dlgH - 46
	newButton(hwnd, "Save & Apply", dlgW-3*130-30, btnY, 120, 30, idcSave, bsPushbutton|bsDefbutton)
	newButton(hwnd, "Close", dlgW-2*130-20, btnY, 110, 30, idcCancel, bsPushbutton)
	newButton(hwnd, "Exit Pager", dlgW-130, btnY, 110, 30, idcQuit, bsPushbutton)

	settingsOpen = st
	showWindow(hwnd, swShow)
	updateWindow(hwnd)
	setForeground(hwnd)
}

const bsDefbutton = 0x0001

func (st *settingsState) control(id int) windows.HWND {
	st.mu.Lock()
	defer st.mu.Unlock()
	h := st.controls[id]
	if h == 0 {
		h = getDlgItem(st.hwnd, id)
		st.controls[id] = h
	}
	return h
}

func settingsWndProc(hwnd windows.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	settingsMu.Lock()
	st := settingsOpen
	settingsMu.Unlock()

	switch msg {
	case wmAppSettings:
		if st != nil {
			showWindow(hwnd, swRestore)
			setForeground(hwnd)
		}
		return 0

	case wmCommand:
		id := int(wParam & 0xFFFF)
		notifyCode := wParam >> 16
		if st == nil {
			return 0
		}
		switch id {
		case idcSave:
			if notifyCode == bnClicked || notifyCode == 0 {
				saveSettings(st)
			}
			return 0
		case idcCancel:
			closeSettings(hwnd)
			return 0
		case idcQuit:
			closeSettings(hwnd)
			st.app.requestQuit()
			return 0
		}

	case wmClose:
		closeSettings(hwnd)
		return 0

	case wmDestroy:
		settingsMu.Lock()
		if settingsOpen != nil && settingsOpen.hwnd == hwnd {
			settingsOpen = nil
		}
		settingsMu.Unlock()
		return 0

	case wmEraseBkgnd:
		var rc rectStruct
		procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&rc)))
		procFillRect.Call(lParam, uintptr(unsafe.Pointer(&rc)), uintptr(clrBtnFill))
		return 1
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func closeSettings(hwnd windows.HWND) {
	destroyWindow(hwnd)
}

func saveSettings(st *settingsState) {
	app := st.app
	conf := app.config()

	topicsRaw := getEditText(st.control(idcTopics))
	var topics []string
	for _, line := range strings.Split(topicsRaw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		for _, t := range strings.Split(line, ",") {
			t = strings.TrimSpace(t)
			if t != "" {
				topics = append(topics, t)
			}
		}
	}
	conf.Topics = topics
	conf.BaseURL = strings.TrimSpace(getEditText(st.control(idcBaseURL)))
	conf.User = strings.TrimSpace(getEditText(st.control(idcUser)))
	conf.Token = strings.TrimSpace(getEditText(st.control(idcToken)))
	conf.Since = strings.TrimSpace(getEditText(st.control(idcSince)))

prioLoop:
	for i, p := range []string{"any", "1", "2", "3", "4", "5"} {
		if int(sendMessage(st.control(idcPriority), cbGetCurSel, 0, 0)) == i {
			if p == "any" {
				conf.FilterPriority = ""
			} else {
				conf.FilterPriority = p
			}
			break prioLoop
		}
	}

	if sendMessage(st.control(idcModeSticky), bmGetCheck, 0, 0) == 1 {
		conf.Notify.Mode = NotifyModeSticky
	} else {
		conf.Notify.Mode = NotifyModeTemp
	}
	if d, err := strconv.Atoi(strings.TrimSpace(getEditText(st.control(idcDuration)))); err == nil {
		conf.Notify.Duration = d
	}
	topmost := sendMessage(st.control(idcTopmost), bmGetCheck, 0, 0) == 1
	conf.Notify.Topmost = &topmost
	conf.normalize()

	if err := app.saveConfig(); err != nil {
		setEditText(st.control(idcStatus), "Error saving config: "+err.Error())
		return
	}
	setEditText(st.control(idcStatus), "Saved. Listening to: "+strings.Join(conf.Topics, ", "))
	// re-establish subscriptions with the new topics/credentials
	select {
	case app.reconnectCh <- struct{}{}:
	default:
	}
}

// setForeground brings a window to the foreground
func setForeground(hwnd windows.HWND) {
	procSetForegroundWindow.Call(uintptr(hwnd))
}

func getDlgItem(hwnd windows.HWND, id int) windows.HWND {
	ret, _, _ := procGetDlgItem.Call(uintptr(hwnd), uintptr(id))
	return windows.HWND(ret)
}
