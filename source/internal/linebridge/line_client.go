package linebridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"irodori-lab/internal/codie"
)

// LineAPIError represents an HTTP error returned by the LINE Messaging API without leaking credentials.
type LineAPIError struct {
	Status  int
	Message string
}

func (e *LineAPIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("LINE API HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("LINE API HTTP %d", e.Status)
}

type cachedMember struct {
	name    string
	expires time.Time
}

// LineClient wraps LINE Messaging API v2 HTTP endpoints.
type LineClient struct {
	BaseURL     string
	DataBaseURL string
	HTTP        *http.Client

	mu         sync.Mutex
	members    map[string]cachedMember
	groupNames map[string]cachedMember
}

// NewLineClient returns a LineClient with safe HTTP defaults.
func NewLineClient() *LineClient {
	return &LineClient{
		BaseURL:     "https://api.line.me",
		DataBaseURL: "https://api-data.line.me",
		HTTP: &http.Client{
			Timeout:   20 * time.Second,
			Transport: safeHTTPTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("unexpected redirect from LINE API")
			},
		},
		members:    map[string]cachedMember{},
		groupNames: map[string]cachedMember{},
	}
}

func (c *LineClient) base() string {
	if strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	}
	return "https://api.line.me"
}

func (c *LineClient) dataBase() string {
	if strings.TrimSpace(c.DataBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.DataBaseURL), "/")
	}
	return "https://api-data.line.me"
}

func (c *LineClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// VerifySignature validates the X-Line-Signature header against body using ChannelSecret.
func VerifySignature(body []byte, channelSecret, signatureHeader string) bool {
	channelSecret = strings.TrimSpace(channelSecret)
	signatureHeader = strings.TrimSpace(signatureHeader)
	if channelSecret == "" || signatureHeader == "" {
		return false
	}
	gotMAC, err := base64.StdEncoding.DecodeString(signatureHeader)
	if err != nil || len(gotMAC) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(channelSecret))
	mac.Write(body)
	expectedMAC := mac.Sum(nil)
	return subtle.ConstantTimeCompare(gotMAC, expectedMAC) == 1
}

type lineTextMessage struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func buildTextMessages(text string) ([]lineTextMessage, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("送信メッセージが空です")
	}
	runes := []rune(text)
	const maxPerMsg = 4800
	var out []lineTextMessage
	for len(runes) > 0 && len(out) < 5 {
		take := min(len(runes), maxPerMsg)
		out = append(out, lineTextMessage{
			Type: "text",
			Text: string(runes[:take]),
		})
		runes = runes[take:]
	}
	if len(runes) > 0 && len(out) > 0 {
		last := []rune(out[len(out)-1].Text)
		if len(last) > 3 {
			out[len(out)-1].Text = string(last[:len(last)-3]) + "..."
		}
	}
	return out, nil
}

func (c *LineClient) doJSON(ctx context.Context, method, path, token, retryKey string, payload any, out any) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("LINE チャネルアクセストークンが未設定です")
	}
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base()+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if retryKey != "" {
		req.Header.Set("X-Line-Retry-Key", retryKey)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("LINE API 通信エラー: %s", CleanLogText(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &errBody)
		return &LineAPIError{
			Status:  resp.StatusCode,
			Message: CleanLogText(errBody.Message),
		}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

// PushText sends a Push message to a LINE user, group, or room ID with a UUIDv4 X-Line-Retry-Key.
func (c *LineClient) PushText(ctx context.Context, token, userID, text string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return errors.New("LINE 送信先IDが未設定です")
	}
	msgs, err := buildTextMessages(text)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"to":       userID,
		"messages": msgs,
	}
	return c.doJSON(ctx, "POST", "/v2/bot/message/push", token, codie.UUID(), payload, nil)
}

// ReplyText sends a free Reply message using a webhook replyToken.
func (c *LineClient) ReplyText(ctx context.Context, token, replyToken, text string) error {
	replyToken = strings.TrimSpace(replyToken)
	if replyToken == "" {
		return errors.New("replyToken が空です")
	}
	msgs, err := buildTextMessages(text)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"replyToken": replyToken,
		"messages":   msgs,
	}
	return c.doJSON(ctx, "POST", "/v2/bot/message/reply", token, "", payload, nil)
}

// StartLoading shows the typing/loading indicator in a 1-on-1 chat (best-effort).
func (c *LineClient) StartLoading(ctx context.Context, token, chatID string, seconds int) error {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil
	}
	if seconds < 5 {
		seconds = 5
	}
	if seconds > 60 {
		seconds = 60
	}
	seconds = ((seconds + 4) / 5) * 5
	payload := map[string]any{
		"chatId":         chatID,
		"loadingSeconds": seconds,
	}
	return c.doJSON(ctx, "POST", "/v2/bot/chat/loading/start", token, "", payload, nil)
}

// GetGroupMemberName fetches and caches the display name of a user in a group or room.
func (c *LineClient) GetGroupMemberName(ctx context.Context, token, sourceType, groupOrRoomID, userID string) (string, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(groupOrRoomID) == "" {
		return "", errors.New("missing group/user ID")
	}
	key := sourceType + "|" + groupOrRoomID + "|" + userID
	c.mu.Lock()
	if c.members != nil {
		if m, ok := c.members[key]; ok && time.Now().Before(m.expires) {
			c.mu.Unlock()
			return m.name, nil
		}
	}
	c.mu.Unlock()

	var path string
	switch sourceType {
	case "group":
		path = "/v2/bot/group/" + url.PathEscape(groupOrRoomID) + "/member/" + url.PathEscape(userID)
	case "room":
		path = "/v2/bot/room/" + url.PathEscape(groupOrRoomID) + "/member/" + url.PathEscape(userID)
	default:
		return "", errors.New("unsupported source type")
	}
	var out struct {
		DisplayName string `json:"displayName"`
	}
	if err := c.doJSON(ctx, "GET", path, token, "", nil, &out); err != nil {
		return "", err
	}
	name := strings.TrimSpace(out.DisplayName)
	if name == "" {
		return "", errors.New("empty displayName")
	}
	c.mu.Lock()
	if c.members == nil {
		c.members = map[string]cachedMember{}
	}
	if len(c.members) > 512 {
		c.members = map[string]cachedMember{}
	}
	c.members[key] = cachedMember{name: name, expires: time.Now().Add(time.Hour)}
	c.mu.Unlock()
	return name, nil
}

// GetMessageContent downloads binary media (up to 10 MiB) from LINE Messaging Data API.
func (c *LineClient) GetMessageContent(ctx context.Context, token, messageID string) ([]byte, error) {
	token = strings.TrimSpace(token)
	messageID = strings.TrimSpace(messageID)
	if token == "" {
		return nil, errors.New("LINE チャネルアクセストークンが未設定です")
	}
	if messageID == "" {
		return nil, errors.New("LINE messageId が空です")
	}
	u := c.dataBase() + "/v2/bot/message/" + url.PathEscape(messageID) + "/content"
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("LINE コンテンツ取得通信エラー: %s", CleanLogText(err.Error()))
	}
	defer resp.Body.Close()
	const maxMediaBytes = 10 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMediaBytes {
		return nil, errors.New("LINE 画像サイズが 10 MiB を超えています")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &errBody)
		return nil, &LineAPIError{
			Status:  resp.StatusCode,
			Message: CleanLogText(errBody.Message),
		}
	}
	return raw, nil
}

// GetGroupName fetches and caches the display name of a LINE group via /summary.
func (c *LineClient) GetGroupName(ctx context.Context, token, groupID string) (string, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return "", errors.New("missing groupID")
	}
	c.mu.Lock()
	if c.groupNames != nil {
		if m, ok := c.groupNames[groupID]; ok && time.Now().Before(m.expires) {
			c.mu.Unlock()
			return m.name, nil
		}
	}
	c.mu.Unlock()

	var out struct {
		GroupName string `json:"groupName"`
	}
	path := "/v2/bot/group/" + url.PathEscape(groupID) + "/summary"
	if err := c.doJSON(ctx, "GET", path, token, "", nil, &out); err != nil {
		return "", err
	}
	name := strings.TrimSpace(out.GroupName)
	if name == "" {
		return "", errors.New("empty groupName")
	}
	c.mu.Lock()
	if c.groupNames == nil {
		c.groupNames = map[string]cachedMember{}
	}
	if len(c.groupNames) > 256 {
		c.groupNames = map[string]cachedMember{}
	}
	c.groupNames[groupID] = cachedMember{name: name, expires: time.Now().Add(time.Hour)}
	c.mu.Unlock()
	return name, nil
}
