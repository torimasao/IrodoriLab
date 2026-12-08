package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"irodori-lab/internal/codie"
	"irodori-lab/internal/linebridge"
)

func testAppWithLine(t *testing.T) *App {
	t.Helper()
	a := testApp(t)
	store := linebridge.MemoryStore(linebridge.DefaultConfig(), linebridge.Secrets{}, linebridge.State{})
	svc := linebridge.NewService(store)
	a.lineSvc = svc
	t.Cleanup(func() {
		svc.Close()
	})
	return a
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestLineEndpointsAuthAndIsolation(t *testing.T) {
	a := testAppWithLine(t)

	// Unauthenticated request must fail with 401.
	r := request(t, a, "GET", "/api/line/status", "", "", "", a.host)
	if r.Code != 401 {
		t.Fatalf("expected 401 without token, got %d", r.Code)
	}

	// Bad Origin must fail with 403.
	r = request(t, a, "GET", "/api/line/status", "", a.token, "https://evil.example", a.host)
	if r.Code != 403 {
		t.Fatalf("expected 403 with bad origin, got %d", r.Code)
	}

	// Valid request succeeds and does not leak secrets.
	r = request(t, a, "GET", "/api/line/status", "", a.token, "", a.host)
	if r.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", r.Code, r.Body.String())
	}

	// Legacy personal import endpoints must be removed (404).
	for _, removedPath := range []string{"/api/line/import/companion", "/api/line/import/pilot"} {
		r = request(t, a, "POST", removedPath, "{}", a.token, "", a.host)
		if r.Code != 404 {
			t.Fatalf("expected 404 for removed %s, got %d", removedPath, r.Code)
		}
	}
}

func TestLineSettingsConflictAndWebhookPort(t *testing.T) {
	a := testAppWithLine(t)
	a.cfg.APIEnabled = true
	a.cfg.APIPort = 8088

	// Port collision between OpenAI API and LINE Webhook must be rejected with 400.
	payload := `{"config":{"enabled":false,"daily_count":6,"start_hour":8,"end_hour":23,"monthly_push_limit":190,"webhook_enabled":true,"webhook_port":8088,"reply_speech":"none","allow_only_configured_user":true},"secrets":{}}`
	r := request(t, a, "POST", "/api/line/settings", payload, a.token, "", a.host)
	if r.Code != 400 {
		t.Fatalf("expected 400 on port collision, got %d: %s", r.Code, r.Body.String())
	}

	// Save with free port starts isolated Webhook server on /healthz and keeps /api/* unexposed there.
	port := freeLocalPort(t)
	payloadOK := fmt.Sprintf(`{"config":{"enabled":true,"daily_count":6,"start_hour":8,"end_hour":23,"monthly_push_limit":190,"weather_city":"横浜","webhook_enabled":true,"webhook_port":%d,"reply_speech":"none","allow_only_configured_user":true},"secrets":{"channel_access_token":"tok-123456789abcd","channel_secret":"sec-987654321xyz","user_id":"U1234567890abcdef1234567890abcdef"}}`, port)
	r = request(t, a, "POST", "/api/line/settings", payloadOK, a.token, "", a.host)
	if r.Code != 200 {
		t.Fatalf("expected 200 saving LINE settings, got %d: %s", r.Code, r.Body.String())
	}
	if strings.Contains(r.Body.String(), "tok-123456789abcd") || strings.Contains(r.Body.String(), "sec-987654321xyz") {
		t.Fatalf("response leaked raw secrets: %s", r.Body.String())
	}
	if !a.lineSvc.KeepAliveNeeded() {
		t.Fatalf("expected KeepAliveNeeded=true when webhook/proactive enabled")
	}

	hc := &http.Client{Timeout: 2 * time.Second}
	healthResp, err := hc.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if err != nil {
		t.Fatalf("webhook healthz request failed: %v", err)
	}
	healthResp.Body.Close()
	if healthResp.StatusCode != 200 {
		t.Fatalf("expected 200 from /healthz, got %d", healthResp.StatusCode)
	}

	// Admin API path must NEVER be exposed on the webhook port.
	adminProbe, err := hc.Get(fmt.Sprintf("http://127.0.0.1:%d/api/state", port))
	if err != nil {
		t.Fatalf("webhook probe failed: %v", err)
	}
	adminProbe.Body.Close()
	if adminProbe.StatusCode != 404 {
		t.Fatalf("expected 404 for /api/state on webhook port, got %d", adminProbe.StatusCode)
	}
}

func TestLinePairingEndpoints(t *testing.T) {
	if runtime.GOOS != "windows" {
		// In-memory store works cross-platform too, verify flow here.
	}
	a := testAppWithLine(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case codie.Prefix + "/auth/bootstrap":
			_, _ = w.Write([]byte(`{"success":true,"data":{"user_id":"u-test","device_logged_in":true}}`))
		case codie.Prefix + "/auth/pair/request":
			_, _ = w.Write([]byte(`{"success":true,"data":{"challenge_id":"chal-test"}}`))
		case codie.Prefix + "/auth/pair/confirm":
			_, _ = w.Write([]byte(`{"success":true,"data":{"local_secret":"sec-test","local_session_id":"sess-test"}}`))
		case codie.Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case codie.Prefix + "/data/user/ai/backend":
			_, _ = w.Write([]byte(`{"success":true,"data":{"active_state":"Idle"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	beginBody, _ := json.Marshal(map[string]string{"device_url": srv.URL})
	r1 := request(t, a, "POST", "/api/line/pair/begin", string(beginBody), a.token, "", a.host)
	if r1.Code != 200 {
		t.Fatalf("pair/begin failed: %d %s", r1.Code, r1.Body.String())
	}
	r2 := request(t, a, "POST", "/api/line/pair/confirm", `{"pairing_code":"123456"}`, a.token, "", a.host)
	if r2.Code != 200 {
		t.Fatalf("pair/confirm failed: %d %s", r2.Code, r2.Body.String())
	}
	var resp struct {
		OK       bool                         `json:"ok"`
		Snapshot linebridge.DashboardSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(r2.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !resp.Snapshot.Secrets.CodiePaired || !resp.Snapshot.Device.Reachable {
		t.Fatalf("unexpected pairing confirm snapshot: %+v", resp.Snapshot)
	}

	// Verify new group checkboxes & target ID persist via POST /api/line/settings and appear in GET /api/line/status.
	grpPayload := `{"config":{"enabled":true,"daily_count":6,"start_hour":8,"end_hour":23,"monthly_push_limit":190,"webhook_enabled":false,"webhook_port":18195,"reply_speech":"none","allow_only_configured_user":true,"group_enabled":true,"group_reply_without_mention":true,"group_proactive_enabled":true,"group_proactive_target_id":"Cgroup999"},"secrets":{}}`
	rs := request(t, a, "POST", "/api/line/settings", grpPayload, a.token, "", a.host)
	if rs.Code != 200 {
		t.Fatalf("save group options failed: %d %s", rs.Code, rs.Body.String())
	}
	rg := request(t, a, "GET", "/api/line/status", "", a.token, "", a.host)
	if rg.Code != 200 {
		t.Fatalf("get status failed: %d", rg.Code)
	}
	var snap linebridge.DashboardSnapshot
	if err := json.Unmarshal(rg.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.Config.GroupEnabled || !snap.Config.GroupReplyWithoutMention || !snap.Config.GroupProactiveEnabled || snap.Config.GroupProactiveTargetID != "Cgroup999" {
		t.Fatalf("new group fields did not round-trip cleanly: %+v", snap.Config)
	}
}
