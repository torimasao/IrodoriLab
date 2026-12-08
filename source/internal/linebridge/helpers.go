package linebridge

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// AutoCommentMarker tells CODE27 proxy prompts not to run external web search again.
const AutoCommentMarker = "[CODE27 Companion action: shared-comment]"

var bearerMaskRe = regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._\-+/=]+`)

func CleanLogText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = bearerMaskRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > 300 {
		return string(r[:300]) + "..."
	}
	return s
}

func isLocalHost(s string) bool {
	if strings.EqualFold(s, "localhost") {
		return true
	}
	ip := net.ParseIP(s)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// ValidateURL validates base URLs for local CODE27 endpoints (http allowed on LAN/loopback when allowLocalHTTP=true).
func ValidateURL(s string, allowLocalHTTP bool) error {
	u, e := url.Parse(strings.TrimSpace(s))
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid base URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (allowLocalHTTP || isLocalHost(u.Hostname()))) {
		return errors.New("use HTTPS; HTTP is allowed only for local endpoints")
	}
	return nil
}

func AtomicWrite(path string, b []byte) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".save-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_ = f.Chmod(0600)
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, path)
}

func safeHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     60 * time.Second,
	}
}

func WMOJapanese(code int) string {
	switch code {
	case 0:
		return "快晴"
	case 1:
		return "おおむね晴れ"
	case 2:
		return "一部曇り"
	case 3:
		return "曇り"
	case 45, 48:
		return "霧"
	case 51, 53, 55:
		return "霧雨"
	case 56, 57:
		return "着氷性の霧雨"
	case 61, 63, 65:
		return "雨"
	case 66, 67:
		return "凍る雨"
	case 71, 73, 75, 77:
		return "雪"
	case 80, 81, 82:
		return "にわか雨"
	case 85, 86:
		return "にわか雪"
	case 95:
		return "雷雨"
	case 96, 99:
		return "雷雨・ひょう"
	default:
		return fmt.Sprintf("不明 (WMO %d)", code)
	}
}
