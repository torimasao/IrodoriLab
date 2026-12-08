package linebridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// WeatherBrief summarizes current observations and upcoming rain/temperature cues.
type WeatherBrief struct {
	City              string    `json:"city"`
	ResolvedLocation  string    `json:"resolved_location"`
	ObservedAt        string    `json:"observed_at"`
	Condition         string    `json:"condition"`
	WeatherCode       int       `json:"weather_code"`
	TemperatureC      float64   `json:"temperature_c"`
	ApparentTempC     float64   `json:"apparent_temp_c"`
	CurrentPrecipMM   float64   `json:"current_precip_mm"`
	TodayCondition    string    `json:"today_condition"`
	TodayHighC        float64   `json:"today_high_c"`
	TodayLowC         float64   `json:"today_low_c"`
	TodayMaxRainProb  float64   `json:"today_max_rain_prob"`
	TomorrowCondition string    `json:"tomorrow_condition,omitempty"`
	TomorrowHighC     float64   `json:"tomorrow_high_c,omitempty"`
	TomorrowLowC      float64   `json:"tomorrow_low_c,omitempty"`
	TomorrowRainProb  float64   `json:"tomorrow_rain_prob,omitempty"`
	RainingNow        bool      `json:"raining_now"`
	RainExpectedSoon  bool      `json:"rain_expected_soon"`
	RainStartHour     string    `json:"rain_start_hour,omitempty"`
	SoonMaxRainProb   float64   `json:"soon_max_rain_prob,omitempty"`
	TomorrowRain      bool      `json:"tomorrow_rain"`
	BigTempSwing      bool      `json:"big_temp_swing"`
	Hot               bool      `json:"hot"`
	Cold              bool      `json:"cold"`
	FetchedAt         time.Time `json:"fetched_at"`
}

// SummaryLine builds a compact human/prompt summary of the weather.
func (w *WeatherBrief) SummaryLine() string {
	if w == nil {
		return ""
	}
	var hints []string
	if w.RainingNow {
		hints = append(hints, fmt.Sprintf("現在雨が降っている (%.1fmm)", w.CurrentPrecipMM))
	} else if w.RainExpectedSoon {
		if w.RainStartHour != "" {
			hints = append(hints, fmt.Sprintf("%s頃から雨予報 (降水確率最大%.0f%%)", w.RainStartHour, w.SoonMaxRainProb))
		} else {
			hints = append(hints, fmt.Sprintf("これから雨予報 (降水確率最大%.0f%%)", w.SoonMaxRainProb))
		}
	}
	if w.TomorrowRain {
		hints = append(hints, fmt.Sprintf("明日も雨の可能性 (降水確率%.0f%%)", w.TomorrowRainProb))
	}
	if w.BigTempSwing {
		hints = append(hints, fmt.Sprintf("今日は寒暖差が大きい (最高%.1f℃ / 最低%.1f℃)", w.TodayHighC, w.TodayLowC))
	}
	if w.Hot {
		hints = append(hints, "気温が高く暑め")
	} else if w.Cold {
		hints = append(hints, "空気が冷たく寒め")
	}
	base := fmt.Sprintf("地域=%s, 現在=%s %.1f℃ (体感%.1f℃), 今日=%s 最高%.1f℃/最低%.1f℃ (降水確率%.0f%%)",
		w.ResolvedLocation, w.Condition, w.TemperatureC, w.ApparentTempC, w.TodayCondition, w.TodayHighC, w.TodayLowC, w.TodayMaxRainProb)
	if w.TomorrowCondition != "" {
		base += fmt.Sprintf(", 明日=%s 最高%.1f℃/最低%.1f℃ (降水確率%.0f%%)", w.TomorrowCondition, w.TomorrowHighC, w.TomorrowLowC, w.TomorrowRainProb)
	}
	if len(hints) > 0 {
		base += " | 注目ポイント: " + strings.Join(hints, "; ")
	}
	return base
}

// NewsItem is a sanitized, deduplicated headline retrieved from RSS.
type NewsItem struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Media    string `json:"media,omitempty"`
	Snippet  string `json:"snippet,omitempty"`
	URL      string `json:"url,omitempty"`
	Date     string `json:"date,omitempty"`
	Source   string `json:"source"`
	Query    string `json:"query,omitempty"`
	Category string `json:"category,omitempty"` // interest | trend | general
}

// TopicSelection captures the chosen topic and evidence material for prompt building.
type TopicSelection struct {
	Mode            string        `json:"mode"` // weather_alert | weather_morning | weather_tomorrow | interest_news | light_trend | news | daily_care | hobby_question | seasonal_trivia | seasonal
	Summary         string        `json:"summary"`
	TopicKey        string        `json:"topic_key"`
	TopicTitle      string        `json:"topic_title"`
	InterestKeyword string        `json:"interest_keyword,omitempty"`
	ConversationCue string        `json:"conversation_cue,omitempty"`
	Weather         *WeatherBrief `json:"weather,omitempty"`
	News            *NewsItem     `json:"news,omitempty"`
	WeatherHint     string        `json:"weather_hint,omitempty"`
	SeasonalHint    string        `json:"seasonal_hint,omitempty"`
}

type cachedGeo struct {
	name    string
	country string
	lat     float64
	lon     float64
	expires time.Time
}

// TopicFetcher retrieves weather (Open-Meteo) and latest Japanese news (Google/Bing RSS).
type TopicFetcher struct {
	HTTP           *http.Client
	GeocodeBase    string
	ForecastBase   string
	GoogleNewsBase string
	BingNewsBase   string

	mu       sync.Mutex
	geoCache map[string]cachedGeo
}

// NewTopicFetcher returns a TopicFetcher configured with safe HTTP timeouts.
func NewTopicFetcher() *TopicFetcher {
	return &TopicFetcher{
		HTTP: &http.Client{
			Timeout:   15 * time.Second,
			Transport: safeHTTPTransport(),
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) > 4 || (r.URL.Scheme != "https" && r.URL.Scheme != "http") {
					return errors.New("unsafe redirect blocked")
				}
				return nil
			},
		},
		geoCache: map[string]cachedGeo{},
	}
}

func (f *TopicFetcher) httpClient() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return http.DefaultClient
}

func (f *TopicFetcher) getBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "IrodoriLab/0.4 (proactive companion topic fetcher)")
	req.Header.Set("Accept-Language", "ja-JP,ja;q=0.9,en;q=0.5")
	resp, err := f.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("topic HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, (3<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 3<<20 {
		return nil, errors.New("topic response too large")
	}
	return b, nil
}

var jpCityAliasMap = map[string]string{
	"東京": "Tokyo", "東京都": "Tokyo",
	"大阪": "Osaka", "大阪府": "Osaka", "大阪市": "Osaka",
	"京都": "Kyoto", "京都府": "Kyoto", "京都市": "Kyoto",
	"札幌": "Sapporo", "札幌市": "Sapporo", "北海道": "Sapporo",
	"横浜": "Yokohama", "横浜市": "Yokohama", "神奈川": "Yokohama", "神奈川県": "Yokohama",
	"名古屋": "Nagoya", "名古屋市": "Nagoya", "愛知": "Nagoya", "愛知県": "Nagoya",
	"福岡": "Fukuoka", "福岡市": "Fukuoka", "福岡県": "Fukuoka",
	"神戸": "Kobe", "神戸市": "Kobe", "兵庫": "Kobe", "兵庫県": "Kobe",
	"仙台": "Sendai", "仙台市": "Sendai", "宮城": "Sendai", "宮城県": "Sendai",
	"広島": "Hiroshima", "広島市": "Hiroshima", "広島県": "Hiroshima",
	"那覇": "Naha", "那覇市": "Naha", "沖縄": "Naha", "沖縄県": "Naha",
	"新潟": "Niigata", "新潟市": "Niigata", "新潟県": "Niigata",
	"千葉": "Chiba", "千葉市": "Chiba", "千葉県": "Chiba",
	"さいたま": "Saitama", "さいたま市": "Saitama", "埼玉": "Saitama", "埼玉県": "Saitama",
	"川崎": "Kawasaki", "川崎市": "Kawasaki",
	"静岡": "Shizuoka", "静岡市": "Shizuoka", "静岡県": "Shizuoka",
	"金沢": "Kanazawa", "金沢市": "Kanazawa", "石川": "Kanazawa", "石川県": "Kanazawa",
	"鹿児島": "Kagoshima", "鹿児島市": "Kagoshima", "鹿児島県": "Kagoshima",
	"長崎": "Nagasaki", "長崎市": "Nagasaki", "長崎県": "Nagasaki",
	"熊本": "Kumamoto", "熊本市": "Kumamoto", "熊本県": "Kumamoto",
}

func normalizeCityCandidates(city string) []string {
	city = strings.TrimSpace(city)
	if city == "" {
		city = "東京"
	}
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	if en, ok := jpCityAliasMap[city]; ok {
		add(en)
	}
	add(city)
	for _, suf := range []string{"都", "府", "県", "市", "区"} {
		if strings.HasSuffix(city, suf) && len([]rune(city)) > 2 {
			trimmed := strings.TrimSuffix(city, suf)
			if en, ok := jpCityAliasMap[trimmed]; ok {
				add(en)
			}
			add(trimmed)
		}
	}
	return out
}

func isRainWMOCode(code int) bool {
	return code >= 51 && code <= 99
}

// FetchWeather fetches current weather, next-12h hourly rain cues, and 2-day forecast.
func (f *TopicFetcher) FetchWeather(ctx context.Context, city string) (*WeatherBrief, error) {
	city = strings.TrimSpace(city)
	if city == "" {
		city = "東京"
	}
	candidates := normalizeCityCandidates(city)
	var geo cachedGeo
	found := false

	f.mu.Lock()
	if f.geoCache != nil {
		if c, ok := f.geoCache[city]; ok && time.Now().Before(c.expires) {
			geo = c
			found = true
		}
	}
	f.mu.Unlock()

	geocodeBase := strings.TrimRight(f.GeocodeBase, "/")
	if geocodeBase == "" {
		geocodeBase = "https://geocoding-api.open-meteo.com"
	}
	if !found {
		var lastErr error
		for _, cand := range candidates {
			u := geocodeBase + "/v1/search?count=1&language=ja&name=" + url.QueryEscape(cand)
			b, err := f.getBytes(ctx, u)
			if err != nil {
				lastErr = err
				continue
			}
			var g struct {
				Results []struct {
					Name    string  `json:"name"`
					Lat     float64 `json:"latitude"`
					Lon     float64 `json:"longitude"`
					Country string  `json:"country"`
				} `json:"results"`
			}
			if err := json.Unmarshal(b, &g); err != nil {
				lastErr = err
				continue
			}
			if len(g.Results) > 0 {
				p := g.Results[0]
				geo = cachedGeo{
					name:    p.Name,
					country: p.Country,
					lat:     p.Lat,
					lon:     p.Lon,
					expires: time.Now().Add(24 * time.Hour),
				}
				found = true
				break
			}
		}
		if !found {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("地域「%s」の位置情報を取得できませんでした", city)
		}
		f.mu.Lock()
		if f.geoCache == nil {
			f.geoCache = map[string]cachedGeo{}
		}
		f.geoCache[city] = geo
		f.mu.Unlock()
	}

	forecastBase := strings.TrimRight(f.ForecastBase, "/")
	if forecastBase == "" {
		forecastBase = "https://api.open-meteo.com"
	}
	fu := fmt.Sprintf("%s/v1/forecast?latitude=%g&longitude=%g&current=temperature_2m,apparent_temperature,precipitation,weather_code&hourly=temperature_2m,precipitation_probability,precipitation,weather_code&daily=weather_code,temperature_2m_max,temperature_2m_min,precipitation_probability_max&timezone=Asia%%2FTokyo&forecast_days=2",
		forecastBase, geo.lat, geo.lon)
	raw, err := f.getBytes(ctx, fu)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Current struct {
			Time          string   `json:"time"`
			Temperature   *float64 `json:"temperature_2m"`
			Apparent      *float64 `json:"apparent_temperature"`
			Precipitation *float64 `json:"precipitation"`
			WeatherCode   *int     `json:"weather_code"`
		} `json:"current"`
		Hourly struct {
			Time       []string   `json:"time"`
			Temp       []*float64 `json:"temperature_2m"`
			RainProb   []*float64 `json:"precipitation_probability"`
			Precip     []*float64 `json:"precipitation"`
			WeatherCod []*int     `json:"weather_code"`
		} `json:"hourly"`
		Daily struct {
			Time       []string   `json:"time"`
			WeatherCod []*int     `json:"weather_code"`
			High       []*float64 `json:"temperature_2m_max"`
			Low        []*float64 `json:"temperature_2m_min"`
			RainProb   []*float64 `json:"precipitation_probability_max"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.Current.WeatherCode == nil || payload.Current.Temperature == nil {
		return nil, errors.New("weather payload missing current observations")
	}
	brief := &WeatherBrief{
		City:             city,
		ResolvedLocation: geo.name,
		ObservedAt:       payload.Current.Time,
		WeatherCode:      *payload.Current.WeatherCode,
		Condition:        WMOJapanese(*payload.Current.WeatherCode),
		TemperatureC:     *payload.Current.Temperature,
		ApparentTempC:    *payload.Current.Temperature,
		FetchedAt:        time.Now(),
	}
	if payload.Current.Apparent != nil {
		brief.ApparentTempC = *payload.Current.Apparent
	}
	if payload.Current.Precipitation != nil {
		brief.CurrentPrecipMM = *payload.Current.Precipitation
	}
	brief.RainingNow = isRainWMOCode(brief.WeatherCode) || brief.CurrentPrecipMM >= 0.1

	if len(payload.Daily.Time) > 0 &&
		len(payload.Daily.WeatherCod) > 0 && payload.Daily.WeatherCod[0] != nil &&
		len(payload.Daily.High) > 0 && payload.Daily.High[0] != nil &&
		len(payload.Daily.Low) > 0 && payload.Daily.Low[0] != nil {
		brief.TodayCondition = WMOJapanese(*payload.Daily.WeatherCod[0])
		brief.TodayHighC = *payload.Daily.High[0]
		brief.TodayLowC = *payload.Daily.Low[0]
		if len(payload.Daily.RainProb) > 0 && payload.Daily.RainProb[0] != nil {
			brief.TodayMaxRainProb = *payload.Daily.RainProb[0]
		}
		if brief.TodayHighC-brief.TodayLowC >= 10.0 {
			brief.BigTempSwing = true
		}
	} else {
		brief.TodayCondition = brief.Condition
		brief.TodayHighC = brief.TemperatureC
		brief.TodayLowC = brief.TemperatureC
	}
	if len(payload.Daily.Time) > 1 &&
		len(payload.Daily.WeatherCod) > 1 && payload.Daily.WeatherCod[1] != nil &&
		len(payload.Daily.High) > 1 && payload.Daily.High[1] != nil &&
		len(payload.Daily.Low) > 1 && payload.Daily.Low[1] != nil {
		brief.TomorrowCondition = WMOJapanese(*payload.Daily.WeatherCod[1])
		brief.TomorrowHighC = *payload.Daily.High[1]
		brief.TomorrowLowC = *payload.Daily.Low[1]
		if len(payload.Daily.RainProb) > 1 && payload.Daily.RainProb[1] != nil {
			brief.TomorrowRainProb = *payload.Daily.RainProb[1]
		}
		brief.TomorrowRain = isRainWMOCode(*payload.Daily.WeatherCod[1]) || brief.TomorrowRainProb >= 50
	}

	startIdx := 0
	if payload.Current.Time != "" {
		curHourPrefix := payload.Current.Time
		if len(curHourPrefix) >= 13 {
			curHourPrefix = curHourPrefix[:13]
		}
		for i, t := range payload.Hourly.Time {
			if len(t) >= 13 && t[:13] >= curHourPrefix {
				startIdx = i
				break
			}
		}
	}
	endIdx := min(len(payload.Hourly.Time), startIdx+12)
	for i := startIdx; i < endIdx; i++ {
		var prob, precip float64
		var code int
		if i < len(payload.Hourly.RainProb) && payload.Hourly.RainProb[i] != nil {
			prob = *payload.Hourly.RainProb[i]
		}
		if i < len(payload.Hourly.Precip) && payload.Hourly.Precip[i] != nil {
			precip = *payload.Hourly.Precip[i]
		}
		if i < len(payload.Hourly.WeatherCod) && payload.Hourly.WeatherCod[i] != nil {
			code = *payload.Hourly.WeatherCod[i]
		}
		if prob > brief.SoonMaxRainProb {
			brief.SoonMaxRainProb = prob
		}
		if prob >= 50 || precip >= 0.2 || isRainWMOCode(code) {
			if !brief.RainExpectedSoon {
				brief.RainExpectedSoon = true
				brief.RainStartHour = formatHourLabel(payload.Hourly.Time[i])
			}
		}
	}
	brief.Hot = brief.TemperatureC >= 30 || brief.TodayHighC >= 31
	brief.Cold = brief.TemperatureC <= 7 || brief.TodayLowC <= 4
	return brief, nil
}

func formatHourLabel(isoTime string) string {
	if t, err := time.Parse("2006-01-02T15:04", isoTime); err == nil {
		return fmt.Sprintf("%d時頃", t.Hour())
	}
	if i := strings.IndexByte(isoTime, 'T'); i >= 0 && len(isoTime) >= i+3 {
		return strings.TrimLeft(isoTime[i+1:i+3], "0") + "時頃"
	}
	return ""
}

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)

func cleanText(s string, maxRunes int) string {
	s = html.UnescapeString(htmlTagRe.ReplaceAllString(s, " "))
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return s
}

func splitMediaSuffix(title string) (string, string) {
	idx := strings.LastIndex(title, " - ")
	if idx > 8 && idx < len(title)-3 {
		return strings.TrimSpace(title[:idx]), strings.TrimSpace(title[idx+3:])
	}
	return title, ""
}

func newsKey(title, link string) string {
	norm := strings.ToLower(strings.TrimSpace(title))
	if norm == "" {
		norm = strings.TrimSpace(link)
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

var heavyCrimeKeywords = []string{
	"殺人", "殺害", "逮捕", "遺体", "死体", "自殺", "虐待", "暴行",
	"死亡事故", "ひき逃げ", "刺殺", "放火", "銃撃", "強盗致死", "わいせつ",
}

func isHeavyTopic(title, snippet string) bool {
	combo := title + " " + snippet
	for _, w := range heavyCrimeKeywords {
		if strings.Contains(combo, w) {
			return true
		}
	}
	return false
}

type rssEndpoint struct {
	source string
	query  string
	url    string
}

func (f *TopicFetcher) rssBases() (googleBase, bingBase string) {
	googleBase = strings.TrimRight(f.GoogleNewsBase, "/")
	if googleBase == "" {
		googleBase = "https://news.google.com"
	}
	bingBase = strings.TrimRight(f.BingNewsBase, "/")
	if bingBase == "" {
		bingBase = "https://www.bing.com"
	}
	return googleBase, bingBase
}

func shuffleStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := len(out) - 1; i > 0; i-- {
		j := int(randInt64(rand.Reader, int64(i+1)))
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func (f *TopicFetcher) fetchRSSItems(ctx context.Context, endpoints []rssEndpoint, sentKeys map[string]bool, category string, maxCollect int) ([]NewsItem, error) {
	var collected []NewsItem
	seen := map[string]bool{}
	var errs []string

	for _, ep := range endpoints {
		raw, err := f.getBytes(ctx, ep.url)
		if err != nil {
			errs = append(errs, ep.source+": "+err.Error())
			continue
		}
		var feed struct {
			Channel struct {
				Items []struct {
					Title string `xml:"title"`
					Link  string `xml:"link"`
					Desc  string `xml:"description"`
					Date  string `xml:"pubDate"`
				} `xml:"item"`
			} `xml:"channel"`
		}
		if err := xml.Unmarshal(raw, &feed); err != nil {
			errs = append(errs, ep.source+": invalid RSS")
			continue
		}
		for _, it := range feed.Channel.Items {
			titleRaw := cleanText(it.Title, 180)
			if titleRaw == "" {
				continue
			}
			title, media := splitMediaSuffix(titleRaw)
			key := newsKey(title, it.Link)
			if seen[key] || sentKeys[key] {
				continue
			}
			seen[key] = true
			snippet := cleanText(it.Desc, 260)
			if snippet == titleRaw || snippet == title {
				snippet = ""
			}
			collected = append(collected, NewsItem{
				Key:      key,
				Title:    title,
				Media:    media,
				Snippet:  snippet,
				URL:      strings.TrimSpace(it.Link),
				Date:     strings.TrimSpace(it.Date),
				Source:   ep.source,
				Query:    ep.query,
				Category: category,
			})
			if len(collected) >= maxCollect {
				break
			}
		}
		if len(collected) >= maxCollect {
			break
		}
	}

	if len(collected) == 0 {
		if len(errs) > 0 {
			return nil, errors.New(strings.Join(errs, "; "))
		}
		return nil, errors.New("利用可能な話題が見つかりませんでした")
	}

	var light []NewsItem
	for _, it := range collected {
		if !isHeavyTopic(it.Title, it.Snippet) {
			light = append(light, it)
		}
	}
	if len(light) > 0 {
		return light, nil
	}
	return collected, nil
}

// FetchInterestNews fetches latest articles specifically matching user-configured TopicKeywords.
func (f *TopicFetcher) FetchInterestNews(ctx context.Context, keywords []string, sentKeys map[string]bool) ([]NewsItem, error) {
	cleanKW := cleanStringList(keywords)
	if len(cleanKW) == 0 {
		return nil, nil
	}
	googleBase, bingBase := f.rssBases()
	shuffled := shuffleStrings(cleanKW)
	if len(shuffled) > 2 {
		shuffled = shuffled[:2]
	}
	var collected []NewsItem
	var lastErr error
	seen := map[string]bool{}
	for _, kw := range shuffled {
		eps := []rssEndpoint{
			{
				source: "Google News JP",
				query:  kw,
				url:    googleBase + "/rss/search?q=" + url.QueryEscape(kw) + "&hl=ja&gl=JP&ceid=JP:ja",
			},
			{
				source: "Bing News JP",
				query:  kw,
				url:    bingBase + "/news/search?format=rss&mkt=ja-JP&q=" + url.QueryEscape(kw+" 最新"),
			},
		}
		items, err := f.fetchRSSItems(ctx, eps, sentKeys, "interest", 4)
		if err != nil {
			lastErr = err
			continue
		}
		for _, it := range items {
			if !seen[it.Key] {
				seen[it.Key] = true
				collected = append(collected, it)
			}
		}
	}
	if len(collected) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return collected, nil
}

var lightTrendQueries = []string{
	"グルメ 新作 スイーツ",
	"コンビニ カフェ 新商品",
	"映画 アニメ 話題",
	"ゲーム 最新作 話題",
	"ガジェット 便利グッズ 注目",
	"お出かけ 季節 スポット",
	"音楽 話題 ランキング",
	"動物 ペット 癒し 話題",
}

// FetchLightTrendNews fetches upbeat lifestyle, food, entertainment, or gadget topics for variety.
func (f *TopicFetcher) FetchLightTrendNews(ctx context.Context, sentKeys map[string]bool) ([]NewsItem, error) {
	googleBase, bingBase := f.rssBases()
	pool := shuffleStrings(lightTrendQueries)
	if len(pool) > 2 {
		pool = pool[:2]
	}
	var endpoints []rssEndpoint
	for _, q := range pool {
		endpoints = append(endpoints,
			rssEndpoint{
				source: "Google News JP",
				query:  q,
				url:    googleBase + "/rss/search?q=" + url.QueryEscape(q) + "&hl=ja&gl=JP&ceid=JP:ja",
			},
			rssEndpoint{
				source: "Bing News JP",
				query:  q,
				url:    bingBase + "/news/search?format=rss&mkt=ja-JP&q=" + url.QueryEscape(q),
			},
		)
	}
	return f.fetchRSSItems(ctx, endpoints, sentKeys, "trend", 6)
}

// FetchNews retrieves fresh Japanese news headlines from Google News RSS (and Bing News RSS fallback).
func (f *TopicFetcher) FetchNews(ctx context.Context, keywords []string, sentKeys map[string]bool) ([]NewsItem, error) {
	googleBase, bingBase := f.rssBases()
	var endpoints []rssEndpoint
	cleanKW := cleanStringList(keywords)
	if len(cleanKW) > 0 {
		chosen := cleanKW[int(randInt64(rand.Reader, int64(len(cleanKW))))]
		endpoints = append(endpoints, rssEndpoint{
			source: "Google News JP",
			query:  chosen,
			url:    googleBase + "/rss/search?q=" + url.QueryEscape(chosen) + "&hl=ja&gl=JP&ceid=JP:ja",
		})
	}
	endpoints = append(endpoints,
		rssEndpoint{
			source: "Google News JP",
			query:  "トップニュース",
			url:    googleBase + "/rss?hl=ja&gl=JP&ceid=JP:ja",
		},
		rssEndpoint{
			source: "Bing News JP",
			query:  "最新 話題 日本",
			url:    bingBase + "/news/search?format=rss&mkt=ja-JP&q=" + url.QueryEscape("最新 話題 日本"),
		},
	)
	return f.fetchRSSItems(ctx, endpoints, sentKeys, "general", 8)
}

func modeFamily(mode string) string {
	switch {
	case strings.HasPrefix(mode, "weather"):
		return "weather"
	case mode == "interest_news":
		return "interest"
	case mode == "light_trend":
		return "trend"
	case mode == "news":
		return "news"
	case mode == "daily_care":
		return "daily_care"
	case mode == "hobby_question":
		return "hobby"
	case mode == "seasonal_trivia" || mode == "seasonal":
		return "seasonal"
	default:
		return mode
	}
}

type familyWeight struct {
	family string
	weight int
}

func pickWeightedFamily(cands []familyWeight) string {
	total := 0
	for _, c := range cands {
		if c.weight > 0 {
			total += c.weight
		}
	}
	if total <= 0 {
		return "daily_care"
	}
	r := int(randInt64(rand.Reader, int64(total)))
	acc := 0
	for _, c := range cands {
		if c.weight <= 0 {
			continue
		}
		acc += c.weight
		if r < acc {
			return c.family
		}
	}
	return cands[0].family
}

func dailyCareCueForNow(now time.Time) string {
	h := now.Hour()
	var pool []string
	switch {
	case h < 11:
		pool = []string{
			"朝の目覚めや朝ごはん・温かい飲み物の話題で優しく声をかける",
			"今日これから始まる1日に向けて、ちょっとした応援や気遣いを送る",
			"朝の空気感やストレッチ・コーヒー/紅茶などリラックスした朝のひと言",
		}
	case h < 15:
		pool = []string{
			"お昼ごはん何食べたか・何食べるか、美味しいランチの話題を振る",
			"午前のひと段落をねぎらって、少し息抜きしようと声をかける",
			"午後も無理しすぎないように応援しつつ、好きな飲み物やスイーツを聞く",
		}
	case h < 18:
		pool = []string{
			"15時〜夕方の眠気が出やすい時間に合わせて、おやつやカフェタイムの雑談をする",
			"夕方前のひと息として、お気に入りの飲み物や気分転換を話題にする",
			"あと少しで今日が終わる時間帯に、ちょっとした癒しのひと言を送る",
		}
	case h < 21:
		pool = []string{
			"帰り道や夕飯前後の時間に、今日1日のおつかれさまを伝える",
			"今夜の夕飯メニューや、帰宅後ののんびりタイムについて話しかける",
			"今日のちょっとした頑張りを労って、ほっとできる話題を振る",
		}
	default:
		pool = []string{
			"夜のリラックスタイムに、今日1日で良かったことや嬉しかったことを聞いてみる",
			"寝る前の落ち着いた時間に、スマホや目を休める気遣いを添えて話しかける",
			"お風呂上がりや布団前ののんびりした空気で、優しくおしゃべりする",
		}
	}
	return pool[int(randInt64(rand.Reader, int64(len(pool))))]
}

func hobbyQuestionCue(now time.Time, keywords []string) string {
	cleanKW := cleanStringList(keywords)
	var pool []string
	if len(cleanKW) > 0 {
		kw := cleanKW[int(randInt64(rand.Reader, int64(len(cleanKW))))]
		pool = append(pool,
			fmt.Sprintf("ユーザーの興味キーワード「%s」に関して、最近気になっていることやおすすめを楽しく質問する", kw),
			fmt.Sprintf("「%s」の話題について、今度ゆっくり話してみたい気持ちを軽く伝える", kw),
		)
	}
	pool = append(pool,
		"最近のマイブームや、気づいたらついつい見てしまう動画・作品の話を聞いてみる",
		"次の休みにやりたいことや、今一番行ってみたい場所について楽しく聞く",
		"最近食べて美味しかったものや、無性に食べたくなるおやつの話を振る",
		"今一番聴いている音楽や、作業用・リラックス用のおすすめ曲を聞いてみる",
		"「もし丸一日完全自由だったら何したい？」みたいな楽しい雑談を投げる",
		"最近買ったお気に入りのモノや、使って良かったアイテムの話を聞いてみる",
	)
	return pool[int(randInt64(rand.Reader, int64(len(pool))))]
}

var monthlySeasonalCues = map[time.Month]string{
	time.January:   "1月の冬の空気、温かい鍋・お正月明けの日常・初詣や新年気分",
	time.February:  "2月の寒さ本番、チョコや温かい飲み物・節分や春の足音",
	time.March:     "3月の少しずつ暖かくなる気配、春スイーツや新生活へのわくわく感",
	time.April:     "4月の桜や新緑、春風・新しい環境や朝の心地よさ",
	time.May:       "5月の爽やかな初夏の陽気、新茶や新緑・お出かけ日和",
	time.June:      "6月の梅雨空と雨音、紫陽花・おうち時間や好きなドリンク",
	time.July:      "7月の夏の気配、冷たいアイスや夏祭り・暑さ対策",
	time.August:    "8月の真夏の空、花火やかき氷・夜の涼しさや水分補給",
	time.September: "9月の秋の気配、月見スイーツや夜風・秋の味覚の始まり",
	time.October:   "10月の秋本番、美味しい栗やかぼちゃ・散歩したくなる気候",
	time.November:  "11月の紅葉や少しずつ冷えてくる空気、温かいスープや冬の支度",
	time.December:  "12月の年末感、イルミネーションや冬スイーツ・ほっこり温まる飲み物",
}

func seasonalTriviaCue(now time.Time) string {
	season := monthlySeasonalCues[now.Month()]
	var weekdayCue string
	switch now.Weekday() {
	case time.Monday:
		weekdayCue = "週の始まりの月曜日らしく、肩の力を抜ける明るい応援を添える"
	case time.Wednesday:
		weekdayCue = "ちょうど週の折り返しの水曜日なので、ひと息つける軽いねぎらいを添える"
	case time.Friday:
		weekdayCue = "金曜日なので週末前のちょっとウキウキした気分を共有する"
	case time.Saturday, time.Sunday:
		weekdayCue = "週末の休日らしいのんびり・マイペースな空気感で話す"
	default:
		weekdayCue = "普段の1日のちょっとした楽しみや小さな発見を共有する"
	}
	if season != "" {
		return season + "。さらに" + weekdayCue
	}
	return weekdayCue
}

// SelectTopic chooses an engaging topic mode (backward-compatible wrapper).
func SelectTopic(now time.Time, slotIndex, totalSlots int, forcedMode string, weather *WeatherBrief, news []NewsItem, lastWeatherAt *time.Time) TopicSelection {
	return SelectTopicWithVariety(now, slotIndex, totalSlots, forcedMode, weather, nil, news, nil, nil, lastWeatherAt, nil)
}

// SelectTopicWithVariety selects diverse proactive topics using weather, user-interest news,
// lifestyle trends, daily care, hobby chats, and seasonal trivia while avoiding repeating recent categories.
func SelectTopicWithVariety(
	now time.Time,
	slotIndex, totalSlots int,
	forcedMode string,
	weather *WeatherBrief,
	interestNews, generalNews, trendNews []NewsItem,
	keywords []string,
	lastWeatherAt *time.Time,
	recent []RecentMessage,
) TopicSelection {
	weatherRecentlySent := lastWeatherAt != nil && now.Sub(*lastWeatherAt) < 4*time.Hour
	pickFirst := func(items []NewsItem) *NewsItem {
		if len(items) == 0 {
			return nil
		}
		it := items[0]
		return &it
	}
	chosenInterest := pickFirst(interestNews)
	chosenGeneral := pickFirst(generalNews)
	chosenTrend := pickFirst(trendNews)

	buildNewsSelection := func(mode string, item *NewsItem, prefix string) TopicSelection {
		sel := TopicSelection{
			Mode:            mode,
			Summary:         prefix + ": " + item.Title,
			TopicKey:        item.Key,
			TopicTitle:      item.Title,
			InterestKeyword: item.Query,
			Weather:         weather,
			News:            item,
		}
		if weather != nil && (weather.RainingNow || weather.RainExpectedSoon || weather.BigTempSwing) {
			sel.WeatherHint = weather.SummaryLine()
		}
		return sel
	}

	switch forcedMode {
	case "weather":
		if weather != nil {
			mode := "weather_morning"
			if weather.RainingNow || weather.RainExpectedSoon {
				mode = "weather_alert"
			} else if now.Hour() >= 19 {
				mode = "weather_tomorrow"
			}
			return TopicSelection{
				Mode:       mode,
				Summary:    fmt.Sprintf("天気話題 (%s / %s %.1f℃)", weather.ResolvedLocation, weather.Condition, weather.TemperatureC),
				TopicTitle: weather.Condition,
				Weather:    weather,
				News:       chosenGeneral,
			}
		}
	case "interest":
		if chosenInterest != nil {
			return buildNewsSelection("interest_news", chosenInterest, "興味キーワード最新情報("+chosenInterest.Query+")")
		}
		if len(keywords) > 0 {
			return TopicSelection{
				Mode:            "hobby_question",
				Summary:         "興味キーワード雑談 (" + keywords[0] + ")",
				TopicTitle:      keywords[0],
				InterestKeyword: keywords[0],
				ConversationCue: hobbyQuestionCue(now, keywords),
			}
		}
		if chosenTrend != nil {
			return buildNewsSelection("light_trend", chosenTrend, "トレンド話題")
		}
	case "trend":
		if chosenTrend != nil {
			return buildNewsSelection("light_trend", chosenTrend, "トレンド話題")
		}
		return TopicSelection{
			Mode:            "hobby_question",
			Summary:         "趣味・好みトーク",
			TopicTitle:      "趣味・最近のお気に入り",
			ConversationCue: hobbyQuestionCue(now, keywords),
		}
	case "news":
		if chosenGeneral != nil {
			return buildNewsSelection("news", chosenGeneral, "ニュース話題")
		}
		if chosenInterest != nil {
			return buildNewsSelection("interest_news", chosenInterest, "興味キーワード話題")
		}
		if chosenTrend != nil {
			return buildNewsSelection("light_trend", chosenTrend, "トレンド話題")
		}
	case "daily_care", "casual":
		return TopicSelection{
			Mode:            "daily_care",
			Summary:         "時間帯の気遣いトーク",
			TopicTitle:      "気遣いのひとこと",
			ConversationCue: dailyCareCueForNow(now),
			SeasonalHint:    seasonalHintForNow(now),
		}
	case "hobby":
		return TopicSelection{
			Mode:            "hobby_question",
			Summary:         "趣味・好みトーク",
			TopicTitle:      "マイブーム・雑談",
			ConversationCue: hobbyQuestionCue(now, keywords),
		}
	case "seasonal":
		return TopicSelection{
			Mode:            "seasonal_trivia",
			Summary:         "季節・曜日のひとこと",
			TopicTitle:      "季節と今日の雰囲気",
			ConversationCue: seasonalTriviaCue(now),
			SeasonalHint:    seasonalHintForNow(now),
		}
	}

	var lastFamily string
	recentFamilies := map[string]bool{}
	if n := len(recent); n > 0 {
		lastFamily = modeFamily(recent[n-1].Kind)
		start := max(0, n-2)
		for _, r := range recent[start:] {
			recentFamilies[modeFamily(r.Kind)] = true
		}
	}

	// Priority 1: Live rain / upcoming rain umbrella alert (practical & urgent, 4h cooldown).
	if weather != nil && (weather.RainingNow || weather.RainExpectedSoon) && !weatherRecentlySent {
		return TopicSelection{
			Mode:       "weather_alert",
			Summary:    fmt.Sprintf("天気・傘アラート (%s / %s)", weather.ResolvedLocation, weather.Condition),
			TopicTitle: weather.Condition,
			Weather:    weather,
			News:       chosenInterest,
		}
	}

	// Priority 2: Morning weather check-in.
	if weather != nil && (slotIndex == 0 || now.Hour() <= 10) && !weatherRecentlySent && lastFamily != "weather" {
		return TopicSelection{
			Mode:       "weather_morning",
			Summary:    fmt.Sprintf("朝の天気＋話題 (%s / %s)", weather.ResolvedLocation, weather.TodayCondition),
			TopicTitle: weather.TodayCondition,
			Weather:    weather,
			News:       chosenInterest,
		}
	}

	// Priority 3: Evening tomorrow rain / big temp swing notice.
	if weather != nil && ((totalSlots > 0 && slotIndex == totalSlots-1) || now.Hour() >= 20) &&
		(weather.TomorrowRain || weather.BigTempSwing) && !weatherRecentlySent && lastFamily != "weather" {
		return TopicSelection{
			Mode:       "weather_tomorrow",
			Summary:    fmt.Sprintf("明日の天気・寒暖差 (%s / 明日:%s)", weather.ResolvedLocation, weather.TomorrowCondition),
			TopicTitle: weather.TomorrowCondition,
			Weather:    weather,
			News:       chosenTrend,
		}
	}

	// Priority 4: Variety pool with weighted selection and anti-repetition.
	var allCands []familyWeight
	if chosenInterest != nil {
		allCands = append(allCands, familyWeight{"interest", 4})
	}
	if chosenTrend != nil {
		allCands = append(allCands, familyWeight{"trend", 2})
	}
	allCands = append(allCands,
		familyWeight{"daily_care", 2},
		familyWeight{"hobby", 2},
		familyWeight{"seasonal", 1},
	)
	if chosenGeneral != nil {
		allCands = append(allCands, familyWeight{"news", 1})
	}

	var freshCands []familyWeight
	for _, c := range allCands {
		if !recentFamilies[c.family] {
			freshCands = append(freshCands, c)
		}
	}
	if len(freshCands) == 0 {
		for _, c := range allCands {
			if c.family != lastFamily {
				freshCands = append(freshCands, c)
			}
		}
	}
	if len(freshCands) == 0 {
		freshCands = allCands
	}

	chosenFamily := pickWeightedFamily(freshCands)
	switch chosenFamily {
	case "interest":
		if chosenInterest != nil {
			return buildNewsSelection("interest_news", chosenInterest, "興味キーワード最新情報("+chosenInterest.Query+")")
		}
	case "trend":
		if chosenTrend != nil {
			return buildNewsSelection("light_trend", chosenTrend, "トレンド話題("+chosenTrend.Query+")")
		}
	case "news":
		if chosenGeneral != nil {
			return buildNewsSelection("news", chosenGeneral, "ニュース話題")
		}
	case "hobby":
		return TopicSelection{
			Mode:            "hobby_question",
			Summary:         "趣味・好みトーク",
			TopicTitle:      "マイブーム・雑談",
			ConversationCue: hobbyQuestionCue(now, keywords),
		}
	case "seasonal":
		return TopicSelection{
			Mode:            "seasonal_trivia",
			Summary:         "季節・曜日の小話",
			TopicTitle:      "季節と今日の雰囲気",
			ConversationCue: seasonalTriviaCue(now),
			SeasonalHint:    seasonalHintForNow(now),
		}
	}
	return TopicSelection{
		Mode:            "daily_care",
		Summary:         "時間帯の気遣いトーク",
		TopicTitle:      "日常の気遣い",
		ConversationCue: dailyCareCueForNow(now),
		SeasonalHint:    seasonalHintForNow(now),
	}
}

func seasonalHintForNow(now time.Time) string {
	h := now.Hour()
	switch {
	case h < 11:
		return "午前中の空気や飲み物・今日の小さな予定に関する自然な声かけ"
	case h < 15:
		return "お昼前後・午後のひと息に合う軽い声かけ"
	case h < 19:
		return "夕方・帰り道や夕飯前に合う自然な声かけ"
	default:
		return "夜のリラックスタイムや今日1日の振り返りに合う優しい声かけ"
	}
}
