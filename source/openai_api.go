package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type APIStatus struct {
	Running       bool     `json:"running"`
	ListenAddr    string   `json:"listen_addr"`
	Error         string   `json:"error"`
	QueueDepth    int      `json:"queue_depth"`
	TotalRequests int      `json:"total_requests"`
	LastSeconds   float64  `json:"last_seconds"`
	Logs          []string `json:"logs"`
}

type apiJobResult struct {
	Payload   map[string]any
	Err       string
	Cancelled bool
}

type openAISpeechRequest struct {
	Model          string         `json:"model"`
	Input          string         `json:"input"`
	Voice          any            `json:"voice"`
	ResponseFormat string         `json:"response_format"`
	Speed          *float64       `json:"speed"`
	Instructions   string         `json:"instructions"`
	Irodori        map[string]any `json:"irodori"`
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, message string) {
	jsonReply(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"param":   nil,
			"code":    nil,
		},
	})
}

func extractVoiceString(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if id, ok := v["id"].(string); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

func (a *App) appendAPILog(line string) {
	stamp := time.Now().Format("15:04:05")
	entry := fmt.Sprintf("[%s] %s", stamp, line)
	a.mu.Lock()
	a.apiLogs = append(a.apiLogs, entry)
	if len(a.apiLogs) > 40 {
		a.apiLogs = a.apiLogs[len(a.apiLogs)-40:]
	}
	a.mu.Unlock()
}

func (a *App) snapshotAPIStatus() APIStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	logs := make([]string, len(a.apiLogs))
	copy(logs, a.apiLogs)
	return APIStatus{
		Running:       a.apiServer != nil,
		ListenAddr:    a.apiListenAddr,
		Error:         a.apiServerErr,
		QueueDepth:    a.apiQueueDepth,
		TotalRequests: a.apiTotalReqs,
		LastSeconds:   a.apiLastSec,
		Logs:          logs,
	}
}

func (a *App) apiRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.apiServer != nil
}

func (a *App) stopAPIServer() {
	a.apiMu.Lock()
	defer a.apiMu.Unlock()
	a.stopAPIServerLocked()
}

func (a *App) stopAPIServerLocked() {
	a.mu.Lock()
	srv := a.apiServer
	a.apiServer = nil
	a.apiListenAddr = ""
	a.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		a.appendAPILog("API server stopped")
	}
}

func (a *App) syncAPIServer() {
	a.apiMu.Lock()
	defer a.apiMu.Unlock()

	a.mu.Lock()
	cfg := a.cfg
	currentAddr := a.apiListenAddr
	running := a.apiServer != nil
	a.mu.Unlock()

	if !cfg.APIEnabled {
		a.stopAPIServerLocked()
		a.mu.Lock()
		a.apiServerErr = ""
		a.mu.Unlock()
		return
	}
	wantAddr := fmt.Sprintf("%s:%d", cfg.APIBind, cfg.APIPort)
	if running && currentAddr == wantAddr {
		return
	}
	a.stopAPIServerLocked()
	listener, err := net.Listen("tcp4", wantAddr)
	if err != nil {
		a.mu.Lock()
		a.apiServerErr = err.Error()
		a.mu.Unlock()
		a.appendAPILog("API bind failed on " + wantAddr + ": " + err.Error())
		return
	}
	actualAddr := listener.Addr().String()
	writeTimeout := time.Duration(cfg.APITimeoutSeconds+30) * time.Second
	if writeTimeout < 60*time.Second {
		writeTimeout = 60 * time.Second
	}
	srv := &http.Server{
		Handler:           a.openaiHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16384,
	}
	a.mu.Lock()
	a.apiServer = srv
	a.apiListenAddr = actualAddr
	a.apiServerErr = ""
	a.mu.Unlock()
	a.appendAPILog("API listening on " + actualAddr)

	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.mu.Lock()
			if a.apiServer == srv {
				a.apiServer = nil
				a.apiListenAddr = ""
				a.apiServerErr = err.Error()
			}
			a.mu.Unlock()
			a.appendAPILog("API server error: " + err.Error())
		}
	}()
}

func (a *App) checkOpenAIAuth(r *http.Request, cfg Config) bool {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return true
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	got := strings.TrimPrefix(auth, "Bearer ")
	return subtle.ConstantTimeCompare([]byte(got), []byte(cfg.APIKey)) == 1
}

func (a *App) openaiHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			slots := a.listVoiceSlots(cfg.ActiveVoiceSlot, cfg.VoiceMode)
			readySlots := 0
			for _, s := range slots {
				if s.Ready {
					readySlots++
				}
			}
			status := a.snapshotAPIStatus()
			a.mu.Lock()
			alive := a.state.WorkerAlive
			busy := a.state.Busy
			a.mu.Unlock()
			modelID := cfg.APIModelName
			activeDevice := cfg.Device
			activePreset := cfg.Preset
			if cfg.EngineBackend == "speech_cpp" {
				activeDevice = cfg.SpeechCppDevice
				activePreset = cfg.SpeechCppModel
			}
			jsonReply(w, http.StatusOK, map[string]any{
				"status":  "ok",
				"version": version,
				"model": map[string]any{
					"id":      modelID,
					"backend": cfg.EngineBackend,
					"preset":  activePreset,
					"device":  activeDevice,
					"graphs":  cfg.Graphs && cfg.EngineBackend != "speech_cpp",
				},
				"runtime": map[string]any{
					"worker_alive": alive,
					"busy":         busy,
					"queue_depth":  status.QueueDepth,
				},
				"voices": map[string]any{
					"ready_slots": readySlots,
					"total_slots": len(voiceSlotIDs),
					"active_slot": cfg.ActiveVoiceSlot,
					"voice_mode":  cfg.VoiceMode,
				},
				"defaults": map[string]any{
					"response_format":  cfg.APIDefaultFormat,
					"chunking_enabled": cfg.APIChunkingEnabled,
					"chunk_min_chars":  cfg.APIChunkMinChars,
					"duration_scale":   cfg.DurationScale,
				},
			})
			return

		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			if !a.checkOpenAIAuth(r, cfg) {
				writeOpenAIError(w, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
				return
			}
			a.appendAPILog("GET /v1/models 200")
			jsonReply(w, http.StatusOK, map[string]any{
				"object": "list",
				"data": []map[string]any{
					{
						"id":       cfg.APIModelName,
						"object":   "model",
						"created":  0,
						"owned_by": "irodori-tts",
					},
				},
			})
			return

		case r.Method == http.MethodGet && r.URL.Path == "/v1/audio/voices":
			if !a.checkOpenAIAuth(r, cfg) {
				writeOpenAIError(w, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
				return
			}
			slots := a.listVoiceSlots(cfg.ActiveVoiceSlot, cfg.VoiceMode)
			data := make([]map[string]any, 0, len(slots)+1)
			for _, s := range slots {
				if !s.Ready {
					continue
				}
				data = append(data, map[string]any{
					"id":     s.ID,
					"object": "voice",
					"name":   s.Name,
					"active": s.Active,
					"no_ref": false,
				})
			}
			data = append(data, map[string]any{
				"id":     "none",
				"object": "voice",
				"name":   "Voice Design (no reference)",
				"active": cfg.VoiceMode == "design",
				"no_ref": true,
			})
			a.appendAPILog(fmt.Sprintf("GET /v1/audio/voices 200 (%d voices)", len(data)))
			jsonReply(w, http.StatusOK, map[string]any{
				"object": "list",
				"data":   data,
			})
			return

		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech":
			if !a.checkOpenAIAuth(r, cfg) {
				writeOpenAIError(w, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
				return
			}
			a.handleOpenAISpeech(w, r, cfg)
			return

		default:
			writeOpenAIError(w, http.StatusNotFound, "invalid_request_error", "Unknown endpoint: "+r.URL.Path)
		}
	})
}

func (a *App) handleOpenAISpeech(w http.ResponseWriter, r *http.Request, cfg Config) {
	r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "Failed to read request body: "+err.Error())
		return
	}
	var req openAISpeechRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "Invalid JSON body: "+err.Error())
		return
	}
	text := strings.TrimSpace(req.Input)
	if text == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "input must contain non-whitespace text.")
		return
	}
	if len([]rune(text)) > 4096 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "input exceeds maximum length of 4096 characters.")
		return
	}
	if !cfg.APIAcceptAnyModel && strings.TrimSpace(req.Model) != cfg.APIModelName {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Unsupported model %q. Use %q.", req.Model, cfg.APIModelName))
		return
	}
	fmtName := strings.ToLower(strings.TrimSpace(req.ResponseFormat))
	if fmtName == "" {
		fmtName = cfg.APIDefaultFormat
	}
	if !map[string]bool{"wav": true, "mp3": true, "opus": true, "flac": true, "pcm": true}[fmtName] {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Unsupported response_format %q. Use wav, mp3, opus, flac, or pcm.", fmtName))
		return
	}
	speed := 1.0
	if req.Speed != nil {
		speed = *req.Speed
		if math.IsNaN(speed) || math.IsInf(speed, 0) || speed < 0.25 || speed > 4.0 {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "speed must be between 0.25 and 4.0.")
			return
		}
	}
	requestedVoice := extractVoiceString(req.Voice)
	resolved, err := a.resolveVoiceForAPI(requestedVoice, cfg)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	caption := strings.TrimSpace(req.Instructions)
	if req.Irodori != nil {
		if c, ok := req.Irodori["caption"].(string); ok && strings.TrimSpace(c) != "" {
			caption = strings.TrimSpace(c)
		}
	}
	if caption == "" {
		caption = strings.TrimSpace(cfg.DefaultCaption)
	}
	steps := 0
	var seed any = nil
	seconds := 0.0
	chunking := cfg.APIChunkingEnabled
	chunkMin := cfg.APIChunkMinChars
	durationScale := cfg.DurationScale
	if durationScale <= 0 {
		durationScale = 0.85
	}
	if req.Irodori != nil {
		if v, ok := req.Irodori["num_steps"].(float64); ok && v >= 0 && v <= 80 {
			steps = int(v)
		}
		if v, ok := req.Irodori["seed"].(float64); ok && v >= 0 && v <= 2147483647 {
			seed = int(v)
		}
		if v, ok := req.Irodori["seconds"].(float64); ok && v >= 0.5 && v <= 30.0 {
			seconds = v
		}
		if v, ok := req.Irodori["chunking_enabled"].(bool); ok {
			chunking = v
		}
		if v, ok := req.Irodori["chunk_min_chars"].(float64); ok && v >= 1 && v <= 1000 {
			chunkMin = int(v)
		}
		if v, ok := req.Irodori["duration_scale"].(float64); ok && v >= 0.5 && v <= 1.5 {
			durationScale = v
		}
	}

	audioBytes, meta, statusCode, errMsg := a.runQueuedAPISpeech(r.Context(), map[string]any{
		"text":             text,
		"caption":          caption,
		"reference":        resolved.Reference,
		"voice_id":         resolved.VoiceID,
		"speed":            speed,
		"duration_scale":   durationScale,
		"response_format":  fmtName,
		"steps":            steps,
		"seed":             seed,
		"seconds":          seconds,
		"chunking_enabled": chunking,
		"chunk_min_chars":  chunkMin,
	}, time.Duration(cfg.APITimeoutSeconds)*time.Second)

	if errMsg != "" {
		errType := "server_error"
		if statusCode < 500 {
			errType = "invalid_request_error"
		}
		a.appendAPILog(fmt.Sprintf("POST /v1/audio/speech %d (%s)", statusCode, errMsg))
		writeOpenAIError(w, statusCode, errType, errMsg)
		return
	}

	contentType, _ := meta["content_type"].(string)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	synthSec, _ := meta["synthesis_seconds"].(float64)
	replays := 0
	if rp, ok := meta["graph_replays_this_run"].(float64); ok {
		replays = int(rp)
	}
	seedVal := 0
	if sv, ok := meta["seed"].(float64); ok {
		seedVal = int(sv)
	}

	a.mu.Lock()
	a.apiTotalReqs++
	a.apiLastSec = synthSec
	a.mu.Unlock()
	if backendName, _ := meta["backend"].(string); backendName == "speech_cpp" {
		devName, _ := meta["device"].(string)
		a.appendAPILog(fmt.Sprintf("POST /v1/audio/speech 200 voice=%s fmt=%s chars=%d %.2fs (speech.cpp/%s)", resolved.VoiceID, fmtName, len([]rune(text)), synthSec, devName))
	} else {
		a.appendAPILog(fmt.Sprintf("POST /v1/audio/speech 200 voice=%s fmt=%s chars=%d %.2fs (Graph x%d)", resolved.VoiceID, fmtName, len([]rune(text)), synthSec, replays))
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="speech.%s"`, fmtName))
	w.Header().Set("Content-Length", strconv.Itoa(len(audioBytes)))
	w.Header().Set("X-Irodori-Voice", resolved.VoiceID)
	w.Header().Set("X-Irodori-Seed", strconv.Itoa(seedVal))
	w.Header().Set("X-Irodori-Seconds", fmt.Sprintf("%.3f", synthSec))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audioBytes)
}

func (a *App) runQueuedAPISpeech(ctx context.Context, payload map[string]any, timeout time.Duration) ([]byte, map[string]any, int, string) {
	a.mu.Lock()
	cfg := a.cfg
	demo := a.demo
	a.mu.Unlock()
	if !demo && cfg.EngineBackend == "speech_cpp" {
		return a.runSpeechCppAPISpeech(ctx, cfg, payload, timeout)
	}
	if timeout < 10*time.Second {
		timeout = 10 * time.Second
	}
	a.mu.Lock()
	a.apiQueueDepth++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.apiQueueDepth > 0 {
			a.apiQueueDepth--
		}
		a.mu.Unlock()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	// Acquire exclusive synthesis slot (queueing instead of failing with 409).
	select {
	case a.jobSem <- struct{}{}:
		defer func() { <-a.jobSem }()
	case <-ctx.Done():
		return nil, nil, http.StatusRequestTimeout, "Client disconnected while waiting in synthesis queue."
	case <-timer.C:
		return nil, nil, http.StatusServiceUnavailable, "Synthesis queue wait timeout."
	case <-a.closing:
		return nil, nil, http.StatusServiceUnavailable, "Server is shutting down."
	}

	// If a UI job is currently running, wait briefly until it finishes or timeout.
	for {
		a.mu.Lock()
		busy := a.state.Busy
		a.mu.Unlock()
		if !busy {
			break
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return nil, nil, http.StatusRequestTimeout, "Client disconnected while waiting for engine."
		case <-timer.C:
			return nil, nil, http.StatusServiceUnavailable, "Engine busy timeout."
		case <-a.closing:
			return nil, nil, http.StatusServiceUnavailable, "Server is shutting down."
		}
	}

	jobID := randomID()
	tmpDir := filepath.Join(a.data, "api-tmp")
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		return nil, nil, http.StatusInternalServerError, err.Error()
	}
	ext, _ := payload["response_format"].(string)
	if ext == "" {
		ext = "wav"
	}
	outPath := filepath.Join(tmpDir, jobID+"."+ext)
	defer os.Remove(outPath)
	payload["output_file"] = outPath

	waiter := make(chan apiJobResult, 1)

	a.ops.Lock()
	a.mu.Lock()
	current := a.worker
	broken := current != nil && current.broken
	a.mu.Unlock()
	if broken {
		a.stopWorker(false)
		current = nil
	}
	a.mu.Lock()
	if a.apiWaiters == nil {
		a.apiWaiters = map[string]chan apiJobResult{}
	}
	a.apiWaiters[jobID] = waiter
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
	if err == nil {
		err = current.send(map[string]any{"action": "api_speech", "job_id": jobID, "request": payload})
		if err != nil {
			a.stopWorker(true)
		}
	}
	a.ops.Unlock()

	if err != nil {
		a.mu.Lock()
		delete(a.apiWaiters, jobID)
		a.mu.Unlock()
		a.fail(err)
		return nil, nil, http.StatusInternalServerError, err.Error()
	}

	defer func() {
		a.mu.Lock()
		delete(a.apiWaiters, jobID)
		a.mu.Unlock()
	}()

	select {
	case res := <-waiter:
		if res.Cancelled {
			return nil, nil, http.StatusServiceUnavailable, "Synthesis was cancelled."
		}
		if res.Err != "" {
			return nil, nil, http.StatusInternalServerError, res.Err
		}
		data, readErr := os.ReadFile(outPath)
		if readErr != nil {
			return nil, nil, http.StatusInternalServerError, "Failed to read synthesized audio: " + readErr.Error()
		}
		return data, res.Payload, http.StatusOK, ""
	case <-ctx.Done():
		_ = current.send(map[string]any{"action": "cancel"})
		return nil, nil, http.StatusRequestTimeout, "Client disconnected during synthesis."
	case <-timer.C:
		_ = current.send(map[string]any{"action": "cancel"})
		return nil, nil, http.StatusGatewayTimeout, "Synthesis timed out."
	case <-a.closing:
		return nil, nil, http.StatusServiceUnavailable, "Server is shutting down."
	}
}
