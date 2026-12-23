// ntfy-pager is a Windows client application built on top of the ntfy sources
// (heckel.io/ntfy/v2/client) that works in receive-only mode, like a pager:
// it subscribes to one or more ntfy topics and shows popup notifications for
// every incoming message. There is NO way to write/send a message from this
// app — only the read path (GET topic/json, SSE) of the ntfy client package
// is used.
//
// Popup notifications are configurable:
//   - temp:   temporary toast that disappears after --notify-duration seconds
//   - sticky: stays on screen until the user closes it
//   - topmost: shown above all windows (default), can be turned off
//
// Build (from the repo root):
//
//	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath \
//	  -ldflags "-s -w -H windowsgui" -o dist/ntfy-pager.exe ./pager
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"heckel.io/ntfy/v2/client"
	"heckel.io/ntfy/v2/log"
)

const (
	appName        = "ntfy Pager"
	maxQueueLength = 10 // max pending notifications; older ones are dropped
)

func main() {
	log.SetLevel(log.InfoLevel)

	configFilename := flag.String("config", "", `config file (default: %APPDATA%\ntfy\pager.yml)`)
	baseURL := flag.String("base-url", "", "ntfy server base URL (overrides config)")
	topicsFlag := stringList{}
	flag.Var(&topicsFlag, "topic", "topic to subscribe to, repeatable (e.g. mytopic or host/topic)")
	user := flag.String("user", "", "username[:password] to authenticate against the server")
	token := flag.String("token", "", "access token to authenticate against the server")
	since := flag.String("since", "", "return events since SINCE (Unix timestamp, duration, or all)")
	prioFilter := flag.String("priority", "", "only show messages with priority >= this (min/low/default/high/urgent)")
	notifyMode := flag.String("notify-mode", "", "notification display mode: temp (temporary) or sticky (until closed)")
	notifyDuration := flag.Int("notify-duration", 0, "seconds a temporary notification stays on screen (mode=temp)")
	notifyTopmost := flag.String("notify-topmost", "", "show notifications above all windows: true or false")
	showSettings := flag.Bool("settings", false, "open the settings window on startup")
	flag.Parse()

	// Load config file (missing file is fine)
	filename := *configFilename
	if filename == "" {
		filename = defaultConfigFilename()
	}
	conf, err := loadConfigFileNormalized(filename)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ntfy-pager: cannot load config %s: %s\n", filename, err)
		os.Exit(1)
	}

	// Wire up file logging immediately so every later step is traceable
	initLogging(filename)
	log.Info("Loaded config from %s (base-url=%s, topics=%v, auth=%s)", filename, conf.BaseURL, conf.Topics, authMode(conf))

	// Command line overrides
	if *baseURL != "" {
		conf.BaseURL = *baseURL
	}
	if len(topicsFlag) > 0 {
		conf.Topics = topicsFlag
	}
	if *user != "" {
		conf.User, conf.Token = *user, ""
	}
	if *token != "" {
		conf.Token, conf.User = *token, ""
	}
	if *since != "" {
		conf.Since = *since
	}
	if *prioFilter != "" {
		conf.FilterPriority = *prioFilter
	}
	if *notifyMode != "" {
		conf.Notify.Mode = strings.ToLower(*notifyMode)
	}
	if *notifyDuration > 0 {
		conf.Notify.Duration = *notifyDuration
	}
	switch strings.ToLower(*notifyTopmost) {
	case "true", "1":
		t := true
		conf.Notify.Topmost = &t
	case "false", "0":
		f := false
		conf.Notify.Topmost = &f
	}
	conf.normalize()

	if len(conf.Topics) == 0 {
		// No topics configured: open the settings window so the user can enter them
		pushStatus("Конфигурация: топики не заданы. Открываю окно настроек…")
		log.Warn("No topics configured, opening settings window")
		*showSettings = true
		conf.Topics = []string{"example"} // placeholder until configured
	} else if err := validateConfig(conf); err != nil {
		pushStatus(err.Error())
		log.Warn("%s", err.Error())
	}

	app := &App{
		conf:           conf,
		configFilename: filename,
		notifyCh:       make(chan *client.Message, maxQueueLength),
		reconnectCh:    make(chan struct{}, 1),
	}

	// The main goroutine is the GUI thread: it owns all Win32 windows and pumps
	// their messages. It must run on the main OS thread (required on Windows).
	runtime.LockOSThread()

	// System tray icon: created on the GUI thread before the message loop starts,
	// so the user always has a visible affordance (settings / test / quit menu).
	startTrayIcon(app)
	go trayRefreshLoop()

	// Everything else runs in worker goroutines, so we never block here.
	go func() {
		if *showSettings {
			openSettingsDialog(app)
		}
		app.notificationDispatcher()
	}()
	go app.subscriptionLoop()

	runGUIMainLoop(app) // returns when the app should exit
}

// App holds the application state shared between the subscription loop,
// the notification queue and the settings dialog
type App struct {
	conf           *Config
	configFilename string

	notifyCh    chan *client.Message // messages queued for display
	reconnectCh chan struct{}        // signal to re-establish subscriptions

	mu           sync.Mutex
	visibleCount int
}

func (a *App) config() *Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conf
}

// saveConfig persists the current configuration to disk
func (a *App) saveConfig() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conf.save(a.configFilename)
}

// notify enqueues a message for popup display; if the queue is full, the oldest
// pending notification is dropped
func (a *App) notify(m *client.Message) {
	select {
	case a.notifyCh <- m:
	default:
		select {
		case <-a.notifyCh: // drop oldest
		default:
		}
		select {
		case a.notifyCh <- m:
		default:
		}
	}
}

// subscriptionLoop keeps exactly one active set of subscriptions running,
// reconnecting whenever the config changes (or the underlying client loses
// its connection — the ntfy client itself retries internally)
func (a *App) subscriptionLoop() {
	first := true
	for {
		conf := a.config()
		if first && len(conf.Topics) > 0 {
			precheckConnection(a, conf) // shows status popups: connected / why not
		}
		first = false
		if err := a.runSubscription(); err != nil {
			desc := describeError(conf.BaseURL, err)
			pushStatus(desc)
			log.Warn("STATUS: %s", desc)
		}
		select {
		case <-a.reconnectCh:
			log.Debug("Reconnecting due to config change")
		case <-time.After(3 * time.Second):
			// runSubscription returned unexpectedly, retry with backoff
		}
	}
}

func (a *App) runSubscription() error {
	conf := a.config()

	// Reuse the ntfy client for the actual SSE subscription (read path only).
	// We always pass fully expanded topic URLs so there is no ambiguity in
	// default-host handling.
	nc := client.NewConfig()
	cl := client.New(nc)

	options := buildSubscribeOptions(conf)

	var urls []string
	for _, topic := range conf.Topics {
		topicURL, err := expandTopicURL(conf.BaseURL, topic)
		if err != nil {
			return err
		}
		urls = append(urls, topicURL)
	}

	// Pager semantics: only messages published while the app is running should
	// pop up. The server's default since= window returns up to 12h of history
	// when the stream opens; we skip everything older than the moment the
	// subscription was established (small clock-skew tolerance included).
	subStart := time.Now().Unix() - 5

	for i, topic := range conf.Topics {
		if _, err := cl.Subscribe(urls[i], options...); err != nil {
			return fmt.Errorf("topic %q: %s", topic, err.Error())
		}
		log.Info("STATUS: Подписка активна: %s (режим пейджера, только приём)", urls[i])
	}

	prioMin := conf.priorityMin()
	for {
		select {
		case <-a.reconnectCh:
			return nil // config changed -> reconnect handled by subscriptionLoop
		case m := <-cl.Messages:
			if m.Event != client.MessageEvent {
				continue
			}
			if prioMin > 0 && m.Priority < prioMin {
				continue // in case the server does not support the priority filter
			}
			if m.Time > 0 && m.Time < subStart {
				log.Info("Пропущено старое сообщение [%s] t=%d (до запуска подписки)", m.Topic, m.Time)
				continue
			}
			log.Info("Message received [%s]: %s %s", m.Topic, m.Title, m.Message)
			a.notify(m)
		}
	}
}

// notificationDispatcher serializes popups: at most one notification window is
// visible at a time; the next one is shown once the current one was closed or
// timed out
func (a *App) notificationDispatcher() {
	for {
		// Prefer real messages, but also drain status popups
		select {
		case m := <-a.notifyCh:
			a.showPopup(m)
		case m := <-statusNotifyCh:
			a.showPopup(m)
		}
	}
}

func (a *App) showPopup(m *client.Message) {
	conf := a.config()
	a.addVisible(1)
	done := displayNotification(m, conf)
	<-done
	a.addVisible(-1)
}

func (a *App) addVisible(delta int) {
	a.mu.Lock()
	a.visibleCount += delta
	a.mu.Unlock()
}

// requestQuit asks the app to shut down (called from the tray menu / settings window)
func (a *App) requestQuit() {
	log.Info("Quitting ntfy-pager")
	closePopupWindows()
	postMainLoopQuit()
}

// configPath returns the directory of the config file (for logging purposes)
func (a *App) configPath() string {
	return filepath.Clean(a.configFilename)
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }
