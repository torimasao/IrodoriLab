package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"irodori-lab/internal/linebridge"
)

const version = "0.4.2"

//go:embed web/* backend/*.py
var assets embed.FS

type Config struct {
	EngineBackend      string  `json:"engine_backend"`
	Python             string  `json:"python"`
	SourceDir          string  `json:"source_dir"`
	CacheDir           string  `json:"cache_dir"`
	Checkpoint         string  `json:"checkpoint"`
	Preset             string  `json:"preset"`
	Device             string  `json:"device"`
	CodecDevice        string  `json:"codec_device"`
	Graphs             bool    `json:"graphs"`
	AllowDownload      bool    `json:"allow_download"`
	MaxGraphs          int     `json:"max_graphs"`
	GraphBudgetMiB     int     `json:"graph_budget_mib"`
	FreeGuardMiB       int     `json:"free_guard_mib"`
	BucketFrames       int     `json:"bucket_frames"`
	IdleUnloadSeconds  int     `json:"idle_unload_seconds"`
	SpeechCppExe       string  `json:"speech_cpp_exe"`
	SpeechCppModel     string  `json:"speech_cpp_model"`
	SpeechCppDevice    string  `json:"speech_cpp_device"`
	SpeechCppThreads   int     `json:"speech_cpp_threads"`
	FFmpegExe          string  `json:"ffmpeg_exe"`
	APIEnabled         bool    `json:"api_enabled"`
	APIBind            string  `json:"api_bind"`
	APIPort            int     `json:"api_port"`
	APIKey             string  `json:"api_key"`
	APIModelName       string  `json:"api_model_name"`
	APIDefaultFormat   string  `json:"api_default_format"`
	APIAcceptAnyModel  bool    `json:"api_accept_any_model"`
	APIFallbackVoice   bool    `json:"api_fallback_voice"`
	APIChunkingEnabled bool    `json:"api_chunking_enabled"`
	APIChunkMinChars   int     `json:"api_chunk_min_chars"`
	APITimeoutSeconds  int     `json:"api_timeout_seconds"`
	APIKeepAlive       bool    `json:"api_keep_alive"`
	VoiceMode          string  `json:"voice_mode"`
	ActiveVoiceSlot    string  `json:"active_voice_slot"`
	DefaultCaption     string  `json:"default_caption"`
	DurationScale      float64 `json:"duration_scale"`
}

type Request struct {
	Text          string  `json:"text"`
	Caption       string  `json:"caption"`
	Reference     string  `json:"reference"`
	Label         string  `json:"label"`
	Steps         int     `json:"steps"`
	Seed          int     `json:"seed"`
	Repeats       int     `json:"repeats"`
	Seconds       float64 `json:"seconds"`
	DurationScale float64 `json:"duration_scale,omitempty"`
}

type State struct {
	Version       string           `json:"version"`
	Busy          bool             `json:"busy"`
	Phase         string           `json:"phase"`
	Error         string           `json:"error"`
	WorkerAlive   bool             `json:"worker_alive"`
	Demo          bool             `json:"demo"`
	JobStarted    int64            `json:"job_started"`
	LastHeartbeat int64            `json:"last_heartbeat"`
	ProgressAge   float64          `json:"progress_age_s"`
	Step          map[string]any   `json:"step"`
	Engine        map[string]any   `json:"engine"`
	Diagnostic    map[string]any   `json:"diagnostic"`
	Results       []map[string]any `json:"results"`
	Events        []map[string]any        `json:"events"`
	API           APIStatus               `json:"api"`
	Line          *linebridge.QuickStatus `json:"line,omitempty"`
}

type Worker struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	writeMu   sync.Mutex
	done      chan struct{}
	broken    bool // protected by App.mu
	stopping  bool // protected by App.mu
	diagnosis bool
	terminate func()
}

func (w *Worker) send(v any) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return json.NewEncoder(w.stdin).Encode(v)
}

type App struct {
	mu                sync.Mutex
	ops               sync.Mutex
	apiMu             sync.Mutex
	speechMu          sync.Mutex
	cfg               Config
	state             State
	worker            *Worker
	speechSrv         *SpeechServer
	speechCancel      context.CancelFunc
	data, host, token string
	lastSeen          time.Time
	demo              bool
	closing           chan struct{}
	closeOnce         sync.Once
	apiServer         *http.Server
	apiListenAddr     string
	apiServerErr      string
	apiQueueDepth     int
	apiTotalReqs      int
	apiLastSec        float64
	apiLogs           []string
	apiWaiters        map[string]chan apiJobResult
	apiPending        map[string]map[string]any
	jobSem            chan struct{}
	lineSvc           *linebridge.Service
}

func randomID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func exists(p string) bool { s, e := os.Stat(p); return e == nil && !s.IsDir() }
func first(paths ...string) string {
	for _, p := range paths {
		if exists(p) {
			return p
		}
	}
	return ""
}
func defaultConfig(data string) Config {
	local := os.Getenv("LOCALAPPDATA")
	companion := filepath.Join(local, "CODE27Companion", "irodori")
	isolated := filepath.Join(data, "runtime", "Irodori-TTS")
	candidates := []string{
		filepath.Join(isolated, ".venv", "Scripts", "python.exe"),
	}
	for _, pattern := range []string{
		filepath.Join(companion, ".companion-runtime", "env-cuda-*", "Scripts", "python.exe"),
		filepath.Join(companion, ".companion-runtime", "env-cpu-*", "Scripts", "python.exe"),
	} {
		if matches, err := filepath.Glob(pattern); err == nil {
			sort.Strings(matches)
			candidates = append(candidates, matches...)
		}
	}
	candidates = append(candidates,
		filepath.Join(companion, ".venv", "Scripts", "python.exe"),
		filepath.Join(companion, "venv", "Scripts", "python.exe"),
		filepath.Join(companion, "Irodori-TTS", ".venv", "Scripts", "python.exe"),
		filepath.Join(companion, "python", "python.exe"),
	)
	py := first(candidates...)
	if override := os.Getenv("IRODORI_LAB_PYTHON"); override != "" {
		py = override
	}
	if py == "" {
		py, _ = exec.LookPath("python")
	}
	source := ""
	for _, p := range []string{isolated, companion, filepath.Join(companion, "Irodori-TTS"), filepath.Join(companion, "repo"), filepath.Join(companion, "src")} {
		if exists(filepath.Join(p, "irodori_tts", "inference_runtime.py")) {
			source = p
			break
		}
	}
	cache := filepath.Join(data, "hf-cache")
	if p := os.Getenv("HF_HOME"); p != "" {
		cache = p
	} else {
		for _, p := range []string{filepath.Join(companion, "hf-cache"), filepath.Join(companion, "hf_cache"), filepath.Join(companion, "cache", "huggingface"), filepath.Join(companion, "hf")} {
			if s, e := os.Stat(filepath.Join(p, "hub")); e == nil && s.IsDir() {
				cache = p
				break
			}
		}
	}
	return Config{
		EngineBackend: "pytorch",
		Python: py, SourceDir: source, CacheDir: cache, Preset: "mf", Device: "cuda", CodecDevice: "cuda",
		Graphs: true, MaxGraphs: 2, GraphBudgetMiB: 512, FreeGuardMiB: 2048, IdleUnloadSeconds: 180,
		SpeechCppExe: detectDefaultSpeechCppExe(data), SpeechCppModel: "irodori-tts-mf:q4_k",
		SpeechCppDevice: "auto", SpeechCppThreads: 0, FFmpegExe: detectDefaultFFmpegExe(data),
		APIEnabled: true, APIBind: "127.0.0.1", APIPort: 8088, APIModelName: "irodori-tts",
		APIDefaultFormat: "wav", APIAcceptAnyModel: true, APIFallbackVoice: true,
		APIChunkingEnabled: true, APIChunkMinChars: 40, APITimeoutSeconds: 300, APIKeepAlive: true,
		VoiceMode: "custom", ActiveVoiceSlot: "V-01", DurationScale: 0.85,
	}
}
func normalizeConfigDefaults(c *Config) {
	if strings.TrimSpace(c.EngineBackend) == "" {
		c.EngineBackend = "pytorch"
	}
	if strings.TrimSpace(c.SpeechCppModel) == "" {
		c.SpeechCppModel = "irodori-tts-mf:q4_k"
	}
	if strings.TrimSpace(c.SpeechCppDevice) == "" {
		c.SpeechCppDevice = "auto"
	}
	if c.DurationScale == 0 {
		c.DurationScale = 0.85
	}
}
func engineConfigChanged(a, b Config) bool {
	return a.EngineBackend != b.EngineBackend ||
		a.Python != b.Python ||
		a.SourceDir != b.SourceDir ||
		a.CacheDir != b.CacheDir ||
		a.Checkpoint != b.Checkpoint ||
		a.Preset != b.Preset ||
		a.Device != b.Device ||
		a.CodecDevice != b.CodecDevice ||
		a.Graphs != b.Graphs ||
		a.AllowDownload != b.AllowDownload ||
		a.MaxGraphs != b.MaxGraphs ||
		a.GraphBudgetMiB != b.GraphBudgetMiB ||
		a.FreeGuardMiB != b.FreeGuardMiB ||
		a.BucketFrames != b.BucketFrames ||
		a.IdleUnloadSeconds != b.IdleUnloadSeconds ||
		a.SpeechCppExe != b.SpeechCppExe ||
		a.SpeechCppModel != b.SpeechCppModel ||
		a.SpeechCppDevice != b.SpeechCppDevice ||
		a.SpeechCppThreads != b.SpeechCppThreads ||
		a.FFmpegExe != b.FFmpegExe
}
func validateConfig(c Config) error {
	if c.EngineBackend != "pytorch" && c.EngineBackend != "speech_cpp" {
		return errors.New("Invalid engine backend (use pytorch or speech_cpp)")
	}
	if !map[string]bool{"mf": true, "mf_int8": true, "mf_int4": true, "rf_int8": true, "rf_int4": true}[c.Preset] {
		return errors.New("Unknown model preset")
	}
	if c.Device != "cuda" && c.Device != "cpu" {
		return errors.New("Invalid inference device")
	}
	if c.CodecDevice != "cuda" && c.CodecDevice != "cpu" {
		return errors.New("Invalid codec device")
	}
	if c.Device == "cpu" && c.Preset != "mf" {
		return errors.New("Quantized presets require CUDA in this trial")
	}
	if c.MaxGraphs < 1 || c.MaxGraphs > 8 || c.GraphBudgetMiB < 64 || c.GraphBudgetMiB > 4096 || c.FreeGuardMiB < 256 || c.FreeGuardMiB > 8192 || c.IdleUnloadSeconds < 30 || c.IdleUnloadSeconds > 3600 {
		return errors.New("Invalid graph/memory/idle limits")
	}
	if c.BucketFrames != 0 && c.BucketFrames != 4 && c.BucketFrames != 8 && c.BucketFrames != 16 {
		return errors.New("Invalid bucket size")
	}
	for _, p := range []string{c.Python, c.SourceDir, c.CacheDir, c.Checkpoint, c.SpeechCppExe, c.FFmpegExe} {
		if len(p) > 8192 || strings.ContainsRune(p, 0) {
			return errors.New("Invalid path")
		}
	}
	if c.Checkpoint != "" && !strings.EqualFold(filepath.Ext(c.Checkpoint), ".safetensors") {
		return errors.New("Local model must be .safetensors")
	}
	if !allowedSpeechModels[c.SpeechCppModel] && !strings.EqualFold(filepath.Ext(c.SpeechCppModel), ".gguf") {
		return errors.New("Invalid speech.cpp model (choose a supported Irodori-TTS model or a .gguf file)")
	}
	if !speechDeviceNameRE.MatchString(c.SpeechCppDevice) {
		return errors.New("Invalid speech.cpp device name")
	}
	if c.SpeechCppThreads < 0 || c.SpeechCppThreads > 64 {
		return errors.New("speech.cpp threads must be 0 (auto) to 64")
	}
	if c.APIBind != "127.0.0.1" && c.APIBind != "0.0.0.0" {
		return errors.New("API bind address must be 127.0.0.1 or 0.0.0.0")
	}
	if c.APIPort < 1024 || c.APIPort > 65535 {
		return errors.New("API port must be between 1024 and 65535")
	}
	if len(c.APIKey) > 256 || strings.ContainsAny(c.APIKey, "\r\n\x00") {
		return errors.New("Invalid API key")
	}
	if strings.TrimSpace(c.APIModelName) == "" || len(c.APIModelName) > 128 || strings.ContainsAny(c.APIModelName, "\r\n\x00") {
		return errors.New("Invalid API model name")
	}
	if !map[string]bool{"wav": true, "mp3": true, "opus": true, "flac": true, "pcm": true}[c.APIDefaultFormat] {
		return errors.New("Invalid API default format")
	}
	if c.APIChunkMinChars < 10 || c.APIChunkMinChars > 500 {
		return errors.New("API chunk minimum characters must be 10-500")
	}
	if c.APITimeoutSeconds < 30 || c.APITimeoutSeconds > 600 {
		return errors.New("API timeout must be 30-600 seconds")
	}
	if c.VoiceMode != "custom" && c.VoiceMode != "design" {
		return errors.New("Invalid voice mode")
	}
	if c.ActiveVoiceSlot != "" && !validSlotID(c.ActiveVoiceSlot) {
		return errors.New("Invalid active voice slot")
	}
	if len([]rune(c.DefaultCaption)) > 500 || strings.ContainsRune(c.DefaultCaption, 0) {
		return errors.New("Default caption must be 500 characters or fewer")
	}
	if math.IsNaN(c.DurationScale) || math.IsInf(c.DurationScale, 0) || c.DurationScale < 0.5 || c.DurationScale > 1.5 {
		return errors.New("Duration scale must be between 0.5 and 1.5")
	}
	return nil
}
func validateRequest(r Request) error {
	if strings.TrimSpace(r.Text) == "" || len([]rune(r.Text)) > 1200 || len([]rune(r.Caption)) > 500 || len(r.Reference) > 8192 || len([]rune(r.Label)) > 80 {
		return errors.New("Invalid or oversized text, caption, reference, or label")
	}
	if r.Steps < 0 || r.Steps > 80 || r.Seed < 0 || int64(r.Seed) > 2147483647 || r.Repeats < 1 || r.Repeats > 5 {
		return errors.New("Invalid steps, seed, or repeat count")
	}
	if r.Seconds < 0 || r.Seconds > 30 || (r.Seconds > 0 && r.Seconds < 0.5) {
		return errors.New("Duration must be automatic (0) or 0.5-30 seconds")
	}
	if math.IsNaN(r.DurationScale) || math.IsInf(r.DurationScale, 0) || r.DurationScale < 0 || r.DurationScale > 1.5 || (r.DurationScale > 0 && r.DurationScale < 0.5) {
		return errors.New("Duration scale must be 0 (default) or between 0.5 and 1.5")
	}
	return nil
}
func atomicJSON(path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	tmp := path + ".tmp"
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	// os.Rename replaces an existing file on supported Go Windows versions.
	if e = os.Rename(tmp, path); e != nil {
		_ = os.Remove(tmp)
		return e
	}
	return nil
}
func (a *App) shutdown() { a.closeOnce.Do(func() { close(a.closing) }) }
func (a *App) stopWorker(force bool) {
	a.stopSpeechServer()
	a.mu.Lock()
	w := a.worker
	if w != nil {
		w.stopping = true
		a.state.Phase = "stopping"
	}
	a.mu.Unlock()
	if w == nil {
		return
	}
	if !force {
		_ = w.send(map[string]any{"action": "shutdown"})
	}
	if force {
		if w.terminate != nil {
			w.terminate()
		}
		_ = w.cmd.Process.Kill()
	}
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		if w.terminate != nil {
			w.terminate()
		}
		_ = w.cmd.Process.Kill()
		<-w.done
	}
}
func (a *App) spawn(diagnose bool) (*Worker, error) {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	if !exists(cfg.Python) {
		return nil, errors.New("Select the existing Irodori Python executable first")
	}
	if err := atomicJSON(filepath.Join(a.data, "worker-config.json"), cfg); err != nil {
		return nil, err
	}
	args := []string{"-u", filepath.Join(a.data, "backend", "worker.py"), "--config", filepath.Join(a.data, "worker-config.json"), "--output-dir", filepath.Join(a.data, "outputs")}
	if diagnose {
		args = append(args, "--diagnose")
	}
	if a.demo {
		args = append(args, "--demo")
	}
	cmd := exec.Command(cfg.Python, args...)
	cmd.Dir = a.data
	cmd.Env = append(os.Environ(), "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8", "PYTHONDONTWRITEBYTECODE=1")
	platformProcess(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(a.data, "engine.log")
	if st, e := os.Stat(logPath); e == nil && st.Size() > 2*1024*1024 {
		_ = os.Remove(logPath + ".1")
		_ = os.Rename(logPath, logPath+".1")
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	cmd.Stderr = &cappedWriter{w: lf, remaining: 4 * 1024 * 1024}
	if err = cmd.Start(); err != nil {
		lf.Close()
		return nil, err
	}
	terminate, attachErr := platformAfterStart(cmd)
	if attachErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = lf.Close()
		return nil, attachErr
	}
	w := &Worker{cmd: cmd, stdin: stdin, done: make(chan struct{}), diagnosis: diagnose, terminate: terminate}
	a.mu.Lock()
	a.worker = w
	a.state.WorkerAlive = true
	a.state.LastHeartbeat = time.Now().UnixMilli()
	a.mu.Unlock()
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			var e map[string]any
			if json.Unmarshal(scanner.Bytes(), &e) == nil {
				a.handleEvent(w, e)
			}
		}
		scanErr := scanner.Err()
		waitErr := cmd.Wait()
		w.terminate()
		_ = lf.Close()
		_ = stdin.Close()
		a.mu.Lock()
		if a.worker == w {
			wasBusy := a.state.Busy
			a.worker = nil
			a.state.WorkerAlive = false
			a.state.Busy = false
			if a.state.Error == "" {
				if w.stopping {
					a.state.Phase = "stopped"
				} else if w.diagnosis {
					a.state.Phase = "diagnosed"
				} else if wasBusy {
					a.state.Phase = "error"
					a.state.Error = "Engine exited before finishing. Check engine.log."
				} else {
					a.state.Phase = "unloaded"
				}
				if waitErr != nil && !w.stopping {
					a.state.Phase = "error"
					a.state.Error = waitErr.Error() + "; see engine.log"
				}
				if scanErr != nil {
					a.state.Phase = "error"
					a.state.Error = "Worker protocol read failed: " + scanErr.Error()
				}
			}
			exitMsg := a.state.Error
			if exitMsg == "" {
				exitMsg = "Engine exited before finishing. Check engine.log."
			}
			for id, ch := range a.apiWaiters {
				select {
				case ch <- apiJobResult{Err: exitMsg}:
				default:
				}
				delete(a.apiWaiters, id)
				delete(a.apiPending, id)
			}
		}
		a.mu.Unlock()
		close(w.done)
	}()
	return w, nil
}

type cappedWriter struct {
	w         io.Writer
	remaining int
}

func (w *cappedWriter) Write(b []byte) (int, error) {
	n := len(b)
	if w.remaining <= 0 {
		return n, nil
	}
	part := b
	if len(part) > w.remaining {
		part = part[:w.remaining]
	}
	_, e := w.w.Write(part)
	w.remaining -= len(part)
	return n, e
}
func (a *App) handleEvent(w *Worker, e map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.worker != w {
		return
	}
	a.state.LastHeartbeat = time.Now().UnixMilli()
	event, _ := e["event"].(string)
	switch event {
	case "heartbeat":
		if n, ok := e["progress_age_s"].(float64); ok {
			a.state.ProgressAge = n
		}
	case "phase":
		if a.state.Error == "" && a.state.Phase != "cancelling" {
			p, _ := e["phase"].(string)
			if p != "idle" {
				a.state.Phase = p
			}
		}
		a.state.ProgressAge = 0
	case "step":
		a.state.Step = e
		a.state.ProgressAge = 0
		if a.state.Phase != "cancelling" {
			if p, ok := e["phase"].(string); ok {
				a.state.Phase = p
			}
		}
	case "engine_loaded":
		a.state.Engine = e
	case "diagnostic":
		a.state.Diagnostic, _ = e["diagnostic"].(map[string]any)
	case "result":
		if r, ok := e["result"].(map[string]any); ok {
			a.state.Results = append([]map[string]any{r}, a.state.Results...)
			if len(a.state.Results) > 50 {
				a.state.Results = a.state.Results[:50]
			}
		}
	case "api_result":
		if jobID, _ := e["job_id"].(string); jobID != "" {
			if payload, ok := e["api_result"].(map[string]any); ok {
				if a.apiPending == nil {
					a.apiPending = map[string]map[string]any{}
				}
				a.apiPending[jobID] = payload
			}
		}
	case "finished":
		a.state.Busy = false
		a.state.Phase = "ready"
		if jobID, _ := e["job_id"].(string); jobID != "" {
			if ch, ok := a.apiWaiters[jobID]; ok {
				payload := a.apiPending[jobID]
				delete(a.apiWaiters, jobID)
				delete(a.apiPending, jobID)
				select {
				case ch <- apiJobResult{Payload: payload}:
				default:
				}
			}
		}
	case "cancelled":
		a.state.Busy = false
		a.state.Phase = "cancelled"
		if jobID, _ := e["job_id"].(string); jobID != "" {
			if ch, ok := a.apiWaiters[jobID]; ok {
				delete(a.apiWaiters, jobID)
				delete(a.apiPending, jobID)
				select {
				case ch <- apiJobResult{Cancelled: true}:
				default:
				}
			}
		}
	case "error":
		a.state.Error, _ = e["message"].(string)
		a.state.Busy = false
		a.state.Phase = "error"
		w.broken = true
		if jobID, _ := e["job_id"].(string); jobID != "" {
			if ch, ok := a.apiWaiters[jobID]; ok {
				delete(a.apiWaiters, jobID)
				delete(a.apiPending, jobID)
				select {
				case ch <- apiJobResult{Err: a.state.Error}:
				default:
				}
			}
		}
	}
	if event != "heartbeat" && event != "step" {
		e["at"] = time.Now().Format("15:04:05")
		a.state.Events = append(a.state.Events, e)
		if len(a.state.Events) > 60 {
			a.state.Events = a.state.Events[len(a.state.Events)-60:]
		}
	}
}
func (a *App) fail(err error) {
	a.mu.Lock()
	a.state.Busy = false
	a.state.Phase = "error"
	a.state.Error = err.Error()
	a.mu.Unlock()
}
func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		jsonReply(w, 415, map[string]any{"error": "application/json required"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128*1024)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		jsonReply(w, 400, map[string]any{"error": err.Error()})
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		jsonReply(w, 400, map[string]any{"error": "Unexpected trailing data"})
		return false
	}
	return true
}

var artifactName = regexp.MustCompile(`^[a-f0-9]{32}\.(wav|json)$`)

func (a *App) handler() http.Handler {
	static, _ := fs.Sub(assets, "web")
	files := http.FileServer(http.FS(static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; media-src blob: 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Host != a.host {
			http.Error(w, "Invalid Host", 403)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+a.host {
			http.Error(w, "Invalid Origin", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != "GET" {
				http.Error(w, "Method not allowed", 405)
				return
			}
			files.ServeHTTP(w, r)
			return
		}
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(auth), []byte(a.token)) != 1 {
			http.Error(w, "Unauthorized", 401)
			return
		}
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/api/state":
				apiSt := a.snapshotAPIStatus()
				var lineQs *linebridge.QuickStatus
				if svc := a.getLineService(); svc != nil {
					qs := svc.QuickStatus()
					lineQs = &qs
				}
				a.mu.Lock()
				a.lastSeen = time.Now()
				st := a.state
				st.API = apiSt
				st.Line = lineQs
				jsonReply(w, 200, st)
				a.mu.Unlock()
				return
			case "/api/config":
				a.mu.Lock()
				jsonReply(w, 200, map[string]any{"config": a.cfg, "data_dir": a.data, "lan_ips": detectLANIPs()})
				a.mu.Unlock()
				return
			case "/api/voices":
				a.mu.Lock()
				cfg := a.cfg
				a.mu.Unlock()
				jsonReply(w, 200, map[string]any{
					"slots":             a.listVoiceSlots(cfg.ActiveVoiceSlot, cfg.VoiceMode),
					"active_voice_slot": cfg.ActiveVoiceSlot,
					"voice_mode":        cfg.VoiceMode,
					"default_caption":   cfg.DefaultCaption,
					"duration_scale":    cfg.DurationScale,
					"voices_dir":        a.voicesDir(),
					"lan_ips":           detectLANIPs(),
				})
				return
			default:
				if strings.HasPrefix(r.URL.Path, "/api/voices/audio/") {
					slotID := strings.TrimPrefix(r.URL.Path, "/api/voices/audio/")
					full, filename, err := a.slotAudioPath(slotID)
					if err != nil {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", audioMimeForExt(filepath.Ext(filename)))
					http.ServeFile(w, r, full)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/api/artifact/") {
					name := strings.TrimPrefix(r.URL.Path, "/api/artifact/")
					if !artifactName.MatchString(name) {
						http.NotFound(w, r)
						return
					}
					if strings.HasSuffix(name, ".wav") {
						w.Header().Set("Content-Type", "audio/wav")
					} else {
						w.Header().Set("Content-Type", "application/json")
					}
					http.ServeFile(w, r, filepath.Join(a.data, "outputs", name))
					return
				}
				if strings.HasPrefix(r.URL.Path, "/api/line/") {
					a.handleLineGET(w, r)
					return
				}
			}
			http.NotFound(w, r)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", 405)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/line/") {
			a.handleLinePOST(w, r)
			return
		}
		if r.URL.Path == "/api/voices/upload" {
			r.Body = http.MaxBytesReader(w, r.Body, maxVoiceUploadBytes+1024*1024)
			if err := r.ParseMultipartForm(maxVoiceUploadBytes); err != nil {
				jsonReply(w, 400, map[string]any{"error": "Failed to parse upload: " + err.Error()})
				return
			}
			slotID := strings.TrimSpace(r.FormValue("slot"))
			name := strings.TrimSpace(r.FormValue("name"))
			file, header, err := r.FormFile("file")
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": "Audio file is required"})
				return
			}
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, maxVoiceUploadBytes+1))
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			slot, err := a.registerVoiceBytes(slotID, header.Filename, data, name)
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			a.markSpeechVoicesDirty()
			jsonReply(w, 200, map[string]any{"ok": true, "slot": slot})
			return
		}
		if r.URL.Path == "/api/api-test" {
			var body struct {
				Text string `json:"text"`
			}
			if !decode(w, r, &body) {
				return
			}
			text := strings.TrimSpace(body.Text)
			if text == "" {
				text = "こんにちは。OpenAI互換APIの接続テストです。"
			}
			a.mu.Lock()
			cfg := a.cfg
			a.mu.Unlock()
			resolved, err := a.resolveVoiceForAPI("", cfg)
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			audioBytes, meta, statusCode, errMsg := a.runQueuedAPISpeech(r.Context(), map[string]any{
				"text":             text,
				"caption":          cfg.DefaultCaption,
				"reference":        resolved.Reference,
				"voice_id":         resolved.VoiceID,
				"speed":            1.0,
				"duration_scale":   cfg.DurationScale,
				"response_format":  cfg.APIDefaultFormat,
				"steps":            0,
				"seed":             42,
				"seconds":          0.0,
				"chunking_enabled": cfg.APIChunkingEnabled,
				"chunk_min_chars":  cfg.APIChunkMinChars,
			}, time.Duration(cfg.APITimeoutSeconds)*time.Second)
			if errMsg != "" {
				jsonReply(w, statusCode, map[string]any{"error": errMsg})
				return
			}
			synthSec, _ := meta["synthesis_seconds"].(float64)
			a.mu.Lock()
			a.apiTotalReqs++
			a.apiLastSec = synthSec
			a.mu.Unlock()
			a.appendAPILog(fmt.Sprintf("API test OK voice=%s fmt=%s bytes=%d %.2fs", resolved.VoiceID, cfg.APIDefaultFormat, len(audioBytes), synthSec))
			jsonReply(w, 200, map[string]any{
				"ok":                true,
				"voice":             resolved.VoiceID,
				"format":            cfg.APIDefaultFormat,
				"bytes":             len(audioBytes),
				"synthesis_seconds": synthSec,
				"meta":              meta,
			})
			return
		}
		a.ops.Lock()
		defer a.ops.Unlock()
		switch r.URL.Path {
		case "/api/config":
			var c Config
			if !decode(w, r, &c) {
				return
			}
			normalizeConfigDefaults(&c)
			if err := validateConfig(c); err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			if c.APIEnabled {
				if svc := a.getLineService(); svc != nil {
					lcfg := svc.Store.Config()
					if lcfg.WebhookEnabled && lcfg.WebhookPort == c.APIPort {
						jsonReply(w, 400, map[string]any{"error": fmt.Sprintf("API ポート (%d) が LINE Webhook ポートと重複しています", c.APIPort)})
						return
					}
				}
			}
			a.mu.Lock()
			busy := a.state.Busy
			old := a.cfg
			a.mu.Unlock()
			if busy {
				jsonReply(w, 409, map[string]any{"error": "Engine is busy; cancel first"})
				return
			}
			if engineConfigChanged(old, c) {
				a.stopWorker(false)
			}
			if err := atomicJSON(filepath.Join(a.data, "config.json"), c); err != nil {
				jsonReply(w, 500, map[string]any{"error": err.Error()})
				return
			}
			a.mu.Lock()
			a.cfg = c
			a.mu.Unlock()
			if a.apiServer != nil || c.APIEnabled != old.APIEnabled || c.APIBind != old.APIBind || c.APIPort != old.APIPort || c.APITimeoutSeconds != old.APITimeoutSeconds {
				a.syncAPIServer()
			}
			jsonReply(w, 200, map[string]any{"ok": true, "api": a.snapshotAPIStatus()})
		case "/api/voices/select":
			var body struct {
				Slot           string   `json:"slot"`
				VoiceMode      string   `json:"voice_mode"`
				DefaultCaption string   `json:"default_caption"`
				DurationScale  *float64 `json:"duration_scale"`
			}
			if !decode(w, r, &body) {
				return
			}
			if body.VoiceMode != "custom" && body.VoiceMode != "design" {
				jsonReply(w, 400, map[string]any{"error": "voice_mode must be 'custom' or 'design'"})
				return
			}
			if body.Slot != "" && !validSlotID(body.Slot) {
				jsonReply(w, 400, map[string]any{"error": "Invalid voice slot ID"})
				return
			}
			if body.VoiceMode == "custom" && body.Slot != "" {
				if _, _, err := a.slotAudioPath(body.Slot); err != nil {
					jsonReply(w, 400, map[string]any{"error": "Selected voice slot is empty; register audio first"})
					return
				}
			}
			if len([]rune(body.DefaultCaption)) > 500 {
				jsonReply(w, 400, map[string]any{"error": "Caption must be 500 characters or fewer"})
				return
			}
			if body.DurationScale != nil {
				ds := *body.DurationScale
				if math.IsNaN(ds) || math.IsInf(ds, 0) || ds < 0.5 || ds > 1.5 {
					jsonReply(w, 400, map[string]any{"error": "duration_scale must be between 0.5 and 1.5"})
					return
				}
			}
			a.mu.Lock()
			c := a.cfg
			c.VoiceMode = body.VoiceMode
			if body.Slot != "" {
				c.ActiveVoiceSlot = body.Slot
			}
			c.DefaultCaption = strings.TrimSpace(body.DefaultCaption)
			if body.DurationScale != nil {
				c.DurationScale = *body.DurationScale
			}
			a.cfg = c
			a.mu.Unlock()
			if err := atomicJSON(filepath.Join(a.data, "config.json"), c); err != nil {
				jsonReply(w, 500, map[string]any{"error": err.Error()})
				return
			}
			jsonReply(w, 200, map[string]any{"ok": true, "active_voice_slot": c.ActiveVoiceSlot, "voice_mode": c.VoiceMode, "duration_scale": c.DurationScale})
		case "/api/voices/rename":
			var body struct {
				Slot string `json:"slot"`
				Name string `json:"name"`
			}
			if !decode(w, r, &body) {
				return
			}
			if err := a.renameVoiceSlot(body.Slot, body.Name); err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			jsonReply(w, 200, map[string]any{"ok": true})
		case "/api/voices/register":
			var body struct {
				Slot       string `json:"slot"`
				SourcePath string `json:"source_path"`
				Name       string `json:"name"`
			}
			if !decode(w, r, &body) {
				return
			}
			slot, err := a.registerVoicePath(body.Slot, body.SourcePath, body.Name)
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			a.markSpeechVoicesDirty()
			jsonReply(w, 200, map[string]any{"ok": true, "slot": slot})
		case "/api/voices/delete":
			var body struct {
				Slot string `json:"slot"`
			}
			if !decode(w, r, &body) {
				return
			}
			if err := a.deleteVoiceSlot(body.Slot); err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			a.markSpeechVoicesDirty()
			jsonReply(w, 200, map[string]any{"ok": true})
		case "/api/voices/audition":
			var body struct {
				Slot          string   `json:"slot"`
				VoiceMode     string   `json:"voice_mode"`
				Text          string   `json:"text"`
				Caption       string   `json:"caption"`
				DurationScale *float64 `json:"duration_scale"`
			}
			if !decode(w, r, &body) {
				return
			}
			a.mu.Lock()
			busy := a.state.Busy
			defaultScale := a.cfg.DurationScale
			a.mu.Unlock()
			if busy {
				jsonReply(w, 409, map[string]any{"error": "Only one job can run at a time"})
				return
			}
			scale := defaultScale
			if scale == 0 {
				scale = 0.85
			}
			if body.DurationScale != nil {
				scale = *body.DurationScale
			}
			refPath := ""
			label := "Voice Design 試聴"
			if body.VoiceMode != "design" {
				if !validSlotID(body.Slot) {
					jsonReply(w, 400, map[string]any{"error": "Select a voice slot (V-01..V-10)"})
					return
				}
				full, _, err := a.slotAudioPath(body.Slot)
				if err != nil {
					jsonReply(w, 400, map[string]any{"error": "This voice slot is empty; register audio first"})
					return
				}
				refPath = full
				label = body.Slot + " 試聴"
			}
			req := Request{
				Text:          strings.TrimSpace(body.Text),
				Caption:       strings.TrimSpace(body.Caption),
				Reference:     refPath,
				Label:         label,
				Steps:         0,
				Seed:          42,
				Repeats:       1,
				Seconds:       0,
				DurationScale: scale,
			}
			if err := validateRequest(req); err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			a.mu.Lock()
			useSpeechCpp := !a.demo && a.cfg.EngineBackend == "speech_cpp"
			current := a.worker
			broken := current != nil && current.broken
			a.mu.Unlock()
			if useSpeechCpp {
				voiceID := "none"
				if body.VoiceMode != "design" {
					voiceID = body.Slot
				}
				a.mu.Lock()
				a.state.Busy = true
				a.state.Error = ""
				a.state.Phase = "starting"
				a.state.Step = nil
				a.state.JobStarted = time.Now().UnixMilli()
				a.state.ProgressAge = 0
				a.mu.Unlock()
				a.startSpeechCppUIJob(req, voiceID)
				jsonReply(w, 202, map[string]any{"ok": true})
				return
			}
			if broken {
				a.stopWorker(false)
				current = nil
			}
			a.mu.Lock()
			a.state.Busy = true
			a.state.Error = ""
			a.state.Phase = "starting"
			a.state.Step = nil
			a.state.JobStarted = time.Now().UnixMilli()
			a.state.ProgressAge = 0
			a.mu.Unlock()
			var err error
			if current == nil {
				current, err = a.spawn(false)
			}
			if err != nil {
				a.fail(err)
				jsonReply(w, 500, map[string]any{"error": err.Error()})
				return
			}
			err = current.send(map[string]any{"action": "synthesize", "job_id": randomID(), "request": req})
			if err != nil {
				a.fail(err)
				a.stopWorker(true)
				jsonReply(w, 500, map[string]any{"error": err.Error()})
				return
			}
			jsonReply(w, 202, map[string]any{"ok": true})
		case "/api/diagnose", "/api/generate":
			a.mu.Lock()
			busy := a.state.Busy
			a.mu.Unlock()
			if busy {
				jsonReply(w, 409, map[string]any{"error": "Only one job can run at a time"})
				return
			}
			var req Request
			diagnosis := r.URL.Path == "/api/diagnose"
			if diagnosis {
				var empty struct{}
				if !decode(w, r, &empty) {
					return
				}
			} else {
				if !decode(w, r, &req) {
					return
				}
				if err := validateRequest(req); err != nil {
					jsonReply(w, 400, map[string]any{"error": err.Error()})
					return
				}
			}
			a.mu.Lock()
			useSpeechCpp := !a.demo && a.cfg.EngineBackend == "speech_cpp"
			activeSlot := a.cfg.ActiveVoiceSlot
			voiceMode := a.cfg.VoiceMode
			current := a.worker
			broken := current != nil && current.broken
			a.mu.Unlock()
			if useSpeechCpp {
				if diagnosis {
					a.runSpeechCppDiagnose()
					jsonReply(w, 202, map[string]any{"ok": true})
					return
				}
				voiceID := "none"
				if voiceMode != "design" && validSlotID(activeSlot) {
					voiceID = activeSlot
				}
				a.mu.Lock()
				a.state.Busy = true
				a.state.Error = ""
				a.state.Phase = "starting"
				a.state.Step = nil
				a.state.JobStarted = time.Now().UnixMilli()
				a.state.ProgressAge = 0
				a.mu.Unlock()
				a.startSpeechCppUIJob(req, voiceID)
				jsonReply(w, 202, map[string]any{"ok": true})
				return
			}
			if diagnosis || broken {
				a.stopWorker(false)
				current = nil
			}
			a.mu.Lock()
			a.state.Busy = true
			a.state.Error = ""
			a.state.Phase = "starting"
			a.state.Step = nil
			a.state.JobStarted = time.Now().UnixMilli()
			a.state.ProgressAge = 0
			a.mu.Unlock()
			var err error
			if current == nil {
				current, err = a.spawn(diagnosis)
			}
			if err != nil {
				a.fail(err)
				jsonReply(w, 500, map[string]any{"error": err.Error()})
				return
			}
			if !diagnosis {
				err = current.send(map[string]any{"action": "synthesize", "job_id": randomID(), "request": req})
				if err != nil {
					a.fail(err)
					a.stopWorker(true)
					jsonReply(w, 500, map[string]any{"error": err.Error()})
					return
				}
			}
			jsonReply(w, 202, map[string]any{"ok": true})
		case "/api/cancel":
			var empty struct{}
			if !decode(w, r, &empty) {
				return
			}
			a.mu.Lock()
			current := a.worker
			cancelSpeech := a.speechCancel
			busy := a.state.Busy
			if (current != nil || cancelSpeech != nil) && busy {
				a.state.Phase = "cancelling"
			}
			a.mu.Unlock()
			if current != nil && busy {
				_ = current.send(map[string]any{"action": "cancel"})
			}
			if cancelSpeech != nil && busy {
				cancelSpeech()
			}
			jsonReply(w, 200, map[string]any{"ok": true})
		case "/api/speech/devices":
			var body struct {
				SpeechCppExe string `json:"speech_cpp_exe"`
			}
			if !decode(w, r, &body) {
				return
			}
			exe := strings.TrimSpace(body.SpeechCppExe)
			if exe == "" {
				a.mu.Lock()
				exe = a.cfg.SpeechCppExe
				a.mu.Unlock()
			}
			devs, _, err := listSpeechCppDevices(r.Context(), exe)
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			jsonReply(w, 200, map[string]any{"devices": devs})
		case "/api/speech/pull":
			var empty struct{}
			if !decode(w, r, &empty) {
				return
			}
			if err := a.runSpeechCppPull(); err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			jsonReply(w, 202, map[string]any{"ok": true})
		case "/api/stop":
			var empty struct{}
			if !decode(w, r, &empty) {
				return
			}
			a.stopWorker(true)
			jsonReply(w, 200, map[string]any{"ok": true})
		case "/api/exit":
			var empty struct{}
			if !decode(w, r, &empty) {
				return
			}
			jsonReply(w, 200, map[string]any{"ok": true})
			a.shutdown()
		case "/api/browse":
			var b struct {
				Kind string `json:"kind"`
			}
			if !decode(w, r, &b) {
				return
			}
			if !map[string]bool{"python": true, "source": true, "cache": true, "checkpoint": true, "reference": true, "speech_cpp": true, "ffmpeg": true}[b.Kind] {
				jsonReply(w, 400, map[string]any{"error": "Invalid picker"})
				return
			}
			path, err := chooseFile(b.Kind)
			if err != nil {
				jsonReply(w, 400, map[string]any{"error": err.Error()})
				return
			}
			if path != "" && b.Kind == "source" {
				path = normalizeSourceDir(path)
			}
			jsonReply(w, 200, map[string]any{"path": path})
		default:
			http.NotFound(w, r)
		}
	})
}
func normalizeSourceDir(path string) string {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return ""
	}
	if exists(filepath.Join(clean, "irodori_tts", "inference_runtime.py")) {
		return clean
	}
	if exists(filepath.Join(clean, "src", "irodori_tts", "inference_runtime.py")) {
		return filepath.Join(clean, "src")
	}
	parent := filepath.Dir(clean)
	if exists(filepath.Join(parent, "irodori_tts", "inference_runtime.py")) {
		return parent
	}
	return clean
}
func extractBackend(data string) error {
	if e := os.MkdirAll(filepath.Join(data, "backend"), 0700); e != nil {
		return e
	}
	entries, e := assets.ReadDir("backend")
	if e != nil {
		return e
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".py") {
			continue
		}
		b, e := assets.ReadFile("backend/" + entry.Name())
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(data, "backend", entry.Name()), b, 0600); e != nil {
			return e
		}
	}
	return os.MkdirAll(filepath.Join(data, "outputs"), 0700)
}
func history(data string) []map[string]any {
	paths, _ := filepath.Glob(filepath.Join(data, "outputs", "*.json"))
	sort.Slice(paths, func(i, j int) bool {
		si, ei := os.Stat(paths[i])
		sj, ej := os.Stat(paths[j])
		return ei == nil && ej == nil && si.ModTime().After(sj.ModTime())
	})
	rows := []map[string]any{}
	for _, p := range paths {
		if len(rows) >= 50 {
			break
		}
		if !artifactName.MatchString(filepath.Base(p)) {
			continue
		}
		b, e := os.ReadFile(p)
		if e != nil || len(b) > 256*1024 {
			continue
		}
		var r map[string]any
		if json.Unmarshal(b, &r) == nil {
			rows = append(rows, r)
		}
	}
	return rows
}
func trayInstanceKey(dataDir string) string {
	clean := strings.ToLower(filepath.Clean(dataDir))
	sum := sha256.Sum256([]byte(clean))
	return "IrodoriLabInstance-" + hex.EncodeToString(sum[:8])
}

func run() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dataArg := flag.String("data-dir", filepath.Join(filepath.Dir(exe), "data"), "Private application data directory")
	noBrowser := flag.Bool("no-browser", false, "Do not open browser")
	noTray := flag.Bool("no-tray", false, "Do not show system tray icon")
	demo := flag.Bool("demo", false, "UI test tone only; does NOT run TTS")
	noIdleExit := flag.Bool("no-idle-exit", false, "Keep server running when browser disconnects")
	flag.Parse()
	data, err := filepath.Abs(*dataArg)
	if err != nil {
		return err
	}
	instanceKey := trayInstanceKey(data)
	if !*noTray && !*noBrowser {
		if activateExistingTrayInstance(instanceKey) {
			return nil
		}
	}
	if err = extractBackend(data); err != nil {
		return err
	}
	cfg := defaultConfig(data)
	configErr := ""
	if b, e := os.ReadFile(filepath.Join(data, "config.json")); e == nil {
		if e = json.Unmarshal(b, &cfg); e != nil {
			configErr = "Invalid config.json: " + e.Error()
			cfg = defaultConfig(data)
		} else {
			normalizeConfigDefaults(&cfg)
		}
	}
	if err = validateConfig(cfg); err != nil {
		configErr = err.Error()
		cfg = defaultConfig(data)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	app := &App{
		cfg:        cfg,
		state:      State{Version: version, Phase: "idle", Error: configErr, Demo: *demo, Results: history(data), Events: []map[string]any{}},
		data:       data,
		host:       listener.Addr().String(),
		token:      randomID(),
		lastSeen:   time.Now(),
		demo:       *demo,
		closing:    make(chan struct{}),
		apiWaiters: map[string]chan apiJobResult{},
		apiPending: map[string]map[string]any{},
		jobSem:     make(chan struct{}, 1),
	}
	app.syncAPIServer()
	app.initLineService()
	server := &http.Server{Handler: app.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 330 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	url := "http://" + app.host + "/#" + app.token
	fmt.Println("Irodori Lab " + version)
	fmt.Println(url)
	if st := app.snapshotAPIStatus(); st.Running {
		fmt.Println("OpenAI API: http://" + st.ListenAddr + "/v1")
	}
	stopTray := func() {}
	trayActive := false
	if !*noTray {
		stopTray, trayActive = startTray(
			instanceKey,
			"Irodori Lab "+version+" — クリックで管理画面を開く",
			func() { _ = openURL(url) },
			func() {
				app.ops.Lock()
				app.stopWorker(true)
				app.ops.Unlock()
			},
			func() { app.shutdown() },
		)
	}
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Println(err)
			app.shutdown()
		}
	}()
	if !*noBrowser {
		if err = openURL(url); err != nil {
			showError("Open this local URL in your browser:\n" + url)
		}
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	go func() {
		select {
		case <-interrupts:
			app.shutdown()
		case <-app.closing:
		}
	}()
	if !*noIdleExit {
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-app.closing:
					return
				case <-ticker.C:
					app.mu.Lock()
					idle := time.Since(app.lastSeen)
					keepAlive := trayActive || (app.cfg.APIEnabled && app.cfg.APIKeepAlive && app.apiServer != nil) || (app.lineSvc != nil && app.lineSvc.KeepAliveNeeded())
					app.mu.Unlock()
					if !keepAlive && idle > 120*time.Second {
						app.shutdown()
						return
					}
				}
			}
		}()
	}
	<-app.closing
	stopTray()
	if svc := app.getLineService(); svc != nil {
		svc.Close()
	}
	app.stopAPIServer()
	app.ops.Lock()
	app.stopWorker(true)
	app.ops.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}
func main() {
	if err := run(); err != nil {
		showError(err.Error())
		os.Exit(1)
	}
}
