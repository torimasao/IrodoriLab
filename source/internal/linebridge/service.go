package linebridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"irodori-lab/internal/codie"
)

// EventEntry is a safe, secret-redacted log line shown in the LINE tab UI.
type EventEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// DeviceStatus describes connectivity to CODE27 and pairing availability.
type DeviceStatus struct {
	Paired      bool   `json:"paired"`
	DeviceURL   string `json:"device_url"`
	WeatherCity string `json:"weather_city"`
	Reachable   bool   `json:"reachable"`
	Slot        int    `json:"slot,omitempty"`
	ActiveState string `json:"active_state,omitempty"`
	Error       string `json:"error,omitempty"`
}

// TopicTestResult returns fetched weather, interest-keyword news, general news, and lifestyle trends.
type TopicTestResult struct {
	City          string        `json:"city"`
	Weather       *WeatherBrief `json:"weather,omitempty"`
	WeatherError  string        `json:"weather_error,omitempty"`
	InterestNews  []NewsItem    `json:"interest_news,omitempty"`
	InterestError string        `json:"interest_error,omitempty"`
	News          []NewsItem    `json:"news,omitempty"`
	NewsError     string        `json:"news_error,omitempty"`
	TrendNews     []NewsItem    `json:"trend_news,omitempty"`
}

// ProactiveResult summarizes a previewed or pushed proactive LINE message.
type ProactiveResult struct {
	Target          string         `json:"target,omitempty"`
	DryRun          bool           `json:"dry_run"`
	Sent            bool           `json:"sent"`
	GroupSent       bool           `json:"group_sent,omitempty"`
	GroupMessage    string         `json:"group_message,omitempty"`
	GroupError      string         `json:"group_error,omitempty"`
	SavedToDevice   bool           `json:"saved_to_device"`
	DeviceSaveError string         `json:"device_save_error,omitempty"`
	Selection       TopicSelection `json:"selection"`
	Prompt          string         `json:"prompt"`
	Message         string         `json:"message"`
	MonthlyPushUsed int            `json:"monthly_push_used"`
	MonthlyLimit    int            `json:"monthly_limit"`
}

// QuickStatus is embedded into IrodoriLab's lightweight /api/state payload without network calls.
type QuickStatus struct {
	Enabled         bool   `json:"enabled"`
	WebhookEnabled  bool   `json:"webhook_enabled"`
	WebhookActive   bool   `json:"webhook_active"`
	WebhookPort     int    `json:"webhook_port"`
	Paired          bool   `json:"paired"`
	LineReady       bool   `json:"line_ready"`
	TodaySent       int    `json:"today_sent"`
	DailyCount      int    `json:"daily_count"`
	MonthlyPushUsed int    `json:"monthly_push_used"`
	MonthlyLimit    int    `json:"monthly_limit"`
	WebhookError    string `json:"webhook_error,omitempty"`
}

// DashboardSnapshot is returned by GET /api/line/status for the LINE tab UI.
type DashboardSnapshot struct {
	Version              string           `json:"version"`
	LineRoot             string           `json:"line_root"`
	PendingPairActive    bool             `json:"pending_pair_active"`
	PendingPairDeviceURL string           `json:"pending_pair_device_url,omitempty"`
	Config               Config           `json:"config"`
	Secrets              MaskedSecrets    `json:"secrets"`
	State                State            `json:"state"`
	Device               DeviceStatus     `json:"device"`
	EffectiveCity        string           `json:"effective_city"`
	TodaySentCount       int              `json:"today_sent_count"`
	WebhookURL           string           `json:"webhook_url"`
	WebhookActive        bool             `json:"webhook_active"`
	WebhookError         string           `json:"webhook_error,omitempty"`
	LastProactive        *ProactiveResult `json:"last_proactive,omitempty"`
	Events               []EventEntry     `json:"events"`
}

type pendingPair struct {
	DeviceURL   string
	UserID      string
	ChallengeID string
	CreatedAt   time.Time
}

// Service coordinates the proactive scheduler, topic fetching, CODE27 calls, and LINE Webhook server.
type Service struct {
	Version       string
	Store         *Store
	Fetcher       *TopicFetcher
	Line          *LineClient
	Now           func() time.Time
	ClientFactory func(cfg Config) (*codie.Client, string, error)

	ctx    context.Context
	cancel context.CancelFunc

	proactiveMu sync.Mutex
	mu          sync.Mutex
	events      []EventEntry
	lastResult  *ProactiveResult

	webhookMu      sync.Mutex
	webhookSrv     *http.Server
	webhookHandler *WebhookHandler
	webhookPort    int
	webhookLive    bool
	webhookErr     string

	devClient *codie.Client
	devKey    string
	pending   *pendingPair
}

// NewService constructs a Service instance. Call Start() to run background scheduling.
func NewService(store *Store) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		Version: AppVersion,
		Store:   store,
		Fetcher: NewTopicFetcher(),
		Line:    NewLineClient(),
		Now:     time.Now,
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (s *Service) BaseContext() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SetWebhookRuntime updates the UI-visible webhook server status.
func (s *Service) SetWebhookRuntime(active bool, errText string) {
	s.mu.Lock()
	s.webhookLive = active
	s.webhookErr = errText
	s.mu.Unlock()
}

// AddEvent appends a secret-redacted log entry to memory.
func (s *Service) AddEvent(level, message string) {
	cleaned := CleanLogText(message)
	for _, sec := range s.Store.Secrets().SecretValues() {
		if len(sec) >= 4 {
			cleaned = strings.ReplaceAll(cleaned, sec, "[REDACTED]")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, EventEntry{
		Time:    s.now().Format("15:04:05"),
		Level:   level,
		Message: cleaned,
	})
	if len(s.events) > 80 {
		s.events = s.events[len(s.events)-80:]
	}
}

// RecordUserInteraction updates the timestamp of the latest user LINE interaction.
func (s *Service) RecordUserInteraction() {
	now := s.now()
	s.proactiveMu.Lock()
	defer s.proactiveMu.Unlock()
	st := s.Store.State()
	st.LastUserInteractionAt = &now
	_ = s.Store.SaveState(st)
}

func maskGroupID(id string) string {
	id = strings.TrimSpace(id)
	r := []rune(id)
	if len(r) <= 8 {
		return "****"
	}
	return string(r[:2]) + "****" + string(r[len(r)-4:])
}

// RecordKnownGroup learns a group/room ID (and best-effort group name) seen in LINE Webhook events.
func (s *Service) RecordKnownGroup(ctx context.Context, sourceType, groupOrRoomID string) {
	groupOrRoomID = strings.TrimSpace(groupOrRoomID)
	if groupOrRoomID == "" {
		return
	}
	var cachedName string
	curSt := s.Store.State()
	for _, g := range curSt.KnownGroups {
		if g.ID == groupOrRoomID && g.Name != "" {
			cachedName = g.Name
			break
		}
	}
	sec := s.Store.Secrets()
	name := cachedName
	if name == "" && sourceType == "group" && strings.TrimSpace(sec.ChannelAccessToken) != "" {
		nameCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if fetched, err := s.Line.GetGroupName(nameCtx, sec.ChannelAccessToken, groupOrRoomID); err == nil && fetched != "" {
			name = fetched
		}
		cancel()
	}

	s.proactiveMu.Lock()
	st := s.Store.State()
	isNew := st.UpsertKnownGroup(groupOrRoomID, sourceType, name, s.now())
	_ = s.Store.SaveState(st)
	s.proactiveMu.Unlock()

	if isNew {
		label := maskGroupID(groupOrRoomID)
		if name != "" {
			label = name + " (" + label + ")"
		}
		s.AddEvent("info", "LINEグループを検出・登録しました: "+label)
	}
}

// RemoveKnownGroup removes a group/room ID when the bot leaves.
func (s *Service) RemoveKnownGroup(groupOrRoomID string) {
	groupOrRoomID = strings.TrimSpace(groupOrRoomID)
	if groupOrRoomID == "" {
		return
	}
	s.proactiveMu.Lock()
	st := s.Store.State()
	removed := st.RemoveKnownGroup(groupOrRoomID)
	if removed {
		_ = s.Store.SaveState(st)
	}
	s.proactiveMu.Unlock()
	if removed {
		s.AddEvent("info", "グループ退出を検出したため登録を解除しました: "+maskGroupID(groupOrRoomID))
	}
}

func resolveGroupTarget(cfg Config, st State) (id, label string) {
	targetID := strings.TrimSpace(cfg.GroupProactiveTargetID)
	if targetID != "" {
		for _, g := range st.KnownGroups {
			if g.ID == targetID && g.Name != "" {
				return targetID, g.Name
			}
		}
		return targetID, maskGroupID(targetID)
	}
	if len(st.KnownGroups) > 0 {
		g := st.KnownGroups[0]
		if g.Name != "" {
			return g.ID, g.Name
		}
		return g.ID, maskGroupID(g.ID)
	}
	return "", ""
}

func (s *Service) EffectiveCity(cfg Config) string {
	if strings.TrimSpace(cfg.WeatherCity) != "" {
		return strings.TrimSpace(cfg.WeatherCity)
	}
	return "東京"
}

// DeviceClient returns a cached or newly constructed CODE27 client using saved standalone credentials.
func (s *Service) DeviceClient() (*codie.Client, string, error) {
	cfg := s.Store.Config()
	if s.ClientFactory != nil {
		return s.ClientFactory(cfg)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.DeviceURL), "/")
	if baseURL == "" {
		return nil, "", errors.New("CODE27 本体の URL が未設定です（タブ4で入力・ペアリングしてください）")
	}
	sec := s.Store.Secrets()
	if strings.TrimSpace(sec.CodieCred.UserID) == "" || strings.TrimSpace(sec.CodieCred.Secret) == "" {
		return nil, "", errors.New("CODE27 本体とのペアリングが未完了です（タブ4で6桁コードペアリングを実行してください）")
	}
	cacheKey := baseURL + "|" + sec.CodieCred.UserID + "|" + sec.CodieCred.Secret + "|" + sec.CodieCred.Session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devClient != nil && s.devKey == cacheKey {
		return s.devClient, baseURL, nil
	}
	c := codie.New(baseURL, sec.CodieCred)
	s.devClient = c
	s.devKey = cacheKey
	return c, baseURL, nil
}

func (s *Service) invalidateDeviceClient() {
	s.mu.Lock()
	s.devClient = nil
	s.devKey = ""
	s.mu.Unlock()
}

// PairBegin saves deviceURL and initiates 6-digit pairing with the CODE27 device.
func (s *Service) PairBegin(ctx context.Context, deviceURL string) (string, string, error) {
	deviceURL = strings.TrimRight(strings.TrimSpace(deviceURL), "/")
	if deviceURL == "" {
		return "", "", errors.New("CODE27 本体の URL（例: http://192.168.1.50:18081）を入力してください")
	}
	cfg := s.Store.Config()
	cfg.DeviceURL = deviceURL
	if err := s.Store.SaveConfig(cfg); err != nil {
		return "", "", err
	}
	client := codie.New(deviceURL, codie.Credentials{})
	uid, challengeID, err := client.PairBegin(ctx)
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	s.pending = &pendingPair{
		DeviceURL:   deviceURL,
		UserID:      uid,
		ChallengeID: challengeID,
		CreatedAt:   s.now(),
	}
	s.mu.Unlock()
	s.AddEvent("info", "CODE27 ペアリングコード発行を要求しました（本体画面に表示された6桁を入力してください）")
	return uid, challengeID, nil
}

// PairConfirm submits the 6-digit pairing code and persists permanent credentials into vault.bin.
func (s *Service) PairConfirm(ctx context.Context, pairingCode string) error {
	code := strings.TrimSpace(pairingCode)
	if code == "" || len(code) > 32 {
		return errors.New("6桁のペアリングコードを入力してください")
	}
	s.mu.Lock()
	p := s.pending
	s.mu.Unlock()
	if p == nil || p.ChallengeID == "" || s.now().Sub(p.CreatedAt) > 15*time.Minute {
		return errors.New("ペアリング要求が見つからないか期限切れです。先に「ペアリングコードを発行」を押してください")
	}
	client := codie.New(p.DeviceURL, codie.Credentials{})
	cred, err := client.PairConfirm(ctx, p.UserID, p.ChallengeID, code)
	if err != nil {
		return err
	}
	if err := s.Store.SaveCodieCredentials(cred); err != nil {
		return err
	}
	s.mu.Lock()
	s.pending = nil
	s.devClient = nil
	s.devKey = ""
	s.mu.Unlock()
	s.AddEvent("info", "CODE27 本体とのペアリングを完了しました")
	return nil
}

// SyncWebhookServer starts, restarts, or stops the isolated LINE Webhook HTTP server according to Config.
func (s *Service) SyncWebhookServer() {
	cfg := s.Store.Config()
	s.webhookMu.Lock()
	defer s.webhookMu.Unlock()

	if !cfg.WebhookEnabled {
		s.stopWebhookLocked()
		s.SetWebhookRuntime(false, "")
		return
	}
	if s.webhookSrv != nil && s.webhookPort == cfg.WebhookPort {
		return
	}
	s.stopWebhookLocked()

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.WebhookPort)
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		s.SetWebhookRuntime(false, err.Error())
		s.AddEvent("error", fmt.Sprintf("Webhookポート(%d)の待ち受け開始に失敗: %s", cfg.WebhookPort, err.Error()))
		return
	}
	wh := NewWebhookHandler(s)
	srv := &http.Server{
		Handler:           wh,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16384,
	}
	s.webhookSrv = srv
	s.webhookHandler = wh
	s.webhookPort = cfg.WebhookPort
	s.SetWebhookRuntime(true, "")
	s.AddEvent("info", fmt.Sprintf("LINE Webhook を http://%s/line/webhook で待機開始しました", addr))

	go func(boundSrv *http.Server, boundLn net.Listener, port int) {
		if err := boundSrv.Serve(boundLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.SetWebhookRuntime(false, err.Error())
			s.AddEvent("error", fmt.Sprintf("LINE Webhook サーバー停止 (port %d): %s", port, err.Error()))
		}
	}(srv, ln, cfg.WebhookPort)
}

func (s *Service) stopWebhookLocked() {
	if s.webhookSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.webhookSrv.Shutdown(ctx)
		cancel()
		if s.webhookHandler != nil {
			s.webhookHandler.WaitIdle()
		}
		s.webhookSrv = nil
		s.webhookHandler = nil
		s.webhookPort = 0
	}
}

// KeepAliveNeeded reports whether LINE proactive scheduling or Webhook listening requires background keepalive.
func (s *Service) KeepAliveNeeded() bool {
	cfg := s.Store.Config()
	return cfg.Enabled || cfg.WebhookEnabled
}

// CheckDeviceStatus probes CODE27 connectivity and active_state.
func (s *Service) CheckDeviceStatus(ctx context.Context) DeviceStatus {
	cfg := s.Store.Config()
	sec := s.Store.Secrets()
	ds := DeviceStatus{
		Paired:      s.ClientFactory != nil || (strings.TrimSpace(sec.CodieCred.UserID) != "" && strings.TrimSpace(sec.CodieCred.Secret) != ""),
		DeviceURL:   cfg.DeviceURL,
		WeatherCity: s.EffectiveCity(cfg),
	}
	client, baseURL, err := s.DeviceClient()
	if baseURL != "" {
		ds.DeviceURL = baseURL
	}
	if err != nil {
		ds.Error = err.Error()
		return ds
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	slot, err := client.Slot(probeCtx)
	if err != nil {
		ds.Error = err.Error()
		return ds
	}
	state, err := client.BackendState(probeCtx)
	if err != nil {
		ds.Error = err.Error()
		return ds
	}
	ds.Reachable = true
	ds.Slot = slot
	ds.ActiveState = state
	return ds
}

// Start initializes today's schedule and begins the 30-second background scheduler loop.
func (s *Service) Start() {
	s.proactiveMu.Lock()
	st := s.Store.State()
	cfg := s.Store.Config()
	if EnsureDailyState(&st, s.now(), cfg, rand.Reader) {
		_ = s.Store.SaveState(st)
	}
	s.proactiveMu.Unlock()

	ver := s.Version
	if ver == "" {
		ver = AppVersion
	}
	s.AddEvent("info", fmt.Sprintf("Irodori Lab LINE連携機能 (%s) を初期化しました", ver))
	go s.schedulerLoop()
}

// Close stops background scheduler loops and the Webhook HTTP listener.
func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.webhookMu.Lock()
	s.stopWebhookLocked()
	s.webhookMu.Unlock()
	s.SetWebhookRuntime(false, "")
}

func (s *Service) schedulerLoop() {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.BaseContext().Done():
			return
		case <-tick.C:
			s.StepScheduler(s.BaseContext())
		}
	}
}

// StepScheduler runs one scheduler cycle (exposed for deterministic unit testing).
func (s *Service) StepScheduler(ctx context.Context) {
	s.proactiveMu.Lock()
	now := s.now()
	cfg := s.Store.Config()
	st := s.Store.State()
	if EnsureDailyState(&st, now, cfg, rand.Reader) {
		_ = s.Store.SaveState(st)
	}
	if !cfg.Enabled {
		s.proactiveMu.Unlock()
		return
	}
	idx, due := NextDueSlot(&st, now, cfg)
	if !due {
		s.proactiveMu.Unlock()
		return
	}
	if st.LastUserInteractionAt != nil && now.Sub(*st.LastUserInteractionAt) < 15*time.Minute {
		_, winEnd := activeWindowBounds(now, cfg.StartHour, cfg.EndHour)
		deferred := st.LastUserInteractionAt.Add(15 * time.Minute)
		if deferred.After(st.Slots[idx].ScheduledAt) && deferred.Before(winEnd) {
			st.Slots[idx].ScheduledAt = deferred
			_ = s.Store.SaveState(st)
			s.proactiveMu.Unlock()
			s.AddEvent("info", fmt.Sprintf("直近のLINE会話直後のため自発枠#%dを %s へ延期しました", idx+1, deferred.Format("15:04")))
			return
		}
	}
	if err := CanConsumePush(&st, now, cfg); err != nil {
		st.Slots[idx].Status = SlotStatusSkippedLimit
		st.Slots[idx].Error = err.Error()
		_ = s.Store.SaveState(st)
		s.proactiveMu.Unlock()
		s.AddEvent("warn", err.Error())
		return
	}
	s.proactiveMu.Unlock()

	runCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	if _, err := s.runProactive(runCtx, "auto", "user", false, idx, true); err != nil {
		s.AddEvent("warn", fmt.Sprintf("自発送信待機/失敗 (枠#%d): %s", idx+1, err.Error()))
	}
}

// TestTopics fetches live weather, interest-keyword news, general news, and trends without contacting CODE27 or LINE.
func (s *Service) TestTopics(ctx context.Context) TopicTestResult {
	cfg := s.Store.Config()
	city := s.EffectiveCity(cfg)
	st := s.Store.State()
	sentKeys := st.SentTopicKeySet(s.now())

	res := TopicTestResult{City: city}
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		wCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		w, err := s.Fetcher.FetchWeather(wCtx, city)
		if err != nil {
			res.WeatherError = err.Error()
		} else {
			res.Weather = w
		}
	}()
	go func() {
		defer wg.Done()
		if len(cfg.TopicKeywords) == 0 {
			return
		}
		iCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		items, err := s.Fetcher.FetchInterestNews(iCtx, cfg.TopicKeywords, sentKeys)
		if err != nil {
			res.InterestError = err.Error()
		} else {
			res.InterestNews = items
		}
	}()
	go func() {
		defer wg.Done()
		nCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		items, err := s.Fetcher.FetchNews(nCtx, cfg.TopicKeywords, sentKeys)
		if err != nil {
			res.NewsError = err.Error()
		} else {
			res.News = items
		}
	}()
	go func() {
		defer wg.Done()
		tCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if items, err := s.Fetcher.FetchLightTrendNews(tCtx, sentKeys); err == nil {
			res.TrendNews = items
		}
	}()
	wg.Wait()
	return res
}

// PreviewProactive generates a 1-on-1 proactive character message without sending to LINE.
func (s *Service) PreviewProactive(ctx context.Context, forcedMode string) (ProactiveResult, error) {
	return s.PreviewProactiveForTarget(ctx, forcedMode, "user")
}

// PreviewProactiveForTarget generates a proactive message preview for target ("user" or "group").
func (s *Service) PreviewProactiveForTarget(ctx context.Context, forcedMode, target string) (ProactiveResult, error) {
	return s.runProactive(ctx, forcedMode, target, true, -1, false)
}

// TriggerProactiveNow generates a 1-on-1 proactive message and immediately sends it via LINE Push API.
func (s *Service) TriggerProactiveNow(ctx context.Context, forcedMode string) (ProactiveResult, error) {
	return s.TriggerProactiveNowForTarget(ctx, forcedMode, "user")
}

// TriggerProactiveNowForTarget generates and pushes a proactive message immediately to target ("user" or "group").
func (s *Service) TriggerProactiveNowForTarget(ctx context.Context, forcedMode, target string) (ProactiveResult, error) {
	return s.runProactive(ctx, forcedMode, target, false, -1, false)
}

func (s *Service) runProactive(ctx context.Context, forcedMode, target string, dryRun bool, slotIdx int, requireIdle bool) (ProactiveResult, error) {
	s.proactiveMu.Lock()
	defer s.proactiveMu.Unlock()

	if target == "" {
		target = "user"
	}
	now := s.now()
	cfg := s.Store.Config()
	sec := s.Store.Secrets()
	st := s.Store.State()
	EnsureDailyState(&st, now, cfg, rand.Reader)

	out := ProactiveResult{
		Target:          target,
		DryRun:          dryRun,
		MonthlyPushUsed: st.MonthlyPushUsed,
		MonthlyLimit:    cfg.MonthlyPushLimit,
	}

	groupID, groupLabel := resolveGroupTarget(cfg, st)

	if target == "group" {
		if !dryRun {
			if err := CanConsumePush(&st, now, cfg); err != nil {
				return out, err
			}
			if strings.TrimSpace(sec.ChannelAccessToken) == "" {
				return out, errors.New("LINE チャネルアクセストークンが未設定です")
			}
		}
		if groupID == "" && !dryRun {
			return out, errors.New("送信先のグループがまだ検出されていません。Botが参加しているグループで誰かが1回発言するか、設定欄にグループIDを指定してください")
		}
	} else if !dryRun {
		if err := CanConsumePush(&st, now, cfg); err != nil {
			if slotIdx >= 0 && slotIdx < len(st.Slots) {
				st.Slots[slotIdx].Status = SlotStatusSkippedLimit
				st.Slots[slotIdx].Error = err.Error()
				_ = s.Store.SaveState(st)
			}
			return out, err
		}
		if strings.TrimSpace(sec.ChannelAccessToken) == "" {
			return out, errors.New("LINE チャネルアクセストークンが未設定です")
		}
		canGroupOnly := slotIdx >= 0 && cfg.GroupProactiveEnabled && groupID != ""
		if strings.TrimSpace(sec.UserID) == "" && !canGroupOnly {
			return out, errors.New("LINE ユーザーIDが未設定です")
		}
	}

	client, _, err := s.DeviceClient()
	if err != nil {
		return out, err
	}

	if requireIdle {
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		activeState, bErr := client.BackendState(probeCtx)
		cancel()
		if bErr != nil {
			return out, fmt.Errorf("本体状態確認失敗: %w", bErr)
		}
		if activeState != "Idle" {
			return out, fmt.Errorf("本体が会話中 (%s) のため次回チェックへ持ち越します", activeState)
		}
	}

	city := s.EffectiveCity(cfg)
	sentKeys := st.SentTopicKeySet(now)
	var (
		weather      *WeatherBrief
		interestNews []NewsItem
		generalNews  []NewsItem
		trendNews    []NewsItem
	)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		wCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if w, wErr := s.Fetcher.FetchWeather(wCtx, city); wErr == nil {
			weather = w
		}
	}()
	go func() {
		defer wg.Done()
		if len(cfg.TopicKeywords) == 0 {
			return
		}
		iCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if items, iErr := s.Fetcher.FetchInterestNews(iCtx, cfg.TopicKeywords, sentKeys); iErr == nil {
			interestNews = items
		}
	}()
	go func() {
		defer wg.Done()
		nCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if items, nErr := s.Fetcher.FetchNews(nCtx, cfg.TopicKeywords, sentKeys); nErr == nil {
			generalNews = items
		}
	}()
	go func() {
		defer wg.Done()
		tCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if items, tErr := s.Fetcher.FetchLightTrendNews(tCtx, sentKeys); tErr == nil {
			trendNews = items
		}
	}()
	wg.Wait()

	selIdx := slotIdx
	if selIdx < 0 {
		selIdx = countSentSlots(st.Slots)
	}
	sel := SelectTopicWithVariety(now, selIdx, len(st.Slots), forcedMode, weather, interestNews, generalNews, trendNews, cfg.TopicKeywords, st.LastWeatherTopicAt, st.RecentMessages)
	var prompt string
	if target == "group" {
		prompt = BuildGroupProactivePrompt(now, sel, st.RecentMessages)
	} else {
		prompt = BuildProactivePrompt(now, sel, st.RecentMessages)
	}
	out.Selection = sel
	out.Prompt = prompt

	if target == "group" {
		turn, gErr := client.StartTurn(ctx, prompt, nil, "none", "none", false)
		if gErr == nil {
			turn, gErr = client.WaitTurn(ctx, turn, nil)
		}
		if gErr != nil {
			return out, fmt.Errorf("CODE27 グループメッセージ生成失敗: %w", gErr)
		}
		msg := CleanGeneratedMessage(turn.Text)
		if msg == "" {
			return out, errors.New("CODE27 から空のメッセージが返されました")
		}
		out.Message = msg
		if dryRun {
			s.mu.Lock()
			copied := out
			s.lastResult = &copied
			s.mu.Unlock()
			s.AddEvent("info", fmt.Sprintf("グループ向け話題プレビューを生成しました [%s]", sel.Mode))
			return out, nil
		}
		if err := s.Line.PushText(ctx, sec.ChannelAccessToken, groupID, msg); err != nil {
			return out, err
		}
		RecordPushConsumed(&st, now)
		if sel.TopicKey != "" {
			st.MarkTopicSent(sel.TopicKey, sel.TopicTitle, now)
		}
		st.AppendRecent(sel.Mode, msg, now)
		_ = s.Store.SaveState(st)
		out.Sent = true
		out.GroupSent = true
		out.GroupMessage = msg
		out.MonthlyPushUsed = st.MonthlyPushUsed
		s.mu.Lock()
		copied := out
		s.lastResult = &copied
		s.mu.Unlock()
		s.AddEvent("info", fmt.Sprintf("グループ(%s)へ自発テストを送信しました [%s] (今月 %d/%d通 / retention=none)", groupLabel, sel.Mode, st.MonthlyPushUsed, cfg.MonthlyPushLimit))
		return out, nil
	}

	userSent := false
	if dryRun || strings.TrimSpace(sec.UserID) != "" {
		turn, err := client.StartTurn(ctx, prompt, nil, "none", "none", false)
		if err == nil {
			turn, err = client.WaitTurn(ctx, turn, nil)
		}
		if err != nil {
			if !dryRun && slotIdx >= 0 && slotIdx < len(st.Slots) {
				st.Slots[slotIdx].Status = SlotStatusFailed
				st.Slots[slotIdx].Error = err.Error()
				_ = s.Store.SaveState(st)
			}
			return out, fmt.Errorf("CODE27 メッセージ生成失敗: %w", err)
		}

		msg := CleanGeneratedMessage(turn.Text)
		if msg == "" {
			return out, errors.New("CODE27 から空のメッセージが返されました")
		}
		out.Message = msg

		if dryRun {
			s.mu.Lock()
			copied := out
			s.lastResult = &copied
			s.mu.Unlock()
			s.AddEvent("info", fmt.Sprintf("話題プレビューを生成しました [%s]", sel.Mode))
			return out, nil
		}

		if err := s.Line.PushText(ctx, sec.ChannelAccessToken, sec.UserID, msg); err != nil {
			if slotIdx >= 0 && slotIdx < len(st.Slots) {
				st.Slots[slotIdx].Status = SlotStatusFailed
				st.Slots[slotIdx].Error = err.Error()
				_ = s.Store.SaveState(st)
			}
			return out, err
		}
		userSent = true
		RecordPushConsumed(&st, now)
		if strings.HasPrefix(sel.Mode, "weather") {
			tNow := now
			st.LastWeatherTopicAt = &tNow
		}
		if sel.TopicKey != "" {
			st.MarkTopicSent(sel.TopicKey, sel.TopicTitle, now)
		}
		st.AppendRecent(sel.Mode, msg, now)
		out.Sent = true
		out.MonthlyPushUsed = st.MonthlyPushUsed
		s.AddEvent("info", fmt.Sprintf("LINE自発メッセージを送信しました [%s] (今月 %d/%d通)", sel.Mode, st.MonthlyPushUsed, cfg.MonthlyPushLimit))
	}

	if slotIdx >= 0 && !dryRun && cfg.GroupProactiveEnabled {
		if groupID == "" {
			out.GroupError = "送信先グループ未検出"
			s.AddEvent("warn", "グループ自発会話がONですが、送信先グループが未検出のためスキップしました")
		} else if qErr := CanConsumePush(&st, now, cfg); qErr != nil {
			out.GroupError = qErr.Error()
			s.AddEvent("warn", "月間Push上限のためグループ自発送信をスキップ: "+qErr.Error())
		} else {
			gPrompt := BuildGroupProactivePrompt(now, sel, st.RecentMessages)
			gTurn, gErr := client.StartTurn(ctx, gPrompt, nil, "none", "none", false)
			if gErr == nil {
				gTurn, gErr = client.WaitTurn(ctx, gTurn, nil)
			}
			if gErr != nil {
				out.GroupError = gErr.Error()
				s.AddEvent("warn", "グループ自発メッセージ生成失敗: "+gErr.Error())
			} else if gMsg := CleanGeneratedMessage(gTurn.Text); gMsg != "" {
				if pErr := s.Line.PushText(ctx, sec.ChannelAccessToken, groupID, gMsg); pErr != nil {
					out.GroupError = pErr.Error()
					s.AddEvent("warn", "グループ自発Push送信失敗: "+pErr.Error())
				} else {
					RecordPushConsumed(&st, now)
					out.GroupSent = true
					out.GroupMessage = gMsg
					out.MonthlyPushUsed = st.MonthlyPushUsed
					if out.Message == "" {
						out.Message = gMsg
						out.Sent = true
						st.AppendRecent(sel.Mode, gMsg, now)
					}
					s.AddEvent("info", fmt.Sprintf("グループ(%s)にも自発メッセージを送信しました [%s] (今月 %d/%d通 / retention=none)", groupLabel, sel.Mode, st.MonthlyPushUsed, cfg.MonthlyPushLimit))
				}
			}
		}
	}

	if slotIdx >= 0 && slotIdx < len(st.Slots) && (userSent || out.GroupSent) {
		tNow := now
		st.Slots[slotIdx].Status = SlotStatusSent
		st.Slots[slotIdx].SentAt = &tNow
		st.Slots[slotIdx].TopicKind = sel.Mode
		st.Slots[slotIdx].TopicSummary = sel.Summary
		st.Slots[slotIdx].MessagePreview = singleLinePreview(out.Message, 120)
		st.Slots[slotIdx].Error = ""
	}
	_ = s.Store.SaveState(st)

	if userSent && cfg.SaveToDeviceHistory {
		saveCtx, saveCancel := context.WithTimeout(ctx, 10*time.Second)
		scope, sErr := client.ChatScope(saveCtx)
		if sErr == nil {
			sErr = client.PublishRemark(saveCtx, scope, TruncateForPublishRemark(out.Message))
		}
		saveCancel()
		if sErr != nil {
			out.DeviceSaveError = sErr.Error()
			s.AddEvent("warn", "LINE送信成功 / 本体履歴保存はスキップ: "+sErr.Error())
		} else {
			out.SavedToDevice = true
		}
	}

	s.mu.Lock()
	copied := out
	s.lastResult = &copied
	s.mu.Unlock()

	return out, nil
}

// FallbackPush sends a 1-on-1 Push message when ReplyToken expired (only if permitted and within monthly quota).
func (s *Service) FallbackPush(ctx context.Context, userID, text string) error {
	s.proactiveMu.Lock()
	defer s.proactiveMu.Unlock()
	now := s.now()
	cfg := s.Store.Config()
	sec := s.Store.Secrets()
	st := s.Store.State()
	if err := CanConsumePush(&st, now, cfg); err != nil {
		return err
	}
	if err := s.Line.PushText(ctx, sec.ChannelAccessToken, userID, text); err != nil {
		return err
	}
	RecordPushConsumed(&st, now)
	return s.Store.SaveState(st)
}

// SendTestPing tests raw LINE Push delivery without calling CODE27.
func (s *Service) SendTestPing(ctx context.Context, customText string) (int, error) {
	s.proactiveMu.Lock()
	defer s.proactiveMu.Unlock()
	now := s.now()
	cfg := s.Store.Config()
	sec := s.Store.Secrets()
	st := s.Store.State()
	EnsureDailyState(&st, now, cfg, rand.Reader)
	if err := CanConsumePush(&st, now, cfg); err != nil {
		return st.MonthlyPushUsed, err
	}
	text := strings.TrimSpace(customText)
	if text == "" {
		text = fmt.Sprintf("Irodori Lab (CODE27 LINE連携) からの疎通テストです (%s)", now.Format("15:04"))
	}
	if err := s.Line.PushText(ctx, sec.ChannelAccessToken, sec.UserID, text); err != nil {
		return st.MonthlyPushUsed, err
	}
	RecordPushConsumed(&st, now)
	_ = s.Store.SaveState(st)
	s.AddEvent("info", fmt.Sprintf("LINE単体疎通テストを送信しました (今月 %d/%d通)", st.MonthlyPushUsed, cfg.MonthlyPushLimit))
	return st.MonthlyPushUsed, nil
}

// RegenerateTodaySchedule re-rolls remaining pending slots for today.
func (s *Service) RegenerateTodaySchedule() error {
	s.proactiveMu.Lock()
	defer s.proactiveMu.Unlock()
	cfg := s.Store.Config()
	st := s.Store.State()
	if !RegenerateRemainingSlots(&st, s.now(), cfg, rand.Reader) {
		return errors.New("本日の未送信スロットがありません")
	}
	if err := s.Store.SaveState(st); err != nil {
		return err
	}
	s.AddEvent("info", "本日の未送信スロット時刻を再抽選しました")
	return nil
}

func countSentSlots(slots []Slot) int {
	n := 0
	for _, sl := range slots {
		if sl.Status == SlotStatusSent {
			n++
		}
	}
	return n
}

// QuickStatus builds a non-blocking summary for /api/state header pills.
func (s *Service) QuickStatus() QuickStatus {
	cfg := s.Store.Config()
	sec := s.Store.Secrets()
	st := s.Store.State()
	s.mu.Lock()
	whLive := s.webhookLive
	whErr := s.webhookErr
	s.mu.Unlock()
	paired := strings.TrimSpace(sec.CodieCred.UserID) != "" && strings.TrimSpace(sec.CodieCred.Secret) != ""
	lineReady := strings.TrimSpace(sec.ChannelAccessToken) != "" && strings.TrimSpace(sec.ChannelSecret) != "" && strings.TrimSpace(sec.UserID) != ""
	return QuickStatus{
		Enabled:         cfg.Enabled,
		WebhookEnabled:  cfg.WebhookEnabled,
		WebhookActive:   whLive,
		WebhookPort:     cfg.WebhookPort,
		Paired:          paired,
		LineReady:       lineReady,
		TodaySent:       countSentSlots(st.Slots),
		DailyCount:      cfg.DailyCount,
		MonthlyPushUsed: st.MonthlyPushUsed,
		MonthlyLimit:    cfg.MonthlyPushLimit,
		WebhookError:    whErr,
	}
}

// Snapshot builds the complete non-secret status snapshot for the LINE tab UI.
func (s *Service) Snapshot(ctx context.Context, probeDevice bool) DashboardSnapshot {
	cfg := s.Store.Config()
	st := s.Store.State()
	s.proactiveMu.Lock()
	if EnsureDailyState(&st, s.now(), cfg, rand.Reader) {
		_ = s.Store.SaveState(st)
	}
	s.proactiveMu.Unlock()

	s.mu.Lock()
	events := append([]EventEntry(nil), s.events...)
	whLive := s.webhookLive
	whErr := s.webhookErr
	var lastRes *ProactiveResult
	if s.lastResult != nil {
		cp := *s.lastResult
		lastRes = &cp
	}
	pendingActive := s.pending != nil && s.now().Sub(s.pending.CreatedAt) <= 15*time.Minute
	pendingURL := ""
	if pendingActive {
		pendingURL = s.pending.DeviceURL
	}
	s.mu.Unlock()

	sec := s.Store.Secrets()
	var dev DeviceStatus
	if probeDevice {
		dev = s.CheckDeviceStatus(ctx)
	} else {
		dev = DeviceStatus{
			Paired:      s.ClientFactory != nil || (strings.TrimSpace(sec.CodieCred.UserID) != "" && strings.TrimSpace(sec.CodieCred.Secret) != ""),
			DeviceURL:   cfg.DeviceURL,
			WeatherCity: s.EffectiveCity(cfg),
		}
	}

	ver := s.Version
	if ver == "" {
		ver = AppVersion
	}
	return DashboardSnapshot{
		Version:              ver,
		LineRoot:             s.Store.Root(),
		PendingPairActive:    pendingActive,
		PendingPairDeviceURL: pendingURL,
		Config:               cfg,
		Secrets:              sec.Masked(),
		State:                st,
		Device:               dev,
		EffectiveCity:        s.EffectiveCity(cfg),
		TodaySentCount:       countSentSlots(st.Slots),
		WebhookURL:           fmt.Sprintf("http://127.0.0.1:%d/line/webhook", cfg.WebhookPort),
		WebhookActive:        whLive,
		WebhookError:         whErr,
		LastProactive:        lastRes,
		Events:               events,
	}
}

// NewWebhookHandler returns an isolated http.Handler for the Webhook listener.
func (s *Service) NewWebhookHandler() *WebhookHandler {
	return NewWebhookHandler(s)
}

var _ http.Handler = (*WebhookHandler)(nil)
