package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T) *App {
	t.Helper()
	data := t.TempDir()
	if e := extractBackend(data); e != nil {
		t.Fatal(e)
	}
	cfg := defaultConfig(data)
	cfg.Python = ""
	cfg.SourceDir = ""
	cfg.APIEnabled = false
	return &App{
		data:       data,
		host:       "127.0.0.1:9000",
		token:      "test-token",
		cfg:        cfg,
		state:      State{Phase: "idle"},
		closing:    make(chan struct{}),
		lastSeen:   time.Now(),
		apiWaiters: map[string]chan apiJobResult{},
		apiPending: map[string]map[string]any{},
		jobSem:     make(chan struct{}, 1),
	}
}
func request(t *testing.T, a *App, method, path, body, token, origin, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://"+a.host+path, strings.NewReader(body))
	req.Host = host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.handler().ServeHTTP(rec, req)
	return rec
}
func TestAuthOriginAndHost(t *testing.T) {
	a := testApp(t)
	tests := []struct {
		name, token, origin, host string
		want                      int
	}{
		{"missing token", "", "", a.host, 401}, {"wrong token", "wrong", "", a.host, 401},
		{"bad origin", a.token, "https://evil.example", a.host, 403}, {"dns rebinding", a.token, "", "evil.example", 403},
		{"valid", a.token, "http://" + a.host, a.host, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := request(t, a, "GET", "/api/config", "", tt.token, tt.origin, tt.host)
			if r.Code != tt.want {
				t.Fatalf("got %d: %s", r.Code, r.Body.String())
			}
		})
	}
}
func TestTraversalAndMethod(t *testing.T) {
	a := testApp(t)
	for _, path := range []string{"/api/artifact/../config.json", "/api/artifact/a.wav", "/api/artifact/%2e%2e%2fconfig.json"} {
		r := request(t, a, "GET", path, "", a.token, "", a.host)
		if r.Code != 404 {
			t.Fatal(path, r.Code)
		}
	}
	r := request(t, a, "DELETE", "/api/config", "{}", a.token, "", a.host)
	if r.Code != 405 {
		t.Fatal(r.Code)
	}
}
func TestConfigValidation(t *testing.T) {
	a := testApp(t)
	c := a.cfg
	c.MaxGraphs = 0
	if validateConfig(c) == nil {
		t.Fatal("accepted zero graphs")
	}
	c = a.cfg
	c.Preset = "mf_int8"
	c.Device = "cpu"
	if validateConfig(c) == nil {
		t.Fatal("accepted CPU quant")
	}
	c = a.cfg
	c.Checkpoint = "danger.pt"
	if validateConfig(c) == nil {
		t.Fatal("accepted pickle")
	}
	c = a.cfg
	c.DurationScale = 0.2
	if validateConfig(c) == nil {
		t.Fatal("accepted out-of-range duration_scale")
	}
	if validateConfig(a.cfg) != nil {
		t.Fatal("default invalid")
	}
}
func TestRequestValidation(t *testing.T) {
	good := Request{Text: "hello", Repeats: 1, Seed: 42, DurationScale: 0.85}
	if validateRequest(good) != nil {
		t.Fatal("valid rejected")
	}
	for _, r := range []Request{{Text: "", Repeats: 1}, {Text: strings.Repeat("a", 1201), Repeats: 1}, {Text: "a", Repeats: 0}, {Text: "a", Repeats: 1, Steps: 81}, {Text: "a", Repeats: 1, Seconds: .1}, {Text: "a", Repeats: 1, DurationScale: 0.2}, {Text: "a", Repeats: 1, DurationScale: 2.0}} {
		if validateRequest(r) == nil {
			t.Fatal("invalid accepted", r)
		}
	}
}
func TestConfigPersistenceAndStrictJSON(t *testing.T) {
	a := testApp(t)
	c := a.cfg
	c.MaxGraphs = 3
	b, _ := json.Marshal(c)
	r := request(t, a, "POST", "/api/config", string(b), a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	disk, e := os.ReadFile(filepath.Join(a.data, "config.json"))
	if e != nil {
		t.Fatal(e)
	}
	r = request(t, a, "POST", "/api/config", string(b)+" {}", a.token, "", a.host)
	if r.Code != 400 {
		t.Fatal("trailing JSON accepted")
	}
	r = request(t, a, "POST", "/api/config", `{"unexpected":true}`, a.token, "", a.host)
	if r.Code != 400 {
		t.Fatal("unknown accepted")
	}
	after, _ := os.ReadFile(filepath.Join(a.data, "config.json"))
	if !bytes.Equal(disk, after) {
		t.Fatal("invalid save changed disk")
	}
	a.mu.Lock()
	a.state.Busy = true
	a.mu.Unlock()
	r = request(t, a, "POST", "/api/config", string(b), a.token, "", a.host)
	if r.Code != 409 {
		t.Fatal("saved while busy")
	}
}
func TestContentTypeAndLimits(t *testing.T) {
	a := testApp(t)
	r := httptest.NewRequest("POST", "http://"+a.host+"/api/cancel", strings.NewReader("{}"))
	r.Host = a.host
	r.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	a.handler().ServeHTTP(rec, r)
	if rec.Code != 415 {
		t.Fatal(rec.Code)
	}
	result := request(t, a, "POST", "/api/generate", `{"text":"`+strings.Repeat("x", 140000)+`"}`, a.token, "", a.host)
	if result.Code != 400 {
		t.Fatal(result.Code)
	}
}
func TestStaticAssetsAndSecurityHeaders(t *testing.T) {
	a := testApp(t)
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		r := request(t, a, "GET", path, "", "", "", a.host)
		if r.Code != 200 || r.Body.Len() == 0 {
			t.Fatal(path, r.Code)
		}
		if !strings.Contains(r.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal("missing CSP")
		}
	}
}
func TestStartupFailureIsVisible(t *testing.T) {
	a := testApp(t)
	r := request(t, a, "POST", "/api/generate", `{"text":"a","repeats":1,"seed":42}`, a.token, "", a.host)
	if r.Code != 500 {
		t.Fatal(r.Code)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.Busy || a.state.Error == "" {
		t.Fatal("error not terminal")
	}
}
func TestEventFailureDoesNotTurnIntoIdle(t *testing.T) {
	a := testApp(t)
	w := &Worker{}
	a.worker = w
	a.state.Busy = true
	a.handleEvent(w, map[string]any{"event": "error", "message": "boom"})
	a.handleEvent(w, map[string]any{"event": "phase", "phase": "idle"})
	if a.state.Phase != "error" || a.state.Busy {
		t.Fatal("error hidden")
	}
}
func TestCancellationIsNotHidden(t *testing.T) {
	a := testApp(t)
	w := &Worker{}
	a.worker = w
	a.state.Busy = true
	a.handleEvent(w, map[string]any{"event": "cancelled"})
	a.handleEvent(w, map[string]any{"event": "phase", "phase": "idle"})
	if a.state.Phase != "cancelled" {
		t.Fatal(a.state.Phase)
	}
}
func findTestPython(t *testing.T) string {
	t.Helper()
	var candidates []string
	if p := os.Getenv("IRODORI_LAB_PYTHON"); p != "" && exists(p) {
		candidates = append(candidates, p)
	}
	if py, e := exec.LookPath("python"); e == nil {
		candidates = append(candidates, py)
	}
	for _, c := range candidates {
		if strings.Contains(strings.ToLower(c), "windowsapps") {
			continue
		}
		if err := exec.Command(c, "--version").Run(); err == nil {
			return c
		}
	}
	t.Skip("working python runtime not installed (set IRODORI_LAB_PYTHON to run demo worker tests)")
	return ""
}
func TestWorkerDemoLifecycle(t *testing.T) {
	py := findTestPython(t)
	a := testApp(t)
	a.cfg.Python = py
	a.demo = true
	defer a.stopWorker(true)
	r := request(t, a, "POST", "/api/generate", `{"text":"test","seed":42,"repeats":1}`, a.token, "", a.host)
	if r.Code != 202 {
		t.Fatal(r.Code, r.Body.String())
	}
	duplicate := request(t, a, "POST", "/api/generate", `{"text":"test","seed":42,"repeats":1}`, a.token, "", a.host)
	if duplicate.Code != 409 {
		t.Fatal("double generation accepted", duplicate.Code)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		busy := a.state.Busy
		a.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	a.mu.Lock()
	rows := append([]map[string]any{}, a.state.Results...)
	busy := a.state.Busy
	a.mu.Unlock()
	if busy || len(rows) != 1 {
		t.Fatal("missing demo result", busy, len(rows))
	}
	if rows[0]["preset"] != "DEMO-NOT-TTS" {
		t.Fatal("demo not labeled")
	}
	name := rows[0]["filename"].(string)
	file := request(t, a, "GET", "/api/artifact/"+name, "", a.token, "", a.host)
	if file.Code != 200 || !strings.HasPrefix(file.Body.String(), "RIFF") {
		t.Fatal("bad WAV")
	}
	r = request(t, a, "POST", "/api/generate", `{"text":"test","seed":42,"repeats":1}`, a.token, "", a.host)
	if r.Code != 202 {
		t.Fatal(r.Code)
	}
	r = request(t, a, "POST", "/api/cancel", `{}`, a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code)
	}
	time.Sleep(650 * time.Millisecond)
	a.mu.Lock()
	phase := a.state.Phase
	count := len(a.state.Results)
	a.mu.Unlock()
	if phase != "cancelled" || count != 1 {
		t.Fatal("cancel failed", phase, count)
	}
	a.stopWorker(true)
	a.mu.Lock()
	alive := a.state.WorkerAlive
	a.mu.Unlock()
	if alive {
		t.Fatal("still alive")
	}
}
func TestAtomicJSONAndBoundedLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if e := atomicJSON(p, map[string]int{"a": 1}); e != nil {
		t.Fatal(e)
	}
	if e := atomicJSON(p, map[string]int{"a": 2}); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(p)
	if !bytes.Contains(b, []byte("2")) {
		t.Fatal("replacement failed")
	}
	var out bytes.Buffer
	cw := cappedWriter{w: &out, remaining: 3}
	n, e := io.Copy(&cw, strings.NewReader("abcdef"))
	if n != 6 || e != nil || out.String() != "abc" {
		t.Fatal(n, e, out.String())
	}
}
func TestRandomToken(t *testing.T) {
	a, b := randomID(), randomID()
	if len(a) != 64 || a == b {
		t.Fatal("invalid token")
	}
}

func TestEngineConfigChangedSplit(t *testing.T) {
	base := defaultConfig(t.TempDir())
	sameEngine := base
	sameEngine.APIPort = 9090
	sameEngine.APIKey = "secret"
	sameEngine.ActiveVoiceSlot = "V-05"
	sameEngine.VoiceMode = "design"
	if engineConfigChanged(base, sameEngine) {
		t.Fatal("API/voice-only config change should not restart worker")
	}
	diffEngine := base
	diffEngine.Graphs = !base.Graphs
	if !engineConfigChanged(base, diffEngine) {
		t.Fatal("engine config change must trigger worker restart")
	}
}

func TestVoiceSlotsLifecycle(t *testing.T) {
	a := testApp(t)
	r := request(t, a, "GET", "/api/voices", "", a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	var listResp struct {
		Slots []VoiceSlotView `json:"slots"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Slots) != 10 {
		t.Fatalf("expected 10 slots, got %d", len(listResp.Slots))
	}
	// Create a valid dummy WAV file to register into V-02.
	wavPath := filepath.Join(t.TempDir(), "sample_akari.wav")
	wavBytes := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	if err := os.WriteFile(wavPath, wavBytes, 0600); err != nil {
		t.Fatal(err)
	}
	regBody, _ := json.Marshal(map[string]any{"slot": "V-02", "source_path": wavPath, "name": "Akari"})
	r = request(t, a, "POST", "/api/voices/register", string(regBody), a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	// Audio preview endpoint should serve V-02.
	r = request(t, a, "GET", "/api/voices/audio/V-02", "", a.token, "", a.host)
	if r.Code != 200 || !strings.HasPrefix(r.Body.String(), "RIFF") {
		t.Fatal("failed to serve slot audio", r.Code)
	}
	// Rename V-02.
	r = request(t, a, "POST", "/api/voices/rename", `{"slot":"V-02","name":"Akari-v2"}`, a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	// Select V-02 as active.
	r = request(t, a, "POST", "/api/voices/select", `{"slot":"V-02","voice_mode":"custom","default_caption":"calm"}`, a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	// Resolve by slot ID, display name, and fallback.
	rv, err := a.resolveVoiceForAPI("Akari-v2", a.cfg)
	if err != nil || rv.VoiceID != "V-02" || rv.Reference == "" {
		t.Fatal("resolve by display name failed", rv, err)
	}
	rv, err = a.resolveVoiceForAPI("C-02", a.cfg)
	if err != nil || rv.VoiceID != "V-02" {
		t.Fatal("fallback resolve failed", rv, err)
	}
	// Delete V-02.
	r = request(t, a, "POST", "/api/voices/delete", `{"slot":"V-02"}`, a.token, "", a.host)
	if r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	r = request(t, a, "GET", "/api/voices/audio/V-02", "", a.token, "", a.host)
	if r.Code != 404 {
		t.Fatal("deleted slot still served", r.Code)
	}
}

func TestOpenAIAPIEndpointsAndDemoSpeech(t *testing.T) {
	py := findTestPython(t)
	a := testApp(t)
	a.cfg.Python = py
	a.cfg.APIKey = "secret-test-key"
	a.cfg.APIModelName = "irodori-tts"
	a.demo = true
	defer a.stopWorker(true)

	// Register V-01 so voices endpoint returns it.
	wavBytes := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	if _, err := a.registerVoiceBytes("V-01", "v1.wav", wavBytes, "TestVoice"); err != nil {
		t.Fatal(err)
	}
	h := a.openaiHandler()

	// Health requires no auth.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:8088/health", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatal("health failed", rec.Code, rec.Body.String())
	}

	// /v1/models rejects missing/wrong API key.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://127.0.0.1:8088/v1/models", nil))
	if rec.Code != 401 {
		t.Fatal("expected 401 without key, got", rec.Code)
	}
	req := httptest.NewRequest("GET", "http://127.0.0.1:8088/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret-test-key")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"irodori-tts"`) {
		t.Fatal("/v1/models failed", rec.Code, rec.Body.String())
	}

	// /v1/audio/voices lists V-01 and none.
	req = httptest.NewRequest("GET", "http://127.0.0.1:8088/v1/audio/voices", nil)
	req.Header.Set("Authorization", "Bearer secret-test-key")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"V-01"`) || !strings.Contains(rec.Body.String(), `"none"`) {
		t.Fatal("/v1/audio/voices failed", rec.Code, rec.Body.String())
	}

	// /v1/audio/speech WAV with fallback voice (C-02 -> V-01).
	req = httptest.NewRequest("POST", "http://127.0.0.1:8088/v1/audio/speech", strings.NewReader(`{"model":"tts-1","voice":"C-02","input":"こんにちは","response_format":"wav"}`))
	req.Header.Set("Authorization", "Bearer secret-test-key")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "RIFF") || rec.Header().Get("X-Irodori-Voice") != "V-01" {
		t.Fatal("speech wav failed", rec.Code, rec.Header(), rec.Body.String()[:min(120, rec.Body.Len())])
	}

	// /v1/audio/speech PCM.
	req = httptest.NewRequest("POST", "http://127.0.0.1:8088/v1/audio/speech", strings.NewReader(`{"model":"irodori-tts","voice":"V-01","input":"テスト","response_format":"pcm"}`))
	req.Header.Set("Authorization", "Bearer secret-test-key")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.Len() != 8000 || rec.Header().Get("Content-Type") != "audio/pcm" {
		t.Fatal("speech pcm failed", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Type"))
	}

	// Concurrent 2 requests queue cleanly and both succeed.
	done := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r2 := httptest.NewRequest("POST", "http://127.0.0.1:8088/v1/audio/speech", strings.NewReader(`{"model":"irodori-tts","voice":"V-01","input":"同時テスト","response_format":"wav"}`))
			r2.Header.Set("Authorization", "Bearer secret-test-key")
			r2.Header.Set("Content-Type", "application/json")
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, r2)
			done <- rec2.Code
		}()
	}
	for i := 0; i < 2; i++ {
		if code := <-done; code != 200 {
			t.Fatalf("queued speech request returned %d", code)
		}
	}
}

func TestNormalizeSourceDir(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "irodori_tts")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "inference_runtime.py"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	// Selecting root works directly; selecting irodori_tts auto-corrects to parent.
	if got := normalizeSourceDir(root); got != root {
		t.Fatalf("root mismatch: %s", got)
	}
	if got := normalizeSourceDir(pkg); got != root {
		t.Fatalf("child irodori_tts should normalize to parent: got %s want %s", got, root)
	}
	// src/ layout auto-corrects to src/.
	root2 := t.TempDir()
	srcPkg := filepath.Join(root2, "src", "irodori_tts")
	if err := os.MkdirAll(srcPkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcPkg, "inference_runtime.py"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	if got := normalizeSourceDir(root2); got != filepath.Join(root2, "src") {
		t.Fatalf("src layout mismatch: got %s", got)
	}
}

func TestParseSpeechDevices(t *testing.T) {
	sample := strings.Join([]string{
		"Vulkan0    gpu   NVIDIA GeForce RTX 3070 Laptop GPU, 8.4 GB, 7.6 GB free",
		"Vulkan1    igpu  AMD Radeon(TM) Graphics, 17.1 GB, 16.3 GB free",
		"CPU        cpu   AMD Ryzen 7 5800H with Radeon Graphics, 33.7 GB, 15.7 GB free",
	}, "\n")
	devs := parseSpeechDevicesOutput(sample)
	if len(devs) != 3 {
		t.Fatalf("expected 3 devices, got %d: %+v", len(devs), devs)
	}
	if devs[0].Name != "Vulkan0" || devs[0].Kind != "gpu" {
		t.Fatalf("unexpected dev[0]: %+v", devs[0])
	}
	if devs[1].Name != "Vulkan1" || devs[1].Kind != "igpu" || !strings.Contains(devs[1].Description, "AMD Radeon") {
		t.Fatalf("unexpected dev[1]: %+v", devs[1])
	}
	if devs[2].Name != "CPU" || devs[2].Kind != "cpu" {
		t.Fatalf("unexpected dev[2]: %+v", devs[2])
	}
}

func TestSpeechCppConfigValidationAndDefaults(t *testing.T) {
	a := testApp(t)
	c := a.cfg
	// Simulate upgrading a v0.2.0 config.json that lacks new fields.
	c.EngineBackend = ""
	c.SpeechCppModel = ""
	c.SpeechCppDevice = ""
	c.DurationScale = 0
	normalizeConfigDefaults(&c)
	if c.EngineBackend != "pytorch" || c.SpeechCppModel != "irodori-tts-mf:q4_k" || c.SpeechCppDevice != "auto" || c.DurationScale != 0.85 {
		t.Fatalf("normalizeConfigDefaults failed: %+v", c)
	}
	if err := validateConfig(c); err != nil {
		t.Fatalf("normalized config rejected: %v", err)
	}

	c.EngineBackend = "speech_cpp"
	c.SpeechCppDevice = "Vulkan1"
	c.SpeechCppModel = "irodori-tts-mf:q8_0"
	c.SpeechCppThreads = 8
	if err := validateConfig(c); err != nil {
		t.Fatalf("valid speech_cpp config rejected: %v", err)
	}

	bad := c
	bad.EngineBackend = "invalid_engine"
	if validateConfig(bad) == nil {
		t.Fatal("accepted invalid engine_backend")
	}
	bad = c
	bad.SpeechCppModel = "unknown-model"
	if validateConfig(bad) == nil {
		t.Fatal("accepted invalid speech_cpp_model")
	}
	bad = c
	bad.SpeechCppDevice = "Vulkan1; rm -rf /"
	if validateConfig(bad) == nil {
		t.Fatal("accepted unsafe speech_cpp_device")
	}
	bad = c
	bad.SpeechCppThreads = 999
	if validateConfig(bad) == nil {
		t.Fatal("accepted out-of-range speech_cpp_threads")
	}
}

func TestSpeechCppMockOpenAISpeech(t *testing.T) {
	// Build a minimal valid 16-bit mono 48kHz WAV (0.5s = 48000 bytes PCM).
	pcmLen := 48000
	wavBuf := make([]byte, 44+pcmLen)
	copy(wavBuf[0:4], "RIFF")
	// chunk size = 36 + pcmLen
	wavBuf[4] = byte((36 + pcmLen) & 0xff)
	wavBuf[5] = byte(((36 + pcmLen) >> 8) & 0xff)
	wavBuf[6] = byte(((36 + pcmLen) >> 16) & 0xff)
	wavBuf[7] = byte(((36 + pcmLen) >> 24) & 0xff)
	copy(wavBuf[8:12], "WAVE")
	copy(wavBuf[12:16], "fmt ")
	wavBuf[16] = 16 // fmt chunk size
	wavBuf[20] = 1  // PCM
	wavBuf[22] = 1  // mono
	// sample rate 48000 = 0x0000BB80
	wavBuf[24] = 0x80
	wavBuf[25] = 0xbb
	// byte rate 96000 = 0x00017700
	wavBuf[28] = 0x00
	wavBuf[29] = 0x77
	wavBuf[30] = 0x01
	wavBuf[32] = 2  // block align
	wavBuf[34] = 16 // bits per sample
	copy(wavBuf[36:40], "data")
	wavBuf[40] = byte(pcmLen & 0xff)
	wavBuf[41] = byte((pcmLen >> 8) & 0xff)
	wavBuf[42] = byte((pcmLen >> 16) & 0xff)
	wavBuf[43] = byte((pcmLen >> 24) & 0xff)

	if dur := wavDurationSeconds(wavBuf); dur < 0.49 || dur > 0.51 {
		t.Fatalf("wavDurationSeconds mismatch: got %v want ~0.5", dur)
	}

	var gotModel, gotVoice string
	var gotScale float64
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/audio/speech":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel, _ = body["model"].(string)
			gotVoice, _ = body["voice"].(string)
			gotScale, _ = body["duration_scale"].(float64)
			w.Header().Set("Content-Type", "audio/wav")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(wavBuf)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockUpstream.Close()

	a := testApp(t)
	a.cfg.EngineBackend = "speech_cpp"
	a.cfg.SpeechCppDevice = "Vulkan1"
	a.cfg.SpeechCppModel = "irodori-tts-mf:q4_k"
	a.cfg.FFmpegExe = filepath.Join(a.data, "missing-ffmpeg.exe")
	a.cfg.VoiceMode = "custom"
	a.cfg.ActiveVoiceSlot = "V-01"
	a.cfg.DurationScale = 0.85
	a.speechSrv = &SpeechServer{
		baseURL:      mockUpstream.URL,
		done:         make(chan struct{}),
		loadedVoices: map[string]bool{"none": true, "V-01": true},
		modelID:      "Irodori-TTS-v4.1-Small-MF",
		device:       "Vulkan1",
		loadSeconds:  1.2,
	}
	if _, err := a.registerVoiceBytes("V-01", "sample.wav", wavBuf, "テスト声"); err != nil {
		t.Fatal(err)
	}
	// Reset dirty flag since mock server already advertises V-01.
	a.speechSrv.dirtyVoices = false

	h := a.openaiHandler()

	// /health exposes speech_cpp backend and Vulkan1 device.
	req := httptest.NewRequest("GET", "http://127.0.0.1:8088/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"backend":"speech_cpp"`) || !strings.Contains(rec.Body.String(), `"Vulkan1"`) {
		t.Fatalf("unexpected health response: %d %s", rec.Code, rec.Body.String())
	}

	// /v1/audio/speech WAV succeeds via mock speech.cpp server.
	req = httptest.NewRequest("POST", "http://127.0.0.1:8088/v1/audio/speech", strings.NewReader(`{"model":"tts-1","voice":"alloy","input":"こんにちは","response_format":"wav"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "audio/wav" || rec.Body.Len() != len(wavBuf) {
		t.Fatalf("speech_cpp wav failed: %d %s len=%d", rec.Code, rec.Body.String(), rec.Body.Len())
	}
	if gotModel != "Irodori-TTS-v4.1-Small-MF" || gotVoice != "V-01" || gotScale != 0.85 {
		t.Fatalf("unexpected upstream request: model=%q voice=%q scale=%v", gotModel, gotVoice, gotScale)
	}

	// Requesting opus without ffmpeg returns a clear error instead of crashing.
	req = httptest.NewRequest("POST", "http://127.0.0.1:8088/v1/audio/speech", strings.NewReader(`{"model":"tts-1","voice":"V-01","input":"こんにちは","response_format":"opus"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "ffmpeg.exe") {
		t.Fatalf("expected helpful ffmpeg error for opus, got %d %s", rec.Code, rec.Body.String())
	}
}

var _ = http.MethodGet
