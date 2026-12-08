package linebridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"irodori-lab/internal/codie"
)

const AppVersion = "0.4.2"

// Config holds non-secret settings for LINE integration, stored in data/line/config.json.
type Config struct {
	Enabled                    bool     `json:"enabled"`
	DailyCount                 int      `json:"daily_count"`
	StartHour                  int      `json:"start_hour"`
	EndHour                    int      `json:"end_hour"`
	MonthlyPushLimit           int      `json:"monthly_push_limit"`
	WeatherCity                string   `json:"weather_city"`
	TopicKeywords              []string `json:"topic_keywords,omitempty"`
	SaveToDeviceHistory        bool     `json:"save_to_device_history"`
	DeviceURL                  string   `json:"device_url,omitempty"`
	WebhookEnabled             bool     `json:"webhook_enabled"`
	WebhookPort                int      `json:"webhook_port"`
	ReplySpeech                string   `json:"reply_speech"`
	AllowOnlyConfiguredUser    bool     `json:"allow_only_configured_user"`
	GroupEnabled               bool     `json:"group_enabled"`
	GroupTriggerWords          []string `json:"group_trigger_words,omitempty"`
	GroupProactiveEnabled      bool     `json:"group_proactive_enabled"`
	GroupProactiveTargetID     string   `json:"group_proactive_target_id,omitempty"`
	GroupReplyWithoutMention   bool     `json:"group_reply_without_mention"`
	FallbackPushOnReplyTimeout bool     `json:"fallback_push_on_reply_timeout"`
}

// DefaultConfig returns safe defaults (auto-send and webhook disabled until configured).
func DefaultConfig() Config {
	return Config{
		Enabled:                    false,
		DailyCount:                 6,
		StartHour:                  8,
		EndHour:                    23,
		MonthlyPushLimit:           190,
		WeatherCity:                "",
		TopicKeywords:              nil,
		SaveToDeviceHistory:        false,
		DeviceURL:                  "",
		WebhookEnabled:             false,
		WebhookPort:                18091,
		ReplySpeech:                "none",
		AllowOnlyConfiguredUser:    true,
		GroupEnabled:               false,
		GroupTriggerWords:          nil,
		GroupProactiveEnabled:      false,
		GroupProactiveTargetID:     "",
		GroupReplyWithoutMention:   false,
		FallbackPushOnReplyTimeout: false,
	}
}

func cleanStringList(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// Normalize canonicalizes string fields and defaults.
func (c *Config) Normalize() {
	c.WeatherCity = strings.TrimSpace(c.WeatherCity)
	c.DeviceURL = strings.TrimRight(strings.TrimSpace(c.DeviceURL), "/")
	if c.ReplySpeech == "" {
		c.ReplySpeech = "none"
	}
	if c.WebhookPort == 0 {
		c.WebhookPort = 18091
	}
	c.TopicKeywords = cleanStringList(c.TopicKeywords)
	c.GroupTriggerWords = cleanStringList(c.GroupTriggerWords)
	c.GroupProactiveTargetID = strings.TrimSpace(c.GroupProactiveTargetID)
}

// Validate checks configuration bounds and prevents invalid port or URL values.
func (c Config) Validate() error {
	if c.DailyCount < 1 || c.DailyCount > 12 {
		return errors.New("daily_count must be 1..12")
	}
	if c.StartHour < 0 || c.StartHour > 22 {
		return errors.New("start_hour must be 0..22")
	}
	if c.EndHour < 1 || c.EndHour > 24 || c.StartHour >= c.EndHour {
		return errors.New("end_hour must be 1..24 and greater than start_hour")
	}
	if c.MonthlyPushLimit < 1 || c.MonthlyPushLimit > 200 {
		return errors.New("monthly_push_limit must be 1..200")
	}
	if c.WebhookPort < 1024 || c.WebhookPort > 65535 {
		return errors.New("webhook_port must be 1024..65535")
	}
	if c.ReplySpeech != "none" && c.ReplySpeech != "device" {
		return errors.New("reply_speech must be none or device")
	}
	if c.DeviceURL != "" {
		if err := ValidateURL(c.DeviceURL, true); err != nil {
			return fmt.Errorf("device_url: %w", err)
		}
		u, _ := url.Parse(c.DeviceURL)
		if u.Path != "" && u.Path != "/" {
			return errors.New("device_url must contain only scheme, host and port")
		}
	}
	if strings.ContainsAny(c.WeatherCity, "\x00\r\n") {
		return errors.New("invalid weather_city")
	}
	if strings.ContainsAny(c.GroupProactiveTargetID, "\x00\r\n") {
		return errors.New("invalid group_proactive_target_id")
	}
	return nil
}

// Secrets stores LINE Messaging API credentials and CODE27 pairing keys in vault.bin encrypted via DPAPI.
type Secrets struct {
	ChannelAccessToken string            `json:"channel_access_token"`
	ChannelSecret      string            `json:"channel_secret"`
	UserID             string            `json:"user_id"`
	CodieCred          codie.Credentials `json:"codie_cred,omitempty"`
}

// MaskedSecrets exposes only safe presence and tail-4 indicators for UI display.
type MaskedSecrets struct {
	HasChannelAccessToken bool   `json:"has_channel_access_token"`
	ChannelAccessToken    string `json:"channel_access_token_masked"`
	HasChannelSecret      bool   `json:"has_channel_secret"`
	ChannelSecret         string `json:"channel_secret_masked"`
	HasUserID             bool   `json:"has_user_id"`
	UserID                string `json:"user_id_masked"`
	CodiePaired           bool   `json:"codie_paired"`
	CodieUserID           string `json:"codie_user_id_masked"`
}

func maskSecret(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	r := []rune(v)
	if len(r) <= 8 {
		return "****"
	}
	return "****" + string(r[len(r)-4:])
}

// Masked returns a non-secret summary suitable for JSON responses or UI rendering.
func (s Secrets) Masked() MaskedSecrets {
	paired := strings.TrimSpace(s.CodieCred.UserID) != "" && strings.TrimSpace(s.CodieCred.Secret) != ""
	return MaskedSecrets{
		HasChannelAccessToken: strings.TrimSpace(s.ChannelAccessToken) != "",
		ChannelAccessToken:    maskSecret(s.ChannelAccessToken),
		HasChannelSecret:      strings.TrimSpace(s.ChannelSecret) != "",
		ChannelSecret:         maskSecret(s.ChannelSecret),
		HasUserID:             strings.TrimSpace(s.UserID) != "",
		UserID:                maskSecret(s.UserID),
		CodiePaired:           paired,
		CodieUserID:           maskSecret(s.CodieCred.UserID),
	}
}

// SecretValues returns raw non-empty secrets for log redaction only.
func (s Secrets) SecretValues() []string {
	var out []string
	for _, v := range []string{
		s.ChannelAccessToken,
		s.ChannelSecret,
		s.UserID,
		s.CodieCred.Secret,
		s.CodieCred.Session,
	} {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Store persists LINE Config, DPAPI-encrypted Secrets, and runtime State.
type Store struct {
	mu       sync.RWMutex
	root     string
	inMemory bool
	cfg      Config
	secrets  Secrets
	state    State
}

// OpenStore loads or initializes LINE configuration, secrets, and state under root (e.g. data/line).
func OpenStore(root string) (*Store, error) {
	st := &Store{
		root:  root,
		cfg:   DefaultConfig(),
		state: State{},
	}
	if root != "" {
		if b, err := os.ReadFile(filepath.Join(root, "config.json")); err == nil {
			if err := json.Unmarshal(b, &st.cfg); err != nil {
				return nil, fmt.Errorf("config.json: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		st.cfg.Normalize()
		if err := st.cfg.Validate(); err != nil {
			return nil, err
		}
		if b, err := os.ReadFile(filepath.Join(root, "vault.bin")); err == nil {
			plain, err := unprotectData(b)
			if err != nil {
				return nil, fmt.Errorf("cannot unlock LINE vault: %w", err)
			}
			if err := json.Unmarshal(plain, &st.secrets); err != nil {
				return nil, fmt.Errorf("vault.bin: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if b, err := os.ReadFile(filepath.Join(root, "state.json")); err == nil {
			if err := json.Unmarshal(b, &st.state); err != nil {
				return nil, fmt.Errorf("state.json: %w", err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return st, nil
}

// MemoryStore creates an in-memory Store for unit tests (never touches disk or DPAPI).
func MemoryStore(cfg Config, sec Secrets, state State) *Store {
	cfg.Normalize()
	return &Store{
		inMemory: true,
		cfg:      cfg,
		secrets:  sec,
		state:    state.Clone(),
	}
}

func (s *Store) Root() string { return s.root }

func (s *Store) Config() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, _ := json.Marshal(s.cfg)
	var out Config
	_ = json.Unmarshal(b, &out)
	return out
}

func (s *Store) SaveConfig(cfg Config) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inMemory && s.root != "" {
		b, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		if err := AtomicWrite(filepath.Join(s.root, "config.json"), b); err != nil {
			return err
		}
	}
	s.cfg = cfg
	return nil
}

func (s *Store) Secrets() Secrets {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.secrets
}

func (s *Store) persistSecretsLocked(next Secrets) error {
	for _, v := range []string{next.ChannelAccessToken, next.ChannelSecret, next.UserID, next.CodieCred.UserID, next.CodieCred.Secret} {
		if strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("invalid characters in vault credentials")
		}
	}
	if !s.inMemory && s.root != "" {
		plain, err := json.Marshal(next)
		if err != nil {
			return err
		}
		enc, err := protectData(plain)
		if err != nil {
			return err
		}
		if err := AtomicWrite(filepath.Join(s.root, "vault.bin"), enc); err != nil {
			return err
		}
	}
	s.secrets = next
	return nil
}

// MergeAndSaveSecrets updates any non-empty LINE fields in incoming while preserving existing fields when blank.
func (s *Store) MergeAndSaveSecrets(incoming Secrets) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.secrets
	if v := strings.TrimSpace(incoming.ChannelAccessToken); v != "" {
		next.ChannelAccessToken = v
	}
	if v := strings.TrimSpace(incoming.ChannelSecret); v != "" {
		next.ChannelSecret = v
	}
	if v := strings.TrimSpace(incoming.UserID); v != "" {
		next.UserID = v
	}
	if strings.TrimSpace(incoming.CodieCred.UserID) != "" && strings.TrimSpace(incoming.CodieCred.Secret) != "" {
		next.CodieCred = incoming.CodieCred
	}
	return s.persistSecretsLocked(next)
}

// SaveCodieCredentials saves CODE27 pairing keys in the DPAPI vault.
func (s *Store) SaveCodieCredentials(cred codie.Credentials) error {
	if strings.TrimSpace(cred.UserID) == "" || strings.TrimSpace(cred.Secret) == "" {
		return errors.New("incomplete CODE27 credentials")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.secrets
	next.CodieCred = cred
	return s.persistSecretsLocked(next)
}

// ClearCodieCredentials removes saved CODE27 pairing keys from the vault.
func (s *Store) ClearCodieCredentials() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.secrets
	next.CodieCred = codie.Credentials{}
	return s.persistSecretsLocked(next)
}

func (s *Store) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Clone()
}

func (s *Store) SaveState(st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cloned := st.Clone()
	if !s.inMemory && s.root != "" {
		b, err := json.MarshalIndent(cloned, "", "  ")
		if err != nil {
			return err
		}
		if err := AtomicWrite(filepath.Join(s.root, "state.json"), b); err != nil {
			return err
		}
	}
	s.state = cloned
	return nil
}
