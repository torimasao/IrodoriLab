package linebridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"irodori-lab/internal/codie"
)

func TestServicePreviewPushRemarkAndScheduler(t *testing.T) {
	var (
		mu          sync.Mutex
		pushes      []string
		remarks     []string
		turnSpeech  []string
		turnRetent  []string
		replyLength = 40
	)

	codieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":2}}`))
		case codie.Prefix + "/data/user/character/list":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"slot_number":2,"cloud_id":"char-2"}]}`))
		case codie.Prefix + "/data/user/ai/backend":
			_, _ = w.Write([]byte(`{"success":true,"data":{"active_state":"Idle"}}`))
		case codie.Prefix + "/data/user/chat/turns":
			var req struct {
				Output struct {
					Speech string `json:"speech"`
				} `json:"output"`
				Retention string `json:"retention"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			turnSpeech = append(turnSpeech, req.Output.Speech)
			turnRetent = append(turnRetent, req.Retention)
			l := replyLength
			mu.Unlock()
			msg := "外はあと少しで雨が降りそうだよ。出かけるなら傘持っていくの忘れずにね！"
			if l > 200 {
				msg = strings.Repeat("あ", 230)
			}
			resp, _ := json.Marshal(map[string]any{
				"success": true,
				"data": map[string]any{
					"turn_id":        "turn-1",
					"state":          "completed",
					"assistant_text": "「" + msg + "」",
				},
			})
			_, _ = w.Write(resp)
		case codie.Prefix + "/data/user/agent/results":
			var req struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			remarks = append(remarks, req.Text)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer codieSrv.Close()

	lineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/bot/message/push" {
			var req struct {
				Messages []struct {
					Text string `json:"text"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Messages) > 0 {
				pushes = append(pushes, req.Messages[0].Text)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer lineSrv.Close()

	topicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/search":
			_, _ = w.Write([]byte(`{"results":[{"name":"Tokyo","latitude":35.68,"longitude":139.76,"country":"Japan"}]}`))
		case "/v1/forecast":
			_, _ = w.Write([]byte(`{"current":{"time":"2026-12-08T10:00","temperature_2m":14.0,"apparent_temperature":13.0,"precipitation":0.0,"weather_code":3},"hourly":{"time":["2026-12-08T10:00","2026-12-08T12:00"],"temperature_2m":[14.0,13.5],"precipitation_probability":[30,75],"precipitation":[0.0,1.0],"weather_code":[3,61]},"daily":{"time":["2026-12-08"],"weather_code":[61],"temperature_2m_max":[15.0],"temperature_2m_min":[8.0],"precipitation_probability_max":[75]}}`))
		default:
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<rss version="2.0"><channel><item><title>テスト話題ニュース</title><link>https://example.com/news</link><description>説明</description></item></channel></rss>`))
		}
	}))
	defer topicSrv.Close()

	loc := testJSTLocation(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, loc)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.SaveToDeviceHistory = false
	sec := Secrets{
		ChannelAccessToken: "tok-secret-1234",
		ChannelSecret:      "sec-secret-5678",
		UserID:             "U00009999",
	}
	store := MemoryStore(cfg, sec, State{})
	svc := NewService(store)
	svc.Now = func() time.Time { return now }
	svc.Fetcher = NewTopicFetcher()
	svc.Fetcher.HTTP = topicSrv.Client()
	svc.Fetcher.GeocodeBase = topicSrv.URL
	svc.Fetcher.ForecastBase = topicSrv.URL
	svc.Fetcher.GoogleNewsBase = topicSrv.URL
	svc.Fetcher.BingNewsBase = topicSrv.URL
	svc.Line = NewLineClient()
	svc.Line.BaseURL = lineSrv.URL
	svc.Line.HTTP = lineSrv.Client()
	svc.ClientFactory = func(Config) (*codie.Client, string, error) {
		return codie.New(codieSrv.URL, codie.Credentials{UserID: "u1", Secret: "s1"}), codieSrv.URL, nil
	}

	prevRes, err := svc.PreviewProactive(context.Background(), "auto")
	if err != nil {
		t.Fatal(err)
	}
	if prevRes.Sent || prevRes.MonthlyPushUsed != 0 || strings.HasPrefix(prevRes.Message, "「") {
		t.Fatalf("unexpected preview result: %+v", prevRes)
	}

	pushRes, err := svc.TriggerProactiveNow(context.Background(), "auto")
	if err != nil {
		t.Fatal(err)
	}
	if !pushRes.Sent || pushRes.SavedToDevice || pushRes.MonthlyPushUsed != 1 {
		t.Fatalf("unexpected push result: %+v", pushRes)
	}

	cfg.SaveToDeviceHistory = true
	_ = store.SaveConfig(cfg)
	mu.Lock()
	replyLength = 230
	mu.Unlock()
	pushRes2, err := svc.TriggerProactiveNow(context.Background(), "news")
	if err != nil {
		t.Fatal(err)
	}
	if !pushRes2.SavedToDevice || pushRes2.MonthlyPushUsed != 2 {
		t.Fatalf("expected SavedToDevice=true and monthly=2, got %+v", pushRes2)
	}

	mu.Lock()
	if len(pushes) != 2 || len([]rune(pushes[1])) != 230 {
		mu.Unlock()
		t.Fatalf("expected 2 pushes and full 230-rune second push, got len=%d", len(pushes))
	}
	if len(remarks) != 1 || len([]rune(remarks[0])) > 200 {
		mu.Unlock()
		t.Fatalf("expected 1 truncated PublishRemark <=200 runes, got %v", remarks)
	}
	for i := range turnSpeech {
		if turnSpeech[i] != "none" || turnRetent[i] != "none" {
			mu.Unlock()
			t.Fatalf("internal generation turn must use speech=none retention=none, got %v / %v", turnSpeech, turnRetent)
		}
	}
	mu.Unlock()

	mu.Lock()
	replyLength = 40
	mu.Unlock()
	dueAt := now.Add(30 * time.Minute)
	st := State{
		ScheduleDate: "2026-12-08",
		MonthKey:     "2026-12",
		Slots: []Slot{
			{Index: 0, ScheduledAt: dueAt, Status: SlotStatusPending},
		},
	}
	_ = store.SaveState(st)
	now = dueAt.Add(1 * time.Minute)
	svc.StepScheduler(context.Background())
	afterSt := store.State()
	if afterSt.Slots[0].Status != SlotStatusSent {
		t.Fatalf("expected slot 0 marked sent by StepScheduler, got %+v", afterSt.Slots[0])
	}
}

func TestStandalonePairingAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/auth/bootstrap":
			_, _ = w.Write([]byte(`{"success":true,"data":{"user_id":"u-standalone","device_logged_in":true}}`))
		case codie.Prefix + "/auth/pair/request":
			_, _ = w.Write([]byte(`{"success":true,"data":{"challenge_id":"ch-1"}}`))
		case codie.Prefix + "/auth/pair/confirm":
			_, _ = w.Write([]byte(`{"success":true,"data":{"local_secret":"sec-perm","local_session_id":"sess-perm"}}`))
		case codie.Prefix + "/data/user/slot":
			if r.Header.Get("X-Local-User-Id") != "u-standalone" || r.Header.Get("X-Local-Sig") == "" {
				http.Error(w, `{"success":false,"code":"UNAUTHORIZED","message":"bad sig"}`, 401)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":3}}`))
		case codie.Prefix + "/data/user/ai/backend":
			_, _ = w.Write([]byte(`{"success":true,"data":{"active_state":"Idle"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := MemoryStore(DefaultConfig(), Secrets{}, State{})
	svc := NewService(store)

	uid, chal, err := svc.PairBegin(context.Background(), srv.URL)
	if err != nil || uid != "u-standalone" || chal != "ch-1" {
		t.Fatalf("PairBegin failed: uid=%s chal=%s err=%v", uid, chal, err)
	}
	if err := svc.PairConfirm(context.Background(), "123456"); err != nil {
		t.Fatalf("PairConfirm failed: %v", err)
	}
	if !store.Secrets().Masked().CodiePaired {
		t.Fatalf("expected CodiePaired=true after PairConfirm")
	}

	ds := svc.CheckDeviceStatus(context.Background())
	if !ds.Paired || !ds.Reachable || ds.Slot != 3 || ds.ActiveState != "Idle" {
		t.Fatalf("unexpected DeviceStatus after standalone pairing: %+v", ds)
	}
}

func TestServiceGroupProactiveAndQuota(t *testing.T) {
	type pushCall struct {
		to   string
		text string
	}
	var (
		mu         sync.Mutex
		pushes     []pushCall
		remarks    []string
		retentions []string
	)

	codieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case codie.Prefix + "/data/user/character/list":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"slot_number":1,"cloud_id":"char-1"}]}`))
		case codie.Prefix + "/data/user/ai/backend":
			_, _ = w.Write([]byte(`{"success":true,"data":{"active_state":"Idle"}}`))
		case codie.Prefix + "/data/user/chat/turns":
			var req struct {
				Input     struct{ Text string `json:"text"` } `json:"input"`
				Retention string                             `json:"retention"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			retentions = append(retentions, req.Retention)
			mu.Unlock()
			msg := "こんにちは！"
			if strings.Contains(req.Input.Text, "LINE グループのみんなに向けて") {
				msg = "みんな今日も楽しんでる？"
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"t-gp","state":"completed","assistant_text":"` + msg + `"}}`))
		case codie.Prefix + "/data/user/agent/results":
			var req struct{ Text string `json:"text"` }
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			remarks = append(remarks, req.Text)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer codieSrv.Close()

	lineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/bot/message/push" {
			var req struct {
				To       string                `json:"to"`
				Messages []struct{ Text string } `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if len(req.Messages) > 0 {
				pushes = append(pushes, pushCall{to: req.To, text: req.Messages[0].Text})
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer lineSrv.Close()

	loc := testJSTLocation(t)
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, loc)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.GroupProactiveEnabled = true
	cfg.MonthlyPushLimit = 10
	cfg.SaveToDeviceHistory = true

	sec := Secrets{
		ChannelAccessToken: "tok-gp",
		ChannelSecret:      "sec-gp",
		UserID:             "Uowner",
	}
	initState := State{
		ScheduleDate: "2026-12-08",
		MonthKey:     "2026-12",
		KnownGroups: []KnownGroup{
			{ID: "Cgroup888", Type: "group", Name: "開発グループ", LastSeenAt: now},
		},
		Slots: []Slot{
			{Index: 0, ScheduledAt: now.Add(-1 * time.Minute), Status: SlotStatusPending},
			{Index: 1, ScheduledAt: now.Add(1 * time.Hour), Status: SlotStatusPending},
		},
	}
	store := MemoryStore(cfg, sec, initState)
	svc := NewService(store)
	svc.Now = func() time.Time { return now }
	svc.Fetcher = NewTopicFetcher()
	svc.Fetcher.HTTP = lineSrv.Client()
	svc.Line = NewLineClient()
	svc.Line.BaseURL = lineSrv.URL
	svc.Line.HTTP = lineSrv.Client()
	svc.ClientFactory = func(Config) (*codie.Client, string, error) {
		return codie.New(codieSrv.URL, codie.Credentials{UserID: "u1", Secret: "s1"}), codieSrv.URL, nil
	}

	prevRes, err := svc.PreviewProactiveForTarget(context.Background(), "hobby", "group")
	if err != nil || prevRes.Target != "group" || prevRes.Sent || prevRes.Message != "みんな今日も楽しんでる？" {
		t.Fatalf("unexpected group preview: %+v err=%v", prevRes, err)
	}

	svc.StepScheduler(context.Background())
	stAfter := store.State()
	if stAfter.MonthlyPushUsed != 2 {
		t.Fatalf("expected MonthlyPushUsed=2 (user+group), got %d", stAfter.MonthlyPushUsed)
	}
	mu.Lock()
	if len(pushes) != 2 || pushes[0].to != "Uowner" || pushes[1].to != "Cgroup888" {
		mu.Unlock()
		t.Fatalf("unexpected pushes: %+v", pushes)
	}
	if len(remarks) != 1 || remarks[0] != "こんにちは！" {
		mu.Unlock()
		t.Fatalf("PublishRemark must NOT publish group proactive text: %+v", remarks)
	}
	for _, ret := range retentions {
		if ret != "none" {
			mu.Unlock()
			t.Fatalf("expected all proactive turns retention=none, got %v", retentions)
		}
	}
	mu.Unlock()

	cfg.MonthlyPushLimit = 3
	_ = store.SaveConfig(cfg)
	now = now.Add(65 * time.Minute)
	svc.StepScheduler(context.Background())
	if got := store.State().MonthlyPushUsed; got != 3 {
		t.Fatalf("expected MonthlyPushUsed capped at 3, got %d", got)
	}
}
