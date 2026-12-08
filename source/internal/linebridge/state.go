package linebridge

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	SlotStatusPending       = "pending"
	SlotStatusSent          = "sent"
	SlotStatusSkippedMissed = "skipped_missed"
	SlotStatusSkippedLimit  = "skipped_limit"
	SlotStatusSkippedBusy   = "skipped_busy"
	SlotStatusFailed        = "failed"
)

// Slot represents one planned proactive LINE message within the active day's window.
type Slot struct {
	Index          int        `json:"index"`
	ScheduledAt    time.Time  `json:"scheduled_at"`
	Status         string     `json:"status"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	TopicKind      string     `json:"topic_kind,omitempty"`
	TopicSummary   string     `json:"topic_summary,omitempty"`
	MessagePreview string     `json:"message_preview,omitempty"`
	Error          string     `json:"error,omitempty"`
}

// SentTopic tracks recently used topics so the character avoids repeating the same news/topic.
type SentTopic struct {
	Key    string    `json:"key"`
	Title  string    `json:"title"`
	SentAt time.Time `json:"sent_at"`
}

// RecentMessage stores a short preview of recently sent proactive texts to prevent repetition.
type RecentMessage struct {
	SentAt time.Time `json:"sent_at"`
	Kind   string    `json:"kind"`
	Text   string    `json:"text"`
}

// KnownGroup tracks groups/rooms seen via Webhook join/message events for group proactive messaging.
type KnownGroup struct {
	ID         string    `json:"id"`
	Type       string    `json:"type"` // "group" | "room"
	Name       string    `json:"name,omitempty"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// State persists daily schedules, monthly Push counters, known groups, and anti-repetition history.
type State struct {
	ScheduleDate          string          `json:"schedule_date"`
	Slots                 []Slot          `json:"slots"`
	MonthKey              string          `json:"month_key"`
	MonthlyPushUsed       int             `json:"monthly_push_used"`
	LastWeatherTopicAt    *time.Time      `json:"last_weather_topic_at,omitempty"`
	LastUserInteractionAt *time.Time      `json:"last_user_interaction_at,omitempty"`
	SentTopics            []SentTopic     `json:"sent_topics,omitempty"`
	RecentMessages        []RecentMessage `json:"recent_messages,omitempty"`
	KnownGroups           []KnownGroup    `json:"known_groups,omitempty"`
}

// Clone returns a deep copy of State.
func (s State) Clone() State {
	b, _ := json.Marshal(s)
	var out State
	_ = json.Unmarshal(b, &out)
	return out
}

// PruneSentTopics removes entries older than 48 hours relative to now.
func (s *State) PruneSentTopics(now time.Time) {
	cutoff := now.Add(-48 * time.Hour)
	var kept []SentTopic
	for _, item := range s.SentTopics {
		if item.SentAt.After(cutoff) {
			kept = append(kept, item)
		}
	}
	s.SentTopics = kept
}

// SentTopicKeySet returns a lookup set of recently sent topic keys.
func (s State) SentTopicKeySet(now time.Time) map[string]bool {
	cutoff := now.Add(-48 * time.Hour)
	out := map[string]bool{}
	for _, item := range s.SentTopics {
		if item.Key != "" && item.SentAt.After(cutoff) {
			out[item.Key] = true
		}
	}
	return out
}

// MarkTopicSent records a sent topic key and prunes old entries.
func (s *State) MarkTopicSent(key, title string, now time.Time) {
	s.PruneSentTopics(now)
	if key == "" {
		return
	}
	s.SentTopics = append(s.SentTopics, SentTopic{
		Key:    key,
		Title:  title,
		SentAt: now,
	})
	if len(s.SentTopics) > 64 {
		s.SentTopics = s.SentTopics[len(s.SentTopics)-64:]
	}
}

// AppendRecent stores up to the 5 most recent proactive messages.
func (s *State) AppendRecent(kind, text string, now time.Time) {
	s.RecentMessages = append(s.RecentMessages, RecentMessage{
		SentAt: now,
		Kind:   kind,
		Text:   text,
	})
	if len(s.RecentMessages) > 5 {
		s.RecentMessages = s.RecentMessages[len(s.RecentMessages)-5:]
	}
}

// UpsertKnownGroup inserts or updates a group/room record at the front of KnownGroups (max 16 entries).
// Returns true if this group ID was newly discovered.
func (s *State) UpsertKnownGroup(id, sourceType, name string, now time.Time) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if sourceType == "" {
		sourceType = "group"
	}
	name = strings.TrimSpace(name)
	var prevName string
	found := false
	var rest []KnownGroup
	for _, g := range s.KnownGroups {
		if g.ID == id {
			found = true
			prevName = g.Name
			continue
		}
		rest = append(rest, g)
	}
	if name == "" {
		name = prevName
	}
	entry := KnownGroup{
		ID:         id,
		Type:       sourceType,
		Name:       name,
		LastSeenAt: now,
	}
	s.KnownGroups = append([]KnownGroup{entry}, rest...)
	if len(s.KnownGroups) > 16 {
		s.KnownGroups = s.KnownGroups[:16]
	}
	return !found
}

// RemoveKnownGroup removes a group/room ID (e.g. when the bot leaves). Returns true if removed.
func (s *State) RemoveKnownGroup(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || len(s.KnownGroups) == 0 {
		return false
	}
	var kept []KnownGroup
	removed := false
	for _, g := range s.KnownGroups {
		if g.ID == id {
			removed = true
			continue
		}
		kept = append(kept, g)
	}
	s.KnownGroups = kept
	return removed
}
