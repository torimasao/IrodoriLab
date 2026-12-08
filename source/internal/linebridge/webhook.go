package linebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type webhookPayload struct {
	Events []webhookEvent `json:"events"`
}

type webhookEvent struct {
	Type       string         `json:"type"`
	Mode       string         `json:"mode"`
	ReplyToken string         `json:"replyToken"`
	Source     webhookSource  `json:"source"`
	Message    webhookMessage `json:"message"`
}

type webhookSource struct {
	Type    string `json:"type"`
	UserID  string `json:"userId"`
	GroupID string `json:"groupId"`
	RoomID  string `json:"roomId"`
}

type webhookMessage struct {
	ID              string                  `json:"id"`
	Type            string                  `json:"type"`
	Text            string                  `json:"text"`
	PackageID       string                  `json:"packageId"`
	StickerID       string                  `json:"stickerId"`
	Keywords        []string                `json:"keywords"`
	Mention         *webhookMention         `json:"mention"`
	ContentProvider *webhookContentProvider `json:"contentProvider"`
}

type webhookContentProvider struct {
	Type string `json:"type"`
}

type webhookMention struct {
	Mentionees []webhookMentionee `json:"mentionees"`
}

type webhookMentionee struct {
	Index  int    `json:"index"`
	Length int    `json:"length"`
	Type   string `json:"type"`
	IsSelf bool   `json:"isSelf"`
}

// WebhookHandler serves ONLY /healthz and /line/webhook on a dedicated localhost port
// so tunneling tools (e.g. Tailscale Funnel / cloudflared) never expose the main UI or TTS API.
type WebhookHandler struct {
	Service *Service
	sem     chan struct{}
	wg      sync.WaitGroup
}

// NewWebhookHandler creates an isolated WebhookHandler with bounded concurrency.
func NewWebhookHandler(svc *Service) *WebhookHandler {
	return &WebhookHandler{
		Service: svc,
		sem:     make(chan struct{}, 2),
	}
}

// WaitIdle waits for any in-flight webhook worker goroutines to complete (used in shutdown/tests).
func (h *WebhookHandler) WaitIdle() {
	h.wg.Wait()
}

func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		if r.Method != "GET" {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	case "/line/webhook":
		if r.Method != "POST" {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.handleWebhook(w, r)
		return
	default:
		http.NotFound(w, r)
	}
}

func (h *WebhookHandler) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	if len(body) > 1<<20 {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	sec := h.Service.Store.Secrets()
	if strings.TrimSpace(sec.ChannelSecret) == "" {
		http.Error(w, "LINE channel secret not configured", http.StatusServiceUnavailable)
		return
	}
	if !VerifySignature(body, sec.ChannelSecret, r.Header.Get("X-Line-Signature")) {
		h.Service.AddEvent("warn", "Webhook署名検証失敗（不正なX-Line-Signature）")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	var payload webhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if len(payload.Events) == 0 {
		h.Service.AddEvent("info", "Webhook接続検証を受信しました (OK)")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))

	for _, ev := range payload.Events {
		if ev.Mode == "standby" {
			continue
		}
		if (ev.Type == "join" || ev.Type == "leave") && (ev.Source.Type == "group" || ev.Source.Type == "room") {
			eventCopy := ev
			h.wg.Add(1)
			go func() {
				defer h.wg.Done()
				gid := eventCopy.Source.GroupID
				if eventCopy.Source.Type == "room" {
					gid = eventCopy.Source.RoomID
				}
				if eventCopy.Type == "leave" {
					h.Service.RemoveKnownGroup(gid)
					return
				}
				ctx, cancel := context.WithTimeout(h.Service.BaseContext(), 5*time.Second)
				defer cancel()
				h.Service.RecordKnownGroup(ctx, eventCopy.Source.Type, gid)
			}()
			continue
		}
		if ev.Type != "message" {
			continue
		}
		if ev.Source.Type == "group" || ev.Source.Type == "room" {
			gid := ev.Source.GroupID
			if ev.Source.Type == "room" {
				gid = ev.Source.RoomID
			}
			srcType := ev.Source.Type
			h.wg.Add(1)
			go func() {
				defer h.wg.Done()
				ctx, cancel := context.WithTimeout(h.Service.BaseContext(), 4*time.Second)
				defer cancel()
				h.Service.RecordKnownGroup(ctx, srcType, gid)
			}()
		}
		isSupportedText := ev.Message.Type == "text"
		isSupportedSticker := ev.Message.Type == "sticker" && ev.Source.Type == "user"
		isSupportedImage := ev.Message.Type == "image" && (ev.Source.Type == "user" || ev.Source.Type == "group" || ev.Source.Type == "room")
		if !isSupportedText && !isSupportedSticker && !isSupportedImage {
			continue
		}
		eventCopy := ev
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			select {
			case h.sem <- struct{}{}:
				defer func() { <-h.sem }()
			case <-h.Service.BaseContext().Done():
				return
			}
			ctx, cancel := context.WithTimeout(h.Service.BaseContext(), 60*time.Second)
			defer cancel()
			h.processEvent(ctx, eventCopy)
		}()
	}
}

func (h *WebhookHandler) fetchAndNormalizeImage(ctx context.Context, token string, msg webhookMessage) ([]byte, int, error) {
	if msg.ContentProvider != nil && msg.ContentProvider.Type != "" && msg.ContentProvider.Type != "line" {
		return nil, 0, fmt.Errorf("未対応の画像プロバイダ(%s)のためスキップしました", msg.ContentProvider.Type)
	}
	dlCtx, dlCancel := context.WithTimeout(ctx, 20*time.Second)
	rawImg, err := h.Service.Line.GetMessageContent(dlCtx, token, msg.ID)
	dlCancel()
	if err != nil {
		return nil, 0, fmt.Errorf("LINE画像ダウンロード失敗: %w", err)
	}
	norm, err := NormalizeImageForCodie(rawImg)
	if err != nil {
		return nil, len(rawImg), fmt.Errorf("画像変換失敗: %w", err)
	}
	return norm, len(rawImg), nil
}

func (h *WebhookHandler) processEvent(ctx context.Context, ev webhookEvent) {
	cfg := h.Service.Store.Config()
	sec := h.Service.Store.Secrets()
	isSticker := ev.Message.Type == "sticker"
	isImage := ev.Message.Type == "image"
	text := strings.TrimSpace(ev.Message.Text)
	if isSticker {
		if ev.Source.Type != "user" {
			return
		}
		text = formatStickerInput(ev.Message)
	}
	if !isImage && text == "" {
		return
	}

	switch ev.Source.Type {
	case "user":
		if cfg.AllowOnlyConfiguredUser {
			if strings.TrimSpace(sec.UserID) == "" || ev.Source.UserID != strings.TrimSpace(sec.UserID) {
				h.Service.AddEvent("warn", "未許可ユーザーからの1対1メッセージを無視しました")
				return
			}
		}
		h.Service.RecordUserInteraction()
		if ev.Source.UserID != "" && strings.TrimSpace(sec.ChannelAccessToken) != "" {
			loadSec := 20
			if isImage {
				loadSec = 30
			}
			loadCtx, loadCancel := context.WithTimeout(ctx, 3*time.Second)
			_ = h.Service.Line.StartLoading(loadCtx, sec.ChannelAccessToken, ev.Source.UserID, loadSec)
			loadCancel()
		}
		var (
			imgBytes    []byte
			rawImgBytes int
		)
		if isImage {
			var imgErr error
			imgBytes, rawImgBytes, imgErr = h.fetchAndNormalizeImage(ctx, sec.ChannelAccessToken, ev.Message)
			if imgErr != nil {
				h.Service.AddEvent("error", "1対1画像の取得/変換に失敗: "+imgErr.Error())
				if strings.TrimSpace(ev.ReplyToken) != "" && strings.TrimSpace(sec.ChannelAccessToken) != "" {
					_ = h.Service.Line.ReplyText(ctx, sec.ChannelAccessToken, ev.ReplyToken, "ごめんね、その画像がうまく読み込めなかったみたい…別の画像で送ってみて！")
				}
				return
			}
			text = "（LINEで画像を送ったよ。写っているものや雰囲気をしっかり見て、キャラクターらしく自然に感想や返事をしてね）"
		}
		client, _, err := h.Service.DeviceClient()
		if err != nil {
			h.Service.AddEvent("error", "LINE返信用のCODE27接続エラー: "+err.Error())
			return
		}
		turn, err := client.StartTurn(ctx, text, imgBytes, cfg.ReplySpeech, "full", false)
		if err == nil {
			turn, err = client.WaitTurn(ctx, turn, nil)
		}
		if err != nil {
			h.Service.AddEvent("error", "CODE27応答生成に失敗: "+err.Error())
			return
		}
		replyText := CleanGeneratedMessage(turn.Text)
		if replyText == "" {
			return
		}
		if err := h.Service.Line.ReplyText(ctx, sec.ChannelAccessToken, ev.ReplyToken, replyText); err != nil {
			var apiErr *LineAPIError
			if cfg.FallbackPushOnReplyTimeout && errors.As(err, &apiErr) && apiErr.Status == 400 && ev.Source.UserID != "" {
				if pErr := h.Service.FallbackPush(ctx, ev.Source.UserID, replyText); pErr != nil {
					h.Service.AddEvent("error", "Reply失敗後のPushフォールバックも失敗: "+pErr.Error())
					return
				}
				h.Service.AddEvent("info", "ReplyToken期限切れのためPushで返信を送信しました")
				return
			}
			h.Service.AddEvent("error", "LINE Reply送信失敗: "+err.Error())
			return
		}
		switch {
		case isImage:
			h.Service.AddEvent("info", fmt.Sprintf("1対1チャットの画像を解析して返信しました (%dKB -> %dKB / %d文字)", max(1, rawImgBytes/1024), max(1, len(imgBytes)/1024), len([]rune(replyText))))
		case isSticker:
			h.Service.AddEvent("info", fmt.Sprintf("1対1チャットのスタンプに返信しました (%d文字)", len([]rune(replyText))))
		default:
			h.Service.AddEvent("info", fmt.Sprintf("1対1チャットに返信しました (%d文字)", len([]rune(replyText))))
		}

	case "group", "room":
		if !cfg.GroupEnabled || strings.TrimSpace(ev.Source.UserID) == "" {
			return
		}
		groupOrRoomID := ev.Source.GroupID
		if ev.Source.Type == "room" {
			groupOrRoomID = ev.Source.RoomID
		}
		var (
			cleanedText string
			imgBytes    []byte
			rawImgBytes int
		)
		if isImage {
			if !cfg.GroupReplyWithoutMention {
				return
			}
			var imgErr error
			imgBytes, rawImgBytes, imgErr = h.fetchAndNormalizeImage(ctx, sec.ChannelAccessToken, ev.Message)
			if imgErr != nil {
				h.Service.AddEvent("warn", "グループ画像の取得/変換をスキップ: "+imgErr.Error())
				return
			}
			cleanedText = "（グループに画像を投稿したよ。写っているものを見て、キャラクターらしく自然に反応してね）"
		} else {
			triggered, matched := matchGroupTrigger(ev.Message, cfg.GroupTriggerWords)
			if !triggered {
				if !cfg.GroupReplyWithoutMention {
					return
				}
				matched = strings.TrimSpace(ev.Message.Text)
			}
			cleanedText = matched
			if cleanedText == "" {
				return
			}
		}
		speakerName := "メンバー"
		if name, err := h.Service.Line.GetGroupMemberName(ctx, sec.ChannelAccessToken, ev.Source.Type, groupOrRoomID, ev.Source.UserID); err == nil && name != "" {
			speakerName = name
		}
		client, _, err := h.Service.DeviceClient()
		if err != nil {
			h.Service.AddEvent("error", "グループ返信用のCODE27接続エラー: "+err.Error())
			return
		}
		prompt := fmt.Sprintf("[LINEグループ会話 / 発言者: %s] %s", speakerName, cleanedText)
		turn, err := client.StartTurn(ctx, prompt, imgBytes, "none", "none", false)
		if err == nil {
			turn, err = client.WaitTurn(ctx, turn, nil)
		}
		if err != nil {
			h.Service.AddEvent("error", "グループ応答生成に失敗: "+err.Error())
			return
		}
		replyText := CleanGeneratedMessage(turn.Text)
		if replyText == "" {
			return
		}
		if err := h.Service.Line.ReplyText(ctx, sec.ChannelAccessToken, ev.ReplyToken, replyText); err != nil {
			h.Service.AddEvent("error", "グループReply送信失敗: "+err.Error())
			return
		}
		if isImage {
			h.Service.AddEvent("info", fmt.Sprintf("グループチャット(%s)の画像を解析して返信しました (%dKB -> %dKB / %d文字 / retention=none)", speakerName, max(1, rawImgBytes/1024), max(1, len(imgBytes)/1024), len([]rune(replyText))))
		} else {
			h.Service.AddEvent("info", fmt.Sprintf("グループチャット(%s)に返信しました (%d文字 / retention=none)", speakerName, len([]rune(replyText))))
		}
	}
}

func matchGroupTrigger(msg webhookMessage, triggerWords []string) (bool, string) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return false, ""
	}
	selfMention := false
	if msg.Mention != nil {
		for _, m := range msg.Mention.Mentionees {
			if m.IsSelf {
				selfMention = true
				break
			}
		}
	}
	cleaned := text
	if selfMention && msg.Mention != nil {
		runes := []rune(text)
		for i := len(msg.Mention.Mentionees) - 1; i >= 0; i-- {
			m := msg.Mention.Mentionees[i]
			if !m.IsSelf {
				continue
			}
			s := removeUTF16Span(cleaned, m.Index, m.Length)
			cleaned = strings.TrimSpace(s)
		}
		if cleaned == "" {
			cleaned = string(runes)
		}
		return true, cleaned
	}
	lower := strings.ToLower(text)
	for _, kw := range triggerWords {
		kw = strings.TrimSpace(kw)
		if kw != "" && strings.Contains(lower, strings.ToLower(kw)) {
			return true, text
		}
	}
	return false, ""
}

func removeUTF16Span(s string, start, length int) string {
	if start < 0 || length <= 0 {
		return s
	}
	var out strings.Builder
	utf16Pos := 0
	end := start + length
	for _, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if utf16Pos >= start && utf16Pos < end {
			utf16Pos += w
			continue
		}
		out.WriteRune(r)
		utf16Pos += w
	}
	return out.String()
}

func cleanStickerField(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		return strings.TrimSpace(string(r[:maxRunes]))
	}
	return s
}

func formatStickerInput(msg webhookMessage) string {
	text := cleanStickerField(msg.Text, 80)
	var kws []string
	seen := map[string]bool{}
	for _, raw := range msg.Keywords {
		kw := cleanStickerField(raw, 32)
		if kw == "" || seen[strings.ToLower(kw)] {
			continue
		}
		seen[strings.ToLower(kw)] = true
		kws = append(kws, kw)
		if len(kws) >= 5 {
			break
		}
	}
	switch {
	case text != "" && len(kws) > 0:
		return fmt.Sprintf("（LINEで「%s」というスタンプを送った。スタンプの雰囲気: %s）", text, strings.Join(kws, ", "))
	case text != "":
		return fmt.Sprintf("（LINEで「%s」というスタンプを送った）", text)
	case len(kws) > 0:
		return fmt.Sprintf("（LINEでスタンプを送った。スタンプの雰囲気: %s）", strings.Join(kws, ", "))
	default:
		return "（LINEでスタンプを送った）"
	}
}
