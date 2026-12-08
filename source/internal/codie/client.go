// Package codie implements the CODE27 local HTTP API v1 signing contract.
package codie

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const Prefix = "/v1/api"

type Credentials struct {
	UserID  string `json:"user_id"`
	Secret  string `json:"local_secret"`
	Session string `json:"local_session_id"`
	Expires int64  `json:"local_session_expires_at_ms"`
}

type APIError struct {
	Status  int
	Code    string
	Message string
	Reason  string
}

func (e *APIError) Error() string {
	label := fmt.Sprintf("CODE27 HTTP %d", e.Status)
	if e.Status >= 200 && e.Status < 300 {
		label = "CODE27 処理失敗"
	}
	detail := e.Message
	if strings.HasPrefix(e.Code, "TTS_") || strings.Contains(strings.ToUpper(e.Message), "TTS ") {
		detail = "音声合成・読み上げの失敗: " + detail
	}
	if e.Reason != "" {
		detail += " (reason=" + e.Reason + ")"
	}
	return fmt.Sprintf("%s %s: %s", label, e.Code, detail)
}

type Character struct {
	Slot             int    `json:"slot_number"`
	Cloth            int    `json:"selected_cloth"`
	Name             string `json:"name"`
	CloudID          string `json:"cloud_id"`
	CloudCharacterID string `json:"cloud_character_id"`
}

type ChatScope struct {
	Endpoint    string
	Slot        int
	CharacterID string
}

var ErrSelectionChanged = errors.New("character or outfit changed during read")

type Client struct {
	Base string
	Cred Credentials
	HTTP *http.Client
}

func New(base string, c Credentials) *Client {
	return &Client{
		Base: strings.TrimRight(strings.TrimSpace(base), "/"),
		Cred: c,
		HTTP: &http.Client{
			Timeout: 40 * time.Second,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        4,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func UUID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func Signature(method, path, ts, nonce, mode, hash, user, secret string) string {
	plain := strings.Join([]string{strings.ToUpper(method), path, ts, nonce, mode, hash, user}, "|")
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(plain))
	return hex.EncodeToString(m.Sum(nil))
}

func Sign(r *http.Request, body []byte, mode string, c Credentials, at time.Time, nonce string) {
	h := sha256.Sum256(body)
	hash := hex.EncodeToString(h[:])
	if mode == "multipart" {
		hash = "UNSIGNED-PAYLOAD"
	}
	ts := strconv.FormatInt(at.Unix(), 10)
	r.Header.Set("X-Local-Payload-Mode", mode)
	r.Header.Set("X-Local-Body-Hash", hash)
	r.Header.Set("X-Local-Timestamp", ts)
	r.Header.Set("X-Local-Nonce", nonce)
	r.Header.Set("X-Local-User-Id", c.UserID)
	if c.Session != "" {
		r.Header.Set("X-Local-Session-Id", c.Session)
	}
	r.Header.Set("X-Local-Sig", Signature(r.Method, r.URL.Path, ts, nonce, mode, hash, c.UserID, c.Secret))
}

func digestStrings(parts ...string) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (c *Client) DisplayScope() string {
	return digestStrings(strings.TrimRight(c.Base, "/"), c.Cred.UserID)
}

func (c *Client) request(ctx context.Context, method, path, ctype, mode string, body []byte, signed bool) (json.RawMessage, error) {
	if !strings.HasPrefix(path, Prefix+"/") {
		return nil, errors.New("invalid CODE27 path")
	}
	if signed && (c.Cred.Secret == "" || c.Cred.UserID == "") {
		return nil, errors.New("CODE27: pair the device first")
	}
	r, e := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if e != nil {
		return nil, e
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if signed {
		Sign(r, body, mode, c.Cred, time.Now(), UUID())
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, e := hc.Do(r)
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > 8<<20 {
		return nil, errors.New("CODE27 response too large")
	}
	var env struct {
		Success *bool           `json:"success"`
		Data    json.RawMessage `json:"data"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Reason  string          `json:"reason"`
	}
	if e := json.Unmarshal(b, &env); e != nil {
		return nil, &APIError{Status: resp.StatusCode, Code: "INVALID_RESPONSE", Message: "Device returned invalid JSON"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (env.Success != nil && !*env.Success) {
		msg := env.Message
		if msg == "" {
			msg = "API request failed"
		}
		return nil, &APIError{Status: resp.StatusCode, Code: env.Code, Message: msg, Reason: env.Reason}
	}
	if env.Data == nil {
		return json.RawMessage(`{}`), nil
	}
	return env.Data, nil
}

func (c *Client) JSON(ctx context.Context, method, path string, v any, signed bool, out any) error {
	var b []byte
	var e error
	mode := "empty"
	ctype := ""
	if v != nil {
		b, e = json.Marshal(v)
		if e != nil {
			return e
		}
		mode = "json"
		ctype = "application/json"
	}
	d, e := c.request(ctx, method, Prefix+path, ctype, mode, b, signed)
	if e != nil {
		return e
	}
	if out != nil {
		return json.Unmarshal(d, out)
	}
	return nil
}

func (c *Client) Bootstrap(ctx context.Context) (string, error) {
	var b struct {
		UserID string `json:"user_id"`
		Logged bool   `json:"device_logged_in"`
	}
	e := c.JSON(ctx, "GET", "/auth/bootstrap", nil, false, &b)
	if e == nil && !b.Logged {
		e = errors.New("CODE27 is not logged in")
	}
	if e == nil && strings.TrimSpace(b.UserID) == "" {
		e = errors.New("CODE27 bootstrap did not return user_id")
	}
	return b.UserID, e
}

func (c *Client) PairBegin(ctx context.Context) (string, string, error) {
	u, e := c.Bootstrap(ctx)
	if e != nil {
		return "", "", e
	}
	var v struct {
		ID string `json:"challenge_id"`
	}
	e = c.JSON(ctx, "POST", "/auth/pair/request", nil, false, &v)
	if e == nil && strings.TrimSpace(v.ID) == "" {
		e = errors.New("pairing response has no challenge_id")
	}
	return u, v.ID, e
}

func (c *Client) PairConfirm(ctx context.Context, user, challenge, code string) (Credentials, error) {
	v := map[string]string{
		"challenge_id": challenge,
		"pairing_code": strings.TrimSpace(code),
		"auth_scope":   "permanent",
	}
	var cred Credentials
	e := c.JSON(ctx, "POST", "/auth/pair/confirm", v, false, &cred)
	cred.UserID = user
	if e == nil && cred.Secret == "" {
		e = errors.New("pairing response has no secret")
	}
	return cred, e
}

func (c *Client) Slot(ctx context.Context) (int, error) {
	var d struct {
		Slot int `json:"slot_number"`
	}
	e := c.JSON(ctx, "GET", "/data/user/slot", nil, true, &d)
	if e == nil && (d.Slot < 1 || d.Slot > 5) {
		e = errors.New("invalid current character slot")
	}
	return d.Slot, e
}

func (c *Client) BackendState(ctx context.Context) (string, error) {
	var state struct {
		State string `json:"active_state"`
	}
	if err := c.JSON(ctx, "GET", "/data/user/ai/backend", nil, true, &state); err != nil {
		return "", err
	}
	return state.State, nil
}

type Turn struct {
	Transcript       string                                  `json:"transcript"`
	Slot             int                                     `json:"slot"`
	GroupChatID      string                                  `json:"group_chat_id"`
	UserChatIDs      []string                                `json:"user_chat_ids"`
	AssistantChatIDs []string                                `json:"assistant_chat_ids"`
	ID               string                                  `json:"turn_id"`
	State            string                                  `json:"state"`
	Text             string                                  `json:"assistant_text"`
	Error            *struct{ Code, Message, Reason string } `json:"error"`
}

func (t Turn) Terminal() bool {
	return t.State == "completed" || t.State == "failed" || t.State == "cancelled"
}

func (c *Client) StartTurn(ctx context.Context, text string, image []byte, speech, retention string, interrupt bool) (Turn, error) {
	var t Turn
	if len([]rune(text)) > 16000 {
		return t, errors.New("chat text exceeds 16000 characters")
	}
	slot, e := c.Slot(ctx)
	if e != nil {
		return t, e
	}
	kind := "text"
	if len(image) > 0 {
		kind = "image_text"
	}
	req := map[string]any{
		"request_id": UUID(),
		"slot":       slot,
		"input":      map[string]string{"type": kind, "text": text},
		"output":     map[string]string{"speech": speech},
		"retention":  retention,
		"interrupt":  interrupt,
		"tools":      "none",
	}
	if len(image) == 0 {
		e = c.JSON(ctx, "POST", "/data/user/chat/turns", req, true, &t)
		if t.Slot == 0 {
			t.Slot = slot
		}
		return t, e
	}
	if len(image) > 1<<20 {
		return t, errors.New("image exceeds 1 MiB")
	}
	imageType, filename, err := ImageType(image)
	if err != nil {
		return t, err
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	b, _ := json.Marshal(req)
	if e = w.WriteField("request", string(b)); e != nil {
		return t, e
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="image"; filename="`+filename+`"`)
	h.Set("Content-Type", imageType)
	f, e := w.CreatePart(h)
	if e != nil {
		return t, e
	}
	if _, e = f.Write(image); e != nil {
		return t, e
	}
	if e = w.Close(); e != nil {
		return t, e
	}
	d, e := c.request(ctx, "POST", Prefix+"/data/user/chat/turns", w.FormDataContentType(), "multipart", body.Bytes(), true)
	if e == nil {
		e = json.Unmarshal(d, &t)
	}
	if t.Slot == 0 {
		t.Slot = slot
	}
	return t, e
}

func (c *Client) WaitTurn(ctx context.Context, t Turn, update func(Turn)) (Turn, error) {
	for {
		if update != nil {
			update(t)
		}
		if t.Terminal() {
			if t.State != "completed" {
				if t.Error != nil {
					return t, &APIError{Status: 200, Code: t.Error.Code, Message: t.Error.Message, Reason: t.Error.Reason}
				}
				return t, fmt.Errorf("turn %s", t.State)
			}
			return t, nil
		}
		if t.ID == "" {
			return t, errors.New("no turn ID in response")
		}
		select {
		case <-ctx.Done():
			return t, ctx.Err()
		case <-time.After(750 * time.Millisecond):
		}
		var next Turn
		if e := c.JSON(ctx, "GET", "/data/user/chat/turns/"+url.PathEscape(t.ID), nil, true, &next); e != nil {
			return t, e
		}
		if next.ID == "" {
			next.ID = t.ID
		}
		if next.Slot == 0 {
			next.Slot = t.Slot
		}
		if next.GroupChatID == "" {
			next.GroupChatID = t.GroupChatID
		}
		if next.UserChatIDs == nil {
			next.UserChatIDs = t.UserChatIDs
		}
		if next.AssistantChatIDs == nil {
			next.AssistantChatIDs = t.AssistantChatIDs
		}
		t = next
	}
}

func (c *Client) ChatScope(ctx context.Context) (ChatScope, error) {
	var out ChatScope
	before, err := c.Slot(ctx)
	if err != nil {
		return out, err
	}
	var chars []Character
	if err = c.JSON(ctx, "GET", "/data/user/character/list", nil, true, &chars); err != nil {
		return out, err
	}
	var id string
	count := 0
	for _, ch := range chars {
		if ch.Slot == before {
			count++
			id = ch.CloudID
			if id == "" {
				id = ch.CloudCharacterID
			}
		}
	}
	if count != 1 || id == "" {
		return out, errors.New("chat character identity unavailable; no slot identity guessing")
	}
	after, err := c.Slot(ctx)
	if err != nil {
		return out, err
	}
	if before != after {
		return out, ErrSelectionChanged
	}
	return ChatScope{
		Endpoint:    c.DisplayScope(),
		Slot:        before,
		CharacterID: id,
	}, nil
}

func (c *Client) PublishRemark(ctx context.Context, scope ChatScope, text string) error {
	text = strings.TrimSpace(text)
	if !utf8.ValidString(text) || len([]rune(text)) < 1 || len([]rune(text)) > 200 {
		return errors.New("remark must be 1..200 characters")
	}
	now, err := c.ChatScope(ctx)
	if err != nil {
		return err
	}
	if now != scope {
		return ErrSelectionChanged
	}
	state, err := c.BackendState(ctx)
	if err != nil {
		return err
	}
	if state != "Idle" {
		return errors.New("device no longer idle; automatic comment discarded")
	}
	return c.JSON(ctx, "POST", "/data/user/agent/results", map[string]string{"text": text}, true, nil)
}
