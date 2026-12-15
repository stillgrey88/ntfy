//go:build windows

package main

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"heckel.io/ntfy/v2/log"
)

// wininet downloader: uses the Windows system HTTP stack so corporate proxies,
// TLS and auth headers behave exactly like in a browser.

var (
	wininet = windows.NewLazySystemDLL("wininet.dll")

	procInternetOpenW       = wininet.NewProc("InternetOpenW")
	procInternetConnectW    = wininet.NewProc("InternetConnectW")
	procHTTPOpenRequestW    = wininet.NewProc("HttpOpenRequestW")
	procHTTPSendRequestW    = wininet.NewProc("HttpSendRequestW")
	procHTTPQueryInfoW      = wininet.NewProc("HttpQueryInfoW")
	procInternetReadFile    = wininet.NewProc("InternetReadFile")
	procInternetCloseHandle = wininet.NewProc("InternetCloseHandle")
)

const (
	internetOpenFlagDirectAccess = 0x00000001
	internetInvalidPort          = ^uint16(0) // INTERNET_INVALID_PORT_NUMBER? use scheme default
	internetFlagNoCache          = 0x00400000
	userAgent                    = "ntfy-pager/1.0"
)

type inetURL struct {
	scheme, host, path string
	port               uint16
}

func parseInetURL(raw string) (*inetURL, error) {
	// minimal split; ntfy attachment/click URLs are always http(s)
	lower := strings.ToLower(raw)
	var u inetURL
	switch {
	case strings.HasPrefix(lower, "https://"):
		u.scheme, u.port = "https", 443
		raw = raw[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		u.scheme, u.port = "http", 80
		raw = raw[len("http://"):]
	default:
		return nil, errors.New("неподдерживаемая схема URL (ожидается http/https)")
	}
	if i := strings.IndexByte(raw, '/'); i >= 0 {
		u.host, u.path = raw[:i], raw[i:]
	} else {
		u.host, u.path = raw, "/"
	}
	if j := strings.IndexByte(u.host, ':') >= 0; true {
		if k := strings.IndexByte(u.host, ':'); k >= 0 {
			u.host = u.host[:k]
		}
	}
	if u.host == "" {
		return nil, errors.New("пустой хост в URL")
	}
	return &u, nil
}

// wininetGet performs GET url with optional extra headers ("A: b\r\nC: d") and
// streams the body into dst. Returns the HTTP status code.
func wininetGet(url string, headers string, dst io.Writer) (int, error) {
	u, err := parseInetURL(url)
	if err != nil {
		return 0, err
	}
	hSession, _, lastErr := procInternetOpenW.Call(
		0, // INTERNET_OPEN_TYPE_PRECONFIG
		0, 0,
		uintptr(unsafe.Pointer(utf16ptr(userAgent))),
		0)
	if hSession == 0 {
		return 0, NewWininetError("InternetOpen", lastErr)
	}
	defer procInternetCloseHandle.Call(hSession)

	hConnect, _, lastErr := procInternetConnectW.Call(
		hSession,
		uintptr(unsafe.Pointer(utf16ptr(u.host))),
		uintptr(u.port),
		0, 0, // username, password
		3, // INTERNET_SERVICE_HTTP
		0, 0)
	if hConnect == 0 {
		return 0, NewWininetError("InternetConnect", lastErr)
	}
	defer procInternetCloseHandle.Call(hConnect)

	hReq, _, lastErr := procHTTPOpenRequestW.Call(
		hConnect,
		uintptr(unsafe.Pointer(utf16ptr("GET"))),
		uintptr(unsafe.Pointer(utf16ptr(u.path))),
		0, // version: HTTP/1.1 default
		0, 0,
		internetFlagNoCache,
		0)
	if hReq == 0 {
		return 0, NewWininetError("HttpOpenRequest", lastErr)
	}
	defer procInternetCloseHandle.Call(hReq)

	var hdrPtr uintptr
	if headers != "" {
		hdrPtr = uintptr(unsafe.Pointer(utf16ptr(headers)))
	}
	ret, _, lastErr := procHTTPSendRequestW.Call(hReq, hdrPtr, 0, 0, 0)
	if ret == 0 {
		return 0, NewWininetError("HttpSendRequest", lastErr)
	}

	var statusCode uint32
	var size uint32
	procHTTPQueryInfoW.Call(hReq, 0x13 /*HTTP_QUERY_STATUS_CODE|HTTP_QUERY_FLAG_NUMBER*/,
		uintptr(unsafe.Pointer(&statusCode)), uintptr(unsafe.Pointer(&size)), 0)

	buf := make([]byte, 64*1024)
	for {
		var read uint32
		ret, _, lastErr := procInternetReadFile.Call(hReq, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&read)))
		if ret == 0 {
			return int(statusCode), NewWininetError("InternetReadFile", lastErr)
		}
		if read == 0 {
			break
		}
		if _, err := dst.Write(buf[:read]); err != nil {
			return int(statusCode), err
		}
	}
	if statusCode != 0 && statusCode != 200 {
		return int(statusCode), errors.New("HTTP " + itoa(int(statusCode)))
	}
	return int(statusCode), nil
}

// WininetError wraps a wininet failure with the API name and error code
type WininetError struct {
	API string
	Err error
}

func (e *WininetError) Error() string {
	code := 0
	if errno, ok := e.Err.(windows.Errno); ok {
		code = int(errno)
	}
	return e.API + ": ошибка WinINet (код " + itoa(code) + ")"
}

// NewWininetError builds a WininetError from the syscall return error
func NewWininetError(api string, err error) error {
	return &WininetError{API: api, Err: err}
}

// downloadFile saves an attachment to the user's Downloads folder. It tries
// Go's net/http first (respects system CA store on Windows), then falls back
// to WinINet (system proxy/browser behavior).
func downloadFile(url, name string, conf *Config) (string, error) {
	dir, err := downloadDir()
	if err != nil {
		return "", err
	}
	if name == "" {
		name = "ntfy-attachment-" + time.Now().Format("20060102-150405")
	}
	name = filepathBase(strings.ReplaceAll(name, "\\", "/"))
	dest := dir + string(os.PathSeparator) + name
	if _, err := os.Stat(dest); err == nil {
		ext := filepathExt(name)
		dest = dir + string(os.PathSeparator) + strings.TrimSuffix(name, ext) + "-" + time.Now().Format("150405") + ext
	}

	err1 := goDownload(url, dest, conf)
	if err1 == nil {
		return dest, nil
	}
	log.Debug("net/http download failed (%s), retrying via WinINet", err1.Error())
	err2 := wininetDownload(url, dest, conf)
	if err2 == nil {
		return dest, nil
	}
	return "", errors.New(err1.Error() + "; WinINet: " + err2.Error())
}

func goDownload(url, dest string, conf *Config) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	applyAuth(req, conf)
	httpClient := &http.Client{Timeout: 10 * time.Minute}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("HTTP " + itoa(resp.StatusCode))
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

func wininetDownload(url, dest string, conf *Config) error {
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = wininetGet(url, authHeaders(conf), f)
	if err != nil {
		os.Remove(dest)
	}
	return err
}

func applyAuth(req *http.Request, conf *Config) {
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
}

func authHeaders(conf *Config) string {
	if conf.Token != "" {
		return "Authorization: Bearer " + conf.Token + "\r\n"
	}
	if conf.User != "" {
		return "Authorization: Basic " + basicAuthBase64(conf.User) + "\r\n"
	}
	return ""
}

func basicAuthBase64(user string) string {
	parts := strings.SplitN(user, ":", 2)
	pass := ""
	if len(parts) == 2 {
		pass = parts[1]
	}
	return base64.StdEncoding.EncodeToString([]byte(parts[0] + ":" + pass))
}

func downloadDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	d := home + string(os.PathSeparator) + "Downloads"
	if err := os.MkdirAll(d, 0700); err != nil {
		return "", err
	}
	return d, nil
}

func filepathBase(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if p == "" || p == "." {
		return "attachment"
	}
	return p
}

func filepathExt(p string) string {
	if i := strings.LastIndexByte(p, '.'); i >= 0 && !strings.ContainsAny(p[i:], "/\\") {
		return p[i:]
	}
	return ""
}
