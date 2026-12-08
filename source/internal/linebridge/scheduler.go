package linebridge

import (
	"crypto/rand"
	"fmt"
	"io"
	"math/big"
	"time"
)

const missedGraceWindow = 20 * time.Minute

func randInt64(rng io.Reader, maxVal int64) int64 {
	if maxVal <= 1 {
		return 0
	}
	if rng == nil {
		rng = rand.Reader
	}
	n, err := rand.Int(rng, big.NewInt(maxVal))
	if err != nil {
		return maxVal / 2
	}
	return n.Int64()
}

func activeWindowBounds(day time.Time, startHour, endHour int) (time.Time, time.Time) {
	y, m, d := day.Date()
	loc := day.Location()
	start := time.Date(y, m, d, startHour, 0, 0, 0, loc)
	var end time.Time
	if endHour >= 24 {
		end = time.Date(y, m, d, 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	} else {
		end = time.Date(y, m, d, endHour, 0, 0, 0, loc)
	}
	return start, end
}

// IsWithinActiveWindow reports whether now falls within [StartHour:00, EndHour:00) local time.
func IsWithinActiveWindow(now time.Time, cfg Config) bool {
	start, end := activeWindowBounds(now, cfg.StartHour, cfg.EndHour)
	return !now.Before(start) && now.Before(end)
}

// GenerateDailySlots divides [startHour:00, endHour:00) into count equal bands and chooses
// one jittered timestamp per band while enforcing a minimum separation between adjacent slots.
func GenerateDailySlots(day time.Time, startHour, endHour, count int, rng io.Reader) []Slot {
	if count <= 0 {
		return nil
	}
	winStart, winEnd := activeWindowBounds(day, startHour, endHour)
	return generateSlotsInRange(winStart, winEnd, 0, count, rng)
}

func generateSlotsInRange(rangeStart, rangeEnd time.Time, startIndex, count int, rng io.Reader) []Slot {
	if count <= 0 || !rangeEnd.After(rangeStart) {
		return nil
	}
	total := rangeEnd.Sub(rangeStart)
	bandDur := total / time.Duration(count)
	minGap := 45 * time.Minute
	if maxFeasible := (total / time.Duration(max(1, count))) * 3 / 10; maxFeasible < minGap {
		minGap = maxFeasible
	}
	if total < time.Duration(count)*minGap {
		minGap = total / time.Duration(count+1)
	}

	slots := make([]Slot, 0, count)
	var prev time.Time
	for i := 0; i < count; i++ {
		bandStart := rangeStart.Add(time.Duration(i) * bandDur)
		bandEnd := rangeStart.Add(time.Duration(i+1) * bandDur)
		if i == count-1 {
			bandEnd = rangeEnd
		}
		low := bandStart
		if i > 0 && prev.Add(minGap).After(low) {
			low = prev.Add(minGap)
		}
		remain := count - 1 - i
		maxAllowed := rangeEnd.Add(-time.Duration(remain)*minGap - time.Second)
		high := bandEnd
		if maxAllowed.Before(high) {
			high = maxAllowed
		}
		chosen := low
		if high.After(low) {
			spanSec := int64(high.Sub(low) / time.Second)
			if spanSec > 1 {
				offsetSec := randInt64(rng, spanSec)
				chosen = low.Add(time.Duration(offsetSec) * time.Second)
			}
		}
		if !chosen.Before(rangeEnd) {
			chosen = rangeEnd.Add(-time.Second)
		}
		prev = chosen
		slots = append(slots, Slot{
			Index:       startIndex + i,
			ScheduledAt: chosen,
			Status:      SlotStatusPending,
		})
	}
	return slots
}

// EnsureDailyState handles month rollover, daily schedule creation, and skipping past-due
// slots so starting late or resuming from sleep never sends a burst of backlog messages.
func EnsureDailyState(st *State, now time.Time, cfg Config, rng io.Reader) bool {
	changed := false
	monthKey := now.Format("2006-01")
	if st.MonthKey != monthKey {
		st.MonthKey = monthKey
		st.MonthlyPushUsed = 0
		changed = true
	}
	dateKey := now.Format("2006-01-02")
	if st.ScheduleDate != dateKey || len(st.Slots) == 0 {
		st.ScheduleDate = dateKey
		st.Slots = GenerateDailySlots(now, cfg.StartHour, cfg.EndHour, cfg.DailyCount, rng)
		changed = true
	}
	for i := range st.Slots {
		if st.Slots[i].Status == SlotStatusPending && now.Sub(st.Slots[i].ScheduledAt) > missedGraceWindow {
			st.Slots[i].Status = SlotStatusSkippedMissed
			st.Slots[i].Error = "予定時刻を過ぎたため自動スキップ（まとめ送信防止）"
			changed = true
		}
	}
	before := len(st.SentTopics)
	st.PruneSentTopics(now)
	if len(st.SentTopics) != before {
		changed = true
	}
	return changed
}

// RegenerateRemainingSlots preserves completed/skipped slots for today and re-rolls any
// pending future slots within the remaining active window.
func RegenerateRemainingSlots(st *State, now time.Time, cfg Config, rng io.Reader) bool {
	EnsureDailyState(st, now, cfg, rng)
	var kept []Slot
	pendingCount := 0
	for _, sl := range st.Slots {
		if sl.Status == SlotStatusPending {
			pendingCount++
		} else {
			kept = append(kept, sl)
		}
	}
	if pendingCount == 0 {
		return false
	}
	winStart, winEnd := activeWindowBounds(now, cfg.StartHour, cfg.EndHour)
	rangeStart := winStart
	if now.Add(time.Minute).After(rangeStart) {
		rangeStart = now.Add(time.Minute)
	}
	if !rangeStart.Before(winEnd) {
		for i := range st.Slots {
			if st.Slots[i].Status == SlotStatusPending {
				st.Slots[i].Status = SlotStatusSkippedMissed
				st.Slots[i].Error = "本日の稼働時間帯が終了しました"
			}
		}
		return true
	}
	fresh := generateSlotsInRange(rangeStart, winEnd, len(kept), pendingCount, rng)
	st.Slots = append(kept, fresh...)
	for i := range st.Slots {
		st.Slots[i].Index = i
	}
	return true
}

// NextDueSlot finds the next pending slot that is currently due within the grace window.
func NextDueSlot(st *State, now time.Time, cfg Config) (int, bool) {
	if !IsWithinActiveWindow(now, cfg) {
		return -1, false
	}
	for i, sl := range st.Slots {
		if sl.Status != SlotStatusPending {
			continue
		}
		if !now.Before(sl.ScheduledAt) && now.Sub(sl.ScheduledAt) <= missedGraceWindow {
			return i, true
		}
	}
	return -1, false
}

// CanConsumePush checks whether a LINE Push call is permitted under the monthly safety limit.
func CanConsumePush(st *State, now time.Time, cfg Config) error {
	monthKey := now.Format("2006-01")
	used := st.MonthlyPushUsed
	if st.MonthKey != monthKey {
		used = 0
	}
	if used >= cfg.MonthlyPushLimit {
		return fmt.Errorf("今月のLINE Push上限 (%d/%d通) に達したため停止しました", used, cfg.MonthlyPushLimit)
	}
	return nil
}

// RecordPushConsumed increments the monthly Push counter (handling month rollover).
func RecordPushConsumed(st *State, now time.Time) {
	monthKey := now.Format("2006-01")
	if st.MonthKey != monthKey {
		st.MonthKey = monthKey
		st.MonthlyPushUsed = 0
	}
	st.MonthlyPushUsed++
}
