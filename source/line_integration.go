package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"irodori-lab/internal/linebridge"
)

func (a *App) initLineService() {
	lineDir := filepath.Join(a.data, "line")
	store, err := linebridge.OpenStore(lineDir)
	if err != nil {
		a.mu.Lock()
		a.state.Events = append(a.state.Events, map[string]any{
			"event":   "error",
			"code":    "LINE_INIT",
			"message": "LINE 連携初期化に失敗しました: " + err.Error(),
			"at":      time.Now().Format("15:04:05"),
		})
		a.mu.Unlock()
		return
	}
	svc := linebridge.NewService(store)
	svc.Version = version
	a.mu.Lock()
	a.lineSvc = svc
	a.mu.Unlock()
	svc.Start()
	svc.SyncWebhookServer()
}

func (a *App) getLineService() *linebridge.Service {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lineSvc
}

func (a *App) handleLineGET(w http.ResponseWriter, r *http.Request) {
	svc := a.getLineService()
	if svc == nil {
		jsonReply(w, 503, map[string]any{"error": "LINE 連携サービスが初期化されていません"})
		return
	}
	switch r.URL.Path {
	case "/api/line/status":
		probe := r.URL.Query().Get("probe") == "1"
		jsonReply(w, 200, svc.Snapshot(r.Context(), probe))
	default:
		http.NotFound(w, r)
	}
}

func (a *App) handleLinePOST(w http.ResponseWriter, r *http.Request) {
	svc := a.getLineService()
	if svc == nil {
		jsonReply(w, 503, map[string]any{"error": "LINE 連携サービスが初期化されていません"})
		return
	}
	switch r.URL.Path {
	case "/api/line/settings":
		var body struct {
			Config  linebridge.Config `json:"config"`
			Secrets struct {
				ChannelAccessToken string `json:"channel_access_token"`
				ChannelSecret      string `json:"channel_secret"`
				UserID             string `json:"user_id"`
			} `json:"secrets"`
		}
		if !decode(w, r, &body) {
			return
		}
		body.Config.Normalize()
		if err := body.Config.Validate(); err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		a.mu.Lock()
		apiEnabled := a.cfg.APIEnabled
		apiPort := a.cfg.APIPort
		a.mu.Unlock()
		if apiEnabled && body.Config.WebhookEnabled && body.Config.WebhookPort == apiPort {
			jsonReply(w, 400, map[string]any{"error": fmt.Sprintf("Webhook ポート (%d) が OpenAI 互換 API ポートと重複しています", apiPort)})
			return
		}
		if err := svc.Store.SaveConfig(body.Config); err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if err := svc.Store.MergeAndSaveSecrets(linebridge.Secrets{
			ChannelAccessToken: body.Secrets.ChannelAccessToken,
			ChannelSecret:      body.Secrets.ChannelSecret,
			UserID:             body.Secrets.UserID,
		}); err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		svc.SyncWebhookServer()
		svc.AddEvent("info", "LINE 設定と認証情報を保存しました")
		jsonReply(w, 200, map[string]any{
			"ok":       true,
			"snapshot": svc.Snapshot(r.Context(), false),
		})

	case "/api/line/pair/begin":
		var body struct {
			DeviceURL string `json:"device_url"`
		}
		if !decode(w, r, &body) {
			return
		}
		uid, challengeID, err := svc.PairBegin(r.Context(), body.DeviceURL)
		if err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		jsonReply(w, 200, map[string]any{
			"ok":           true,
			"user_id":      uid,
			"challenge_id": challengeID,
			"snapshot":     svc.Snapshot(r.Context(), false),
		})

	case "/api/line/pair/confirm":
		var body struct {
			PairingCode string `json:"pairing_code"`
		}
		if !decode(w, r, &body) {
			return
		}
		if err := svc.PairConfirm(r.Context(), body.PairingCode); err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		jsonReply(w, 200, map[string]any{
			"ok":       true,
			"snapshot": svc.Snapshot(r.Context(), true),
		})

	case "/api/line/device/test":
		var empty struct{}
		if !decode(w, r, &empty) {
			return
		}
		ds := svc.CheckDeviceStatus(r.Context())
		jsonReply(w, 200, map[string]any{
			"ok":     ds.Reachable,
			"device": ds,
		})

	case "/api/line/test/topics":
		var empty struct{}
		if !decode(w, r, &empty) {
			return
		}
		res := svc.TestTopics(r.Context())
		jsonReply(w, 200, map[string]any{"ok": true, "topics": res})

	case "/api/line/test/preview":
		var body struct {
			Mode   string `json:"mode"`
			Target string `json:"target"`
		}
		if !decode(w, r, &body) {
			return
		}
		mode := strings.TrimSpace(body.Mode)
		if mode == "" {
			mode = "auto"
		}
		target := strings.TrimSpace(body.Target)
		if target == "" {
			target = "user"
		}
		res, err := svc.PreviewProactiveForTarget(r.Context(), mode, target)
		if err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error(), "result": res})
			return
		}
		jsonReply(w, 200, map[string]any{"ok": true, "result": res})

	case "/api/line/test/push":
		var body struct {
			Mode   string `json:"mode"`
			Target string `json:"target"`
		}
		if !decode(w, r, &body) {
			return
		}
		mode := strings.TrimSpace(body.Mode)
		if mode == "" {
			mode = "auto"
		}
		target := strings.TrimSpace(body.Target)
		if target == "" {
			target = "user"
		}
		res, err := svc.TriggerProactiveNowForTarget(r.Context(), mode, target)
		if err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error(), "result": res})
			return
		}
		jsonReply(w, 200, map[string]any{
			"ok":       true,
			"result":   res,
			"snapshot": svc.Snapshot(r.Context(), false),
		})

	case "/api/line/test/ping":
		var body struct {
			Text string `json:"text"`
		}
		if !decode(w, r, &body) {
			return
		}
		used, err := svc.SendTestPing(r.Context(), body.Text)
		if err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error(), "monthly_push_used": used})
			return
		}
		jsonReply(w, 200, map[string]any{
			"ok":                true,
			"monthly_push_used": used,
			"snapshot":          svc.Snapshot(r.Context(), false),
		})

	case "/api/line/schedule/reroll":
		var empty struct{}
		if !decode(w, r, &empty) {
			return
		}
		if err := svc.RegenerateTodaySchedule(); err != nil {
			jsonReply(w, 400, map[string]any{"error": err.Error()})
			return
		}
		jsonReply(w, 200, map[string]any{
			"ok":       true,
			"snapshot": svc.Snapshot(r.Context(), false),
		})

	default:
		http.NotFound(w, r)
	}
}
