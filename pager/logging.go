package main

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"heckel.io/ntfy/v2/log"
)

// guiWriter is an io.Writer that tees log output: everything goes to the log
// file, and lines containing "STATUS:" update the connection status shown in
// the GUI (tray tooltip + pager.status.txt). This lets us hook into the ntfy
// log package without needing any private APIs.
type guiWriter struct {
	file io.Writer
	mu   sync.Mutex
}

func (w *guiWriter) Write(p []byte) (int, error) {
	line := string(p)
	if i := indexStr(line, "STATUS:"); i >= 0 {
		setStatusGUI(oneLine(line[i+len("STATUS:"):]))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.file.Write(p)
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// setStatusGUI updates lastStatus/status file without re-entering the logger
// (setStatus logs, which would recurse through guiWriter).
func setStatusGUI(msg string) {
	if msg == "" {
		return
	}
	statusMu.Lock()
	defer statusMu.Unlock()
	if msg == lastStatus {
		return
	}
	lastStatus = msg
	if statusFile != "" {
		_ = os.WriteFile(statusFile, []byte(time.Now().Format(time.RFC3339)+"  "+msg+"\n"), 0600)
	}
}

// setupLogging writes a log file next to the config file (%APPDATA%\ntfy\pager.log)
// so the user can see whether the app started, which config it loaded, and why a
// subscription may be failing.
func setupLogging(confPath string) *os.File {
	logFilename := filepath.Join(filepath.Dir(confPath), "pager.log")
	f, err := os.OpenFile(logFilename, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		// Fall back to temp dir if the config dir is not writable
		logFilename = filepath.Join(os.TempDir(), "ntfy-pager.log")
		f, err = os.OpenFile(logFilename, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return nil
		}
	}
	log.SetOutput(&guiWriter{file: f})
	log.Info("=== ntfy-pager starting, config: %s, log: %s ===", confPath, logFilename)
	return f
}
