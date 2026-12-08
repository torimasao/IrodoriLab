package linebridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"irodori-lab/internal/codie"
)

func signLINEBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestLineClientPushAndErrorRedaction(t *testing.T) {
	var authHeader, retryKey string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		retryKey = r.Header.Get("X-Line-Retry-Key")
		if r.URL.Path == "/v2/bot/message/push" {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			if strings.Contains(authHeader, "fail-token") {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"message":"Authentication failed"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()

	lc := NewLineClient()
	lc.BaseURL = srv.URL
	lc.HTTP = srv.Client()

	if err := lc.PushText(context.Background(), "secret-token-xyz", "U00001234", "傘持って出た？"); err != nil {
		t.Fatal(err)
	}
	if authHeader != "Bearer secret-token-xyz" || len(retryKey) != 36 {
		t.Fatalf("unexpected headers auth=%q retryKey=%q", authHeader, retryKey)
	}
	if gotBody["to"] != "U00001234" {
		t.Fatalf("unexpected push target: %+v", gotBody)
	}

	err := lc.PushText(context.Background(), "fail-token-secret", "U00001234", "hello")
	if err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(err.Error(), "fail-token-secret") || strings.Contains(err.Error(), "U00001234") {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestWebhookSignatureAndFlows(t *testing.T) {
	var (
		mu             sync.Mutex
		turnRetentions []string
		turnTexts      []string
		replies        []string
		loadingCalled  int
	)
	codieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case codie.Prefix + "/data/user/chat/turns":
			var req struct {
				Input struct {
					Text string `json:"text"`
				} `json:"input"`
				Retention string `json:"retention"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			turnRetentions = append(turnRetentions, req.Retention)
			turnTexts = append(turnTexts, req.Input.Text)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"t1","state":"completed","assistant_text":"了解だよ！"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer codieSrv.Close()

	lineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/bot/chat/loading/start":
			mu.Lock()
			loadingCalled++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "/v2/bot/group/G1/member/U99":
			_, _ = w.Write([]byte(`{"displayName":"たろう"}`))
		case "/v2/bot/message/reply":
			var req struct {
				Messages []struct {
					Text string `json:"text"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Messages) > 0 {
				replies = append(replies, req.Messages[0].Text)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer lineSrv.Close()

	cfg := DefaultConfig()
	cfg.AllowOnlyConfiguredUser = true
	cfg.GroupEnabled = true
	cfg.GroupTriggerWords = []string{"コーディ"}
	sec := Secrets{
		ChannelAccessToken: "token-ok",
		ChannelSecret:      "chan-secret-123",
		UserID:             "Uowner",
	}
	store := MemoryStore(cfg, sec, State{})
	svc := NewService(store)
	svc.Line = NewLineClient()
	svc.Line.BaseURL = lineSrv.URL
	svc.Line.HTTP = lineSrv.Client()
	svc.ClientFactory = func(Config) (*codie.Client, string, error) {
		return codie.New(codieSrv.URL, codie.Credentials{UserID: "c1", Secret: "sec"}), codieSrv.URL, nil
	}

	wh := NewWebhookHandler(svc)

	emptyBody := []byte(`{"events":[]}`)
	req := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(emptyBody))
	req.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, emptyBody))
	rec := httptest.NewRecorder()
	wh.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("empty verify event want 200 got %d", rec.Code)
	}

	reqBad := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(emptyBody))
	reqBad.Header.Set("X-Line-Signature", "invalid-sig")
	recBad := httptest.NewRecorder()
	wh.ServeHTTP(recBad, reqBad)
	if recBad.Code != 401 {
		t.Fatalf("bad signature want 401 got %d", recBad.Code)
	}

	strangerBody := []byte(`{"events":[{"type":"message","mode":"active","replyToken":"rt0","source":{"type":"user","userId":"Ustranger"},"message":{"id":"m0","type":"text","text":"こんにちは"}}]}`)
	reqS := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(strangerBody))
	reqS.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, strangerBody))
	recS := httptest.NewRecorder()
	wh.ServeHTTP(recS, reqS)
	wh.WaitIdle()
	mu.Lock()
	if len(turnRetentions) != 0 {
		mu.Unlock()
		t.Fatalf("expected stranger message ignored, got turns=%v", turnRetentions)
	}
	mu.Unlock()

	ownerBody := []byte(`{"events":[{"type":"message","mode":"active","replyToken":"rt1","source":{"type":"user","userId":"Uowner"},"message":{"id":"m1","type":"text","text":"ただいま！"}}]}`)
	reqO := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(ownerBody))
	reqO.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, ownerBody))
	recO := httptest.NewRecorder()
	wh.ServeHTTP(recO, reqO)
	wh.WaitIdle()

	groupNoTrigger := []byte(`{"events":[{"type":"message","mode":"active","replyToken":"rt2","source":{"type":"group","groupId":"G1","userId":"U99"},"message":{"id":"m2","type":"text","text":"明日の集合時間どうする？"}}]}`)
	reqG1 := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(groupNoTrigger))
	reqG1.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, groupNoTrigger))
	wh.ServeHTTP(httptest.NewRecorder(), reqG1)
	wh.WaitIdle()

	groupMention := []byte(`{"events":[{"type":"message","mode":"active","replyToken":"rt3","source":{"type":"group","groupId":"G1","userId":"U99"},"message":{"id":"m3","type":"text","text":"@Codie 今日の天気どう？","mention":{"mentionees":[{"index":0,"length":6,"type":"user","isSelf":true}]}}}]}`)
	reqG2 := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(groupMention))
	reqG2.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, groupMention))
	wh.ServeHTTP(httptest.NewRecorder(), reqG2)
	wh.WaitIdle()

	mu.Lock()
	defer mu.Unlock()
	if loadingCalled != 1 {
		t.Fatalf("expected loading indicator called once, got %d", loadingCalled)
	}
	if len(turnRetentions) != 2 || turnRetentions[0] != "full" || turnRetentions[1] != "none" {
		t.Fatalf("unexpected retentions: %v", turnRetentions)
	}
	if !strings.Contains(turnTexts[1], "[LINEグループ会話 / 発言者: たろう]") || strings.Contains(turnTexts[1], "@Codie") {
		t.Fatalf("unexpected group prompt: %q", turnTexts[1])
	}
	if len(replies) != 2 {
		t.Fatalf("expected 2 LINE replies, got %d", len(replies))
	}
}

func TestWebhookStickerHandling(t *testing.T) {
	var (
		mu             sync.Mutex
		turnRetentions []string
		turnTexts      []string
		replies        []string
	)
	codieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case codie.Prefix + "/data/user/chat/turns":
			var req struct {
				Input struct {
					Text string `json:"text"`
				} `json:"input"`
				Retention string `json:"retention"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			turnRetentions = append(turnRetentions, req.Retention)
			turnTexts = append(turnTexts, req.Input.Text)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"ts","state":"completed","assistant_text":"わあ、うれしい！"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer codieSrv.Close()

	lineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/bot/chat/loading/start":
			_, _ = w.Write([]byte(`{}`))
		case "/v2/bot/message/reply":
			var req struct {
				Messages []struct {
					Text string `json:"text"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Messages) > 0 {
				replies = append(replies, req.Messages[0].Text)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer lineSrv.Close()

	cfg := DefaultConfig()
	cfg.AllowOnlyConfiguredUser = true
	cfg.GroupEnabled = true
	sec := Secrets{
		ChannelAccessToken: "token-ok",
		ChannelSecret:      "chan-secret-123",
		UserID:             "Uowner",
	}
	store := MemoryStore(cfg, sec, State{})
	svc := NewService(store)
	svc.Line = NewLineClient()
	svc.Line.BaseURL = lineSrv.URL
	svc.Line.HTTP = lineSrv.Client()
	svc.ClientFactory = func(Config) (*codie.Client, string, error) {
		return codie.New(codieSrv.URL, codie.Credentials{UserID: "c1", Secret: "sec"}), codieSrv.URL, nil
	}

	wh := NewWebhookHandler(svc)
	sendEvent := func(raw string) {
		b := []byte(raw)
		req := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(b))
		req.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, b))
		rec := httptest.NewRecorder()
		wh.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("want 200 got %d", rec.Code)
		}
		wh.WaitIdle()
	}

	sendEvent(`{"events":[{"type":"message","mode":"active","replyToken":"r1","source":{"type":"user","userId":"Uowner"},"message":{"id":"s1","type":"sticker","packageId":"11537","stickerId":"52002738","keywords":["clap","happy","yay"]}}]}`)
	sendEvent(`{"events":[{"type":"message","mode":"active","replyToken":"r2","source":{"type":"user","userId":"Uowner"},"message":{"id":"s2","type":"sticker","packageId":"1","stickerId":"2","text":"おつかれさま！","keywords":["thanks"]}}]}`)
	sendEvent(`{"events":[{"type":"message","mode":"active","replyToken":"r3","source":{"type":"user","userId":"Uowner"},"message":{"id":"s3","type":"sticker","packageId":"1","stickerId":"3"}}]}`)
	sendEvent(`{"events":[{"type":"message","mode":"active","replyToken":"r4","source":{"type":"group","groupId":"G1","userId":"U99"},"message":{"id":"s4","type":"sticker","packageId":"1","stickerId":"4","keywords":["hi"]}}]}`)

	wh.WaitIdle()

	mu.Lock()
	defer mu.Unlock()
	if len(turnTexts) != 3 || len(replies) != 3 {
		t.Fatalf("expected 3 sticker turns and replies, got turns=%d replies=%d (%v)", len(turnTexts), len(replies), turnTexts)
	}
	for _, r := range turnRetentions {
		if r != "full" {
			t.Fatalf("expected 1-on-1 sticker retention=full, got %v", turnRetentions)
		}
	}
	if !strings.Contains(turnTexts[0], "clap, happy, yay") {
		t.Fatalf("expected keywords in first sticker turn, got %q", turnTexts[0])
	}
	if !strings.Contains(turnTexts[1], "おつかれさま！") || !strings.Contains(turnTexts[1], "thanks") {
		t.Fatalf("expected text+keywords in second sticker turn, got %q", turnTexts[1])
	}
	if turnTexts[2] != "（LINEでスタンプを送った）" {
		t.Fatalf("unexpected fallback sticker text: %q", turnTexts[2])
	}
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 60, G: 130, B: 230, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWebhookImageAnalysisAndGroupOptions(t *testing.T) {
	testPNG := makeTestPNG(t, 24, 24)
	type capturedTurn struct {
		mode       string
		inputType  string
		text       string
		retention  string
		speech     string
		imageBytes []byte
	}
	var (
		mu      sync.Mutex
		turns   []capturedTurn
		replies []string
	)

	codieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case codie.Prefix + "/data/user/chat/turns":
			ct := capturedTurn{mode: r.Header.Get("X-Local-Payload-Mode")}
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				_ = r.ParseMultipartForm(4 << 20)
				var req struct {
					Input struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"input"`
					Output    struct{ Speech string `json:"speech"` } `json:"output"`
					Retention string                                 `json:"retention"`
				}
				_ = json.Unmarshal([]byte(r.FormValue("request")), &req)
				ct.inputType = req.Input.Type
				ct.text = req.Input.Text
				ct.retention = req.Retention
				ct.speech = req.Output.Speech
				if files := r.MultipartForm.File["image"]; len(files) > 0 {
					f, _ := files[0].Open()
					ct.imageBytes, _ = io.ReadAll(f)
					_ = f.Close()
				}
			} else {
				var req struct {
					Input struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"input"`
					Output    struct{ Speech string `json:"speech"` } `json:"output"`
					Retention string                                 `json:"retention"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				ct.inputType = req.Input.Type
				ct.text = req.Input.Text
				ct.retention = req.Retention
				ct.speech = req.Output.Speech
			}
			mu.Lock()
			turns = append(turns, ct)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"t-img","state":"completed","assistant_text":"青い写真だね！素敵！"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer codieSrv.Close()

	lineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/bot/chat/loading/start":
			_, _ = w.Write([]byte(`{}`))
		case "/v2/bot/group/G77/summary":
			_, _ = w.Write([]byte(`{"groupId":"G77","groupName":"放課後トーク"}`))
		case "/v2/bot/group/G77/member/U99":
			_, _ = w.Write([]byte(`{"displayName":"花子"}`))
		case "/v2/bot/message/reply":
			var req struct {
				Messages []struct {
					Text string `json:"text"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Messages) > 0 {
				replies = append(replies, req.Messages[0].Text)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer lineSrv.Close()

	dataSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/bot/message/img-101/content" || r.URL.Path == "/v2/bot/message/img-102/content" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNG)
			return
		}
		w.WriteHeader(404)
	}))
	defer dataSrv.Close()

	cfg := DefaultConfig()
	cfg.AllowOnlyConfiguredUser = true
	cfg.GroupEnabled = true
	cfg.GroupReplyWithoutMention = false
	sec := Secrets{
		ChannelAccessToken: "token-ok",
		ChannelSecret:      "chan-secret-123",
		UserID:             "Uowner",
	}
	store := MemoryStore(cfg, sec, State{})
	svc := NewService(store)
	svc.Line = NewLineClient()
	svc.Line.BaseURL = lineSrv.URL
	svc.Line.DataBaseURL = dataSrv.URL
	svc.Line.HTTP = lineSrv.Client()
	svc.ClientFactory = func(Config) (*codie.Client, string, error) {
		return codie.New(codieSrv.URL, codie.Credentials{UserID: "c1", Secret: "sec"}), codieSrv.URL, nil
	}

	wh := NewWebhookHandler(svc)
	send := func(raw string) {
		b := []byte(raw)
		req := httptest.NewRequest("POST", "/line/webhook", bytes.NewReader(b))
		req.Header.Set("X-Line-Signature", signLINEBody(sec.ChannelSecret, b))
		rec := httptest.NewRecorder()
		wh.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("want 200 got %d", rec.Code)
		}
		wh.WaitIdle()
	}

	send(`{"events":[{"type":"message","mode":"active","replyToken":"rt-i1","source":{"type":"user","userId":"Uowner"},"message":{"id":"img-101","type":"image","contentProvider":{"type":"line"}}}]}`)
	send(`{"events":[{"type":"message","mode":"active","replyToken":"rt-g1","source":{"type":"group","groupId":"G77","userId":"U99"},"message":{"id":"gm1","type":"text","text":"今日寒いね"}}]}`)
	send(`{"events":[{"type":"message","mode":"active","replyToken":"rt-g2","source":{"type":"group","groupId":"G77","userId":"U99"},"message":{"id":"img-102","type":"image","contentProvider":{"type":"line"}}}]}`)

	stMid := store.State()
	if len(stMid.KnownGroups) != 1 || stMid.KnownGroups[0].ID != "G77" || stMid.KnownGroups[0].Name != "放課後トーク" {
		t.Fatalf("expected group G77 auto-learned with name, got %+v", stMid.KnownGroups)
	}

	cfg.GroupReplyWithoutMention = true
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	send(`{"events":[{"type":"message","mode":"active","replyToken":"rt-g3","source":{"type":"group","groupId":"G77","userId":"U99"},"message":{"id":"gm2","type":"text","text":"おなかすいた"}}]}`)
	send(`{"events":[{"type":"message","mode":"active","replyToken":"rt-g4","source":{"type":"group","groupId":"G77","userId":"U99"},"message":{"id":"img-102","type":"image","contentProvider":{"type":"line"}}}]}`)

	mu.Lock()
	if len(turns) != 3 || len(replies) != 3 {
		mu.Unlock()
		t.Fatalf("expected 3 processed turns & replies, got turns=%d replies=%d (%+v)", len(turns), len(replies), turns)
	}
	if turns[0].mode != "multipart" || turns[0].inputType != "image_text" || turns[0].retention != "full" || !bytes.Equal(turns[0].imageBytes, testPNG) {
		mu.Unlock()
		t.Fatalf("unexpected 1-on-1 image turn: %+v", turns[0])
	}
	if turns[1].inputType != "text" || turns[1].retention != "none" || !strings.Contains(turns[1].text, "発言者: 花子") {
		mu.Unlock()
		t.Fatalf("unexpected group unmentioned text turn: %+v", turns[1])
	}
	if turns[2].mode != "multipart" || turns[2].inputType != "image_text" || turns[2].retention != "none" || turns[2].speech != "none" || !bytes.Equal(turns[2].imageBytes, testPNG) {
		mu.Unlock()
		t.Fatalf("unexpected group image turn: %+v", turns[2])
	}
	mu.Unlock()

	send(`{"events":[{"type":"leave","mode":"active","source":{"type":"group","groupId":"G77"}}]}`)
	if len(store.State().KnownGroups) != 0 {
		t.Fatalf("expected G77 removed after leave event, got %+v", store.State().KnownGroups)
	}
}
