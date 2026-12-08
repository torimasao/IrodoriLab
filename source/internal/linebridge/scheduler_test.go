package linebridge

import (
	"bytes"
	"runtime"
	"testing"
	"time"
)

func testJSTLocation(t *testing.T) *time.Location {
	t.Helper()
	return time.FixedZone("JST", 9*3600)
}

func TestGenerateDailySlotsBoundsAndGap(t *testing.T) {
	loc := testJSTLocation(t)
	day := time.Date(2026, 12, 8, 12, 0, 0, 0, loc)
	for seed := 0; seed < 10; seed++ {
		rng := bytes.NewReader(bytes.Repeat([]byte{byte(seed*29 + 3), byte(seed*71 + 11)}, 64))
		slots := GenerateDailySlots(day, 8, 23, 6, rng)
		if len(slots) != 6 {
			t.Fatalf("seed=%d: want 6 slots, got %d", seed, len(slots))
		}
		winStart := time.Date(2026, 12, 8, 8, 0, 0, 0, loc)
		winEnd := time.Date(2026, 12, 8, 23, 0, 0, 0, loc)
		for i, sl := range slots {
			if sl.Status != SlotStatusPending {
				t.Fatalf("slot %d status=%s", i, sl.Status)
			}
			if sl.ScheduledAt.Before(winStart) || !sl.ScheduledAt.Before(winEnd) {
				t.Fatalf("slot %d out of 08:00..23:00 bounds: %v", i, sl.ScheduledAt)
			}
			if i > 0 {
				gap := sl.ScheduledAt.Sub(slots[i-1].ScheduledAt)
				if gap < 45*time.Minute {
					t.Fatalf("slot %d gap too small: %v", i, gap)
				}
			}
		}
	}
}

func TestNightWindowAndMissedBacklogNoBurst(t *testing.T) {
	loc := testJSTLocation(t)
	cfg := DefaultConfig()
	nowMorning := time.Date(2026, 12, 8, 8, 0, 0, 0, loc)
	st := State{}
	EnsureDailyState(&st, nowMorning, cfg, nil)

	st.Slots[0].ScheduledAt = time.Date(2026, 12, 8, 23, 10, 0, 0, loc)
	night := time.Date(2026, 12, 8, 23, 15, 0, 0, loc)
	if _, ok := NextDueSlot(&st, night, cfg); ok {
		t.Fatal("expected no due slot during nighttime 23:15")
	}
	early := time.Date(2026, 12, 8, 3, 0, 0, 0, loc)
	if _, ok := NextDueSlot(&st, early, cfg); ok {
		t.Fatal("expected no due slot at 03:00")
	}

	st2 := State{
		ScheduleDate: "2026-12-08",
		MonthKey:     "2026-12",
		Slots: []Slot{
			{Index: 0, ScheduledAt: time.Date(2026, 12, 8, 9, 0, 0, 0, loc), Status: SlotStatusPending},
			{Index: 1, ScheduledAt: time.Date(2026, 12, 8, 12, 0, 0, 0, loc), Status: SlotStatusPending},
			{Index: 2, ScheduledAt: time.Date(2026, 12, 8, 17, 50, 0, 0, loc), Status: SlotStatusPending},
			{Index: 3, ScheduledAt: time.Date(2026, 12, 8, 20, 0, 0, 0, loc), Status: SlotStatusPending},
		},
	}
	lateNow := time.Date(2026, 12, 8, 18, 0, 0, 0, loc)
	EnsureDailyState(&st2, lateNow, cfg, nil)
	if st2.Slots[0].Status != SlotStatusSkippedMissed || st2.Slots[1].Status != SlotStatusSkippedMissed {
		t.Fatalf("expected old slots to be skipped_missed, got %s, %s", st2.Slots[0].Status, st2.Slots[1].Status)
	}
	if st2.Slots[2].Status != SlotStatusPending || st2.Slots[3].Status != SlotStatusPending {
		t.Fatalf("expected recent/future slots to stay pending")
	}
	if idx, ok := NextDueSlot(&st2, lateNow, cfg); !ok || idx != 2 {
		t.Fatalf("expected slot 2 to be due within grace window, got idx=%d ok=%v", idx, ok)
	}
}

func TestMonthlyLimitAndRollover(t *testing.T) {
	loc := testJSTLocation(t)
	cfg := DefaultConfig()
	cfg.MonthlyPushLimit = 190
	dec := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	st := State{MonthKey: "2026-12", MonthlyPushUsed: 190}
	if err := CanConsumePush(&st, dec, cfg); err == nil {
		t.Fatal("expected monthly limit error at 190/190")
	}

	jan := time.Date(2027, 1, 1, 9, 0, 0, 0, loc)
	if err := CanConsumePush(&st, jan, cfg); err != nil {
		t.Fatalf("expected rollover month to permit push, got %v", err)
	}
	EnsureDailyState(&st, jan, cfg, nil)
	if st.MonthKey != "2027-01" || st.MonthlyPushUsed != 0 {
		t.Fatalf("expected month reset, got key=%s used=%d", st.MonthKey, st.MonthlyPushUsed)
	}
}

func TestRegenerateRemainingSlotsPreservesSent(t *testing.T) {
	loc := testJSTLocation(t)
	cfg := DefaultConfig()
	now := time.Date(2026, 12, 8, 13, 0, 0, 0, loc)
	sentAt := time.Date(2026, 12, 8, 9, 15, 0, 0, loc)
	st := State{
		ScheduleDate: "2026-12-08",
		MonthKey:     "2026-12",
		Slots: []Slot{
			{Index: 0, ScheduledAt: sentAt, Status: SlotStatusSent, SentAt: &sentAt},
			{Index: 1, ScheduledAt: time.Date(2026, 12, 8, 14, 0, 0, 0, loc), Status: SlotStatusPending},
			{Index: 2, ScheduledAt: time.Date(2026, 12, 8, 18, 0, 0, 0, loc), Status: SlotStatusPending},
		},
	}
	if !RegenerateRemainingSlots(&st, now, cfg, nil) {
		t.Fatal("expected RegenerateRemainingSlots to succeed")
	}
	if len(st.Slots) != 3 || st.Slots[0].Status != SlotStatusSent {
		t.Fatalf("expected sent slot preserved, got %+v", st.Slots)
	}
	for i := 1; i < len(st.Slots); i++ {
		if !st.Slots[i].ScheduledAt.After(now) {
			t.Fatalf("expected regenerated slot %d in future, got %v", i, st.Slots[i].ScheduledAt)
		}
	}
}

func TestStorePersistenceAndMaskedSecrets(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI store test requires Windows")
	}
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.WeatherCity = "横浜"
	cfg.TopicKeywords = []string{"アニメ", "AI"}
	if err := st.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := st.MergeAndSaveSecrets(Secrets{
		ChannelAccessToken: "line-access-token-1234567890abcd",
		ChannelSecret:      "line-secret-xyz9876",
		UserID:             "U1234567890abcdef1234567890abcdef",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.MergeAndSaveSecrets(Secrets{ChannelAccessToken: ""}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Config().Enabled || reloaded.Config().WeatherCity != "横浜" {
		t.Fatalf("unexpected reloaded config: %+v", reloaded.Config())
	}
	sec := reloaded.Secrets()
	if sec.ChannelAccessToken != "line-access-token-1234567890abcd" || sec.ChannelSecret != "line-secret-xyz9876" {
		t.Fatalf("secrets were not preserved/decrypted cleanly")
	}
	masked := sec.Masked()
	if masked.ChannelAccessToken != "****abcd" || !masked.HasChannelSecret {
		t.Fatalf("unexpected masked secrets: %+v", masked)
	}
}
