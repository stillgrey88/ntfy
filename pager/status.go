package main

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"heckel.io/ntfy/v2/client"
	"heckel.io/ntfy/v2/log"
)

// statusNotifyCh carries connection-status messages (errors, warnings, info)
// into the notification dispatcher so they pop up like normal notifications.
var statusNotifyCh = make(chan *client.Message, 4)

var (
	statusMu    sync.Mutex
	lastStatus  string
	statusFile  string // %APPDATA%\ntfy\pager.status.txt
)

// setStatus records the latest connection state: it updates the in-memory
// status, writes a small status file next to the config (so the user can
// always check "did it connect?") and logs it.
func setStatus(msg string) {
	msg = strings.TrimSpace(oneLine(msg))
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
	log.Info("STATUS: %s", msg)
}

// currentStatus returns the last recorded status line
func currentStatus() string {
	statusMu.Lock()
	defer statusMu.Unlock()
	return lastStatus
}

// oneLine collapses newlines/tabs for log/status output
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s)), " ")
}

// newStatusMessage wraps a status/error string as a pseudo-message for display
func newStatusMessage(text string) *client.Message {
	return &client.Message{
		Event:   client.MessageEvent,
		Time:    time.Now().Unix(),
		Topic:   "ntfy-pager",
		Title:   "ntfy Pager — статус",
		Message: oneLine(text),
		Priority: 3,
	}
}

// normalizeConfig accepts both our own keys and ntfy-app style keys
// (default-host / default-token / poll), so configs copied from other docs work too.
func normalizeConfig(b []byte, c *Config) {
	lines := strings.Split(string(b), "\n")
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		kv := strings.SplitN(t, ":", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		val := strings.Trim(strings.TrimSpace(kv[1]), `"'`)
		switch key {
		case "default-host":
			if c.BaseURL == "" && val != "" {
				c.BaseURL = val
			}
		case "default-token":
			if c.Token == "" && val != "" {
				c.Token = val
			}
		case "default-user":
			if c.User == "" && val != "" {
				c.User = val
			}
		case "poll":
			if val == "all" || val == "latest" {
				if c.Since == "" {
					c.Since = val
				}
			}
		case "notification":
			if val == NotifyModeTemp || val == NotifyModeSticky {
				c.Notify.Mode = val
			}
		case "duration":
			var d int
			if _, err := fmt.Sscanf(val, "%d", &d); err == nil && d > 0 {
				c.Notify.Duration = d
			}
		case "topmost":
			v := val == "true" || val == "1" || val == "yes"
			c.Notify.Topmost = &v
		}
	}
}

// loadConfigFileNormalized loads YAML then applies alias-key normalization
func loadConfigFileNormalized(filename string) (*Config, error) {
	c := newDefaultConfig()
	b, err := os.ReadFile(filename)
	if os.IsNotExist(err) {
		return c, nil
	} else if err != nil {
		return nil, err
	}
	if err := yamlUnmarshal(b, c); err != nil {
		return nil, err
	}
	normalizeConfig(b, c)
	c.normalize()
	return c, nil
}

// buildSubscribeOptions turns the config into ntfy client subscribe options.
// NOTE: we deliberately do NOT send since=all: with a long message backlog on
// the server that would flood the pager with old messages, and some servers /
// proxies mishandle very long-lived SSE streams started with since=all. The
// default (last 12 hours) is used instead; messages older than the moment the
// subscription was established are filtered out client-side (see runSubscription).
func buildSubscribeOptions(conf *Config) []client.SubscribeOption {
	var options []client.SubscribeOption
	// CRITICAL: the ntfy server treats a stream without an explicit since= as
	// "return up to 12h of history first" (see docs.ntfy.sh/subscribe). Those
	// backlogged messages are then filtered out client-side in runSubscription.
	// Omitting since= entirely makes the pager look like it "never receives
	// anything" on topics with a backlog, because the live message is stuck
	// behind the whole history and/or skipped by the pager filter logic.
	options = append(options, client.WithSinceUnixTime(time.Now().Unix()-5))
	if conf.Token != "" {
		options = append(options, client.WithBearerAuth(conf.Token))
	} else if conf.User != "" {
		parts := strings.SplitN(conf.User, ":", 2)
		if len(parts) == 2 {
			options = append(options, client.WithBasicAuth(parts[0], parts[1]))
		} else {
			options = append(options, client.WithBasicAuth(parts[0], ""))
		}
	}
	if minPrio := conf.priorityMin(); minPrio > 0 {
		options = append(options, client.WithFilter("priority", fmt.Sprintf("%d", minPrio)))
	}
	return options
}

// expandTopicURL resolves a short topic name against the configured base URL
// (mirrors the logic of the ntfy client's internal expandTopicURL, read path only)
func expandTopicURL(baseURL, topic string) (string, error) {
	if strings.HasPrefix(topic, "http://") || strings.HasPrefix(topic, "https://") {
		return strings.TrimSuffix(topic, "/") + "", nil
	}
	base := strings.TrimSuffix(baseURL, "/")
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("invalid base-url %s: %s", baseURL, err.Error())
	}
	if u.Host == "" {
		// allow bare hostnames like "example.com" or "localhost:8080"
		u, err = url.Parse("https://" + base)
		if err != nil || u.Host == "" {
			return "", fmt.Errorf("invalid server address %s", baseURL)
		}
	}
	return fmt.Sprintf("%s://%s/%s", u.Scheme, u.Host, topic), nil
}

// describeError maps common failure patterns to human-readable Russian hints
func describeError(topicURL string, err error) string {
	s := err.Error()
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "no such host"):
		return fmt.Sprintf("Не удалось разрешить имя хоста в URL %s. Проверьте адрес сервера и DNS.", topicURL)
	case strings.Contains(low, "x509"), strings.Contains(low, "certificate"):
		return fmt.Sprintf("Ошибка TLS-сертификата при подключении к %s: %s", topicURL, s)
	case strings.Contains(low, "unauthorized"), strings.Contains(low, "forbidden"),
		strings.Contains(low, "401"), strings.Contains(low, "403"):
		return fmt.Sprintf("Сервер отклонил авторизацию для %s. Проверьте token/user: %s", topicURL, s)
	case strings.Contains(low, "connection refused"):
		return fmt.Sprintf("Подключение к %s отвергнуто сервером. Сервер запущен? Порт открыт?", topicURL)
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline"):
		return fmt.Sprintf("Таймаут подключения к %s. Проверьте доступность сервера и брандмауэр.", topicURL)
	}
	return fmt.Sprintf("Ошибка подписки на %s: %s", topicURL, s)
}

// precheckConnection does a short poll=1 request for every configured topic and
// reports the result via status popups / log / pager.status.txt. It never blocks
// the app: on success we simply proceed to the real SSE subscription.
func precheckConnection(app *App, conf *Config) {
	client0 := client.New(client.NewConfig())
	_ = client0 // (we use raw HTTP here to get precise error text)
	for _, topic := range conf.Topics {
		topicURL, err := expandTopicURL(conf.BaseURL, topic)
		if err != nil {
			pushStatus(fmt.Sprintf("Конфигурация: %s", err.Error()))
			continue
		}
		err = pollOnce(topicURL, conf)
		if err != nil {
			desc := describeError(topicURL, err)
			pushStatus(desc)
			log.Warn("%s", desc)
			continue
		}
		setStatus(fmt.Sprintf("Соединение с сервером установлено, топик %s доступен. Ожидаю сообщения…", topicURL))
		log.Info("Precheck OK for %s", topicURL)
	}
}

func pushStatus(text string) {
	select {
	case statusNotifyCh <- newStatusMessage(text):
	default:
	}
}

// authMode describes the configured auth for logging (never prints secrets)
func authMode(conf *Config) string {
	if conf.Token != "" {
		return "token"
	}
	if conf.User != "" {
		return "user/password"
	}
	return "none"
}

// validateConfig checks the config for obvious problems and returns a
// human-readable Russian error if something is wrong.
func validateConfig(conf *Config) error {
	for _, topic := range conf.Topics {
		if _, err := expandTopicURL(conf.BaseURL, topic); err != nil {
			return fmt.Errorf("Конфигурация некорректна: %s", err.Error())
		}
	}
	return nil
}

// pollOnce performs GET <topicURL>/json?poll=1&since=all with auth; any non-200
// response body is returned as an error (this is exactly how the official ntfy
// docs suggest verifying credentials).
func pollOnce(topicURL string, conf *Config) error {
	u := strings.TrimSuffix(topicURL, "/") + "/json?poll=1&since=all"
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return err
	}
	if conf.Token != "" {
		req.Header.Set("Authorization", "Bearer "+conf.Token)
	} else if conf.User != "" {
		parts := strings.SplitN(conf.User, ":", 2)
		pass := ""
		if len(parts) == 2 {
			pass = parts[1]
		}
		req.SetBasicAuth(parts[0], pass)
	}
	httpClient := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := readAllLimit(resp.Body, 4096)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, oneLine(string(b)))
	}
	return nil
}

func readAllLimit(r interface{ Read([]byte) (int, error) }, limit int64) ([]byte, error) {
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 1024)
	for int64(len(buf)) < limit {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return buf, nil
}

// initLogging wires up file logging + status file; called once from main
func initLogging(confPath string) {
	dir := filepath.Dir(confPath)
	if err := os.MkdirAll(dir, 0700); err == nil {
		statusFile = filepath.Join(dir, "pager.status.txt")
	}
	f := setupLogging(confPath)
	if f != nil {
		log.Info("Лог-файл: %s. Статус-файл: %s", f.Name(), statusFile)
	}
}
