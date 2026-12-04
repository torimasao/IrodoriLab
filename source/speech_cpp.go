package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SpeechDevice struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description"`
}

type SpeechServer struct {
	cmd          *exec.Cmd
	baseURL      string
	port         int
	done         chan struct{}
	stopping     bool
	dirtyVoices  bool
	loadedVoices map[string]bool
	modelID      string
	device       string
	loadSeconds  float64
	terminate    func()
	logPath      string
}

var allowedSpeechModels = map[string]bool{
	"irodori-tts-mf:q4_k": true,
	"irodori-tts-mf:q5_k": true,
	"irodori-tts-mf:q6_k": true,
	"irodori-tts-mf:q8_0": true,
	"irodori-tts-mf":      true,
	"irodori-tts:q4_k":    true,
	"irodori-tts:q8_0":    true,
	"irodori-tts":         true,
}

var speechDeviceLineRE = regexp.MustCompile(`^(\S+)\s+(\S+)\s+(.+)$`)
var speechDeviceNameRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func detectDefaultSpeechCppExe(data string) string {
	local := os.Getenv("LOCALAPPDATA")
	candidates := []string{
		filepath.Join(data, "speech.cpp", "speech.exe"),
		filepath.Join(filepath.Dir(data), "speech.cpp", "speech.exe"),
		filepath.Join(local, "speech.cpp", "bin", "speech.exe"),
		filepath.Join(local, "speech.cpp", "speech.exe"),
	}
	if p := first(candidates...); p != "" {
		return p
	}
	if p, err := exec.LookPath("speech.exe"); err == nil {
		return p
	}
	if p, err := exec.LookPath("speech"); err == nil {
		return p
	}
	return ""
}

func detectDefaultFFmpegExe(data string) string {
	candidates := []string{
		filepath.Join(data, "ffmpeg", "ffmpeg.exe"),
		filepath.Join(filepath.Dir(data), "ffmpeg.exe"),
	}
	if p := first(candidates...); p != "" {
		return p
	}
	if p, err := exec.LookPath("ffmpeg.exe"); err == nil {
		return p
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

func resolveFFmpegPath(cfg Config) string {
	if p := strings.Trim(strings.TrimSpace(cfg.FFmpegExe), `"`); p != "" {
		if exists(p) {
			return p
		}
		return ""
	}
	if p, err := exec.LookPath("ffmpeg.exe"); err == nil {
		return p
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

func parseSpeechDevicesOutput(out string) []SpeechDevice {
	var devices []SpeechDevice
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		m := speechDeviceLineRE.FindStringSubmatch(line)
		if len(m) != 4 {
			continue
		}
		name := strings.TrimSpace(m[1])
		kind := strings.TrimSpace(m[2])
		desc := strings.TrimSpace(m[3])
		if !speechDeviceNameRE.MatchString(name) {
			continue
		}
		// Skip header/noise lines if any.
		lowerKind := strings.ToLower(kind)
		if lowerKind != "gpu" && lowerKind != "igpu" && lowerKind != "cpu" && lowerKind != "accel" {
			continue
		}
		devices = append(devices, SpeechDevice{
			Name:        name,
			Kind:        kind,
			Description: desc,
		})
	}
	return devices
}

func listSpeechCppDevices(ctx context.Context, exePath string) ([]SpeechDevice, string, error) {
	clean := strings.Trim(strings.TrimSpace(exePath), `"`)
	if clean == "" || !exists(clean) {
		return nil, "", errors.New("speech.exe のパスが未設定か見つかりません")
	}
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, clean, "devices")
	platformProcess(cmd)
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if err != nil {
		return nil, out, fmt.Errorf("speech devices の実行に失敗しました: %v (%s)", err, strings.TrimSpace(out))
	}
	return parseSpeechDevicesOutput(out), out, nil
}

func probeFFmpegFormats(ctx context.Context, ffmpegPath string) map[string]bool {
	fmts := map[string]bool{
		"wav":  true,
		"pcm":  true,
		"opus": false,
		"mp3":  false,
		"flac": false,
	}
	if ffmpegPath == "" || !exists(ffmpegPath) {
		return fmts
	}
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, ffmpegPath, "-hide_banner", "-encoders")
	platformProcess(cmd)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return fmts
	}
	text := string(raw)
	if strings.Contains(text, "libopus") || regexp.MustCompile(`(?m)\bopus\b`).MatchString(text) {
		fmts["opus"] = true
	}
	if strings.Contains(text, "libmp3lame") {
		fmts["mp3"] = true
	}
	if strings.Contains(text, " flac ") {
		fmts["flac"] = true
	}
	return fmts
}

func transcodeWavWithFFmpeg(ctx context.Context, ffmpegPath string, wavBytes []byte, targetFmt string) ([]byte, error) {
	if targetFmt == "wav" {
		return wavBytes, nil
	}
	if ffmpegPath == "" || !exists(ffmpegPath) {
		return nil, fmt.Errorf("response_format=%q への変換には ffmpeg.exe が必要です。設定タブで ffmpeg.exe を指定するか、クライアント側を wav 形式にしてください。", targetFmt)
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "wav", "-i", "pipe:0"}
	switch targetFmt {
	case "opus":
		args = append(args, "-c:a", "libopus", "-b:a", "64k", "-f", "ogg", "pipe:1")
	case "mp3":
		args = append(args, "-c:a", "libmp3lame", "-b:a", "128k", "-f", "mp3", "pipe:1")
	case "flac":
		args = append(args, "-c:a", "flac", "-f", "flac", "pipe:1")
	default:
		return nil, fmt.Errorf("unsupported response_format: %s", targetFmt)
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	platformProcess(cmd)
	cmd.Stdin = bytes.NewReader(wavBytes)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		// Fallback to native ffmpeg opus encoder if libopus is unavailable.
		if targetFmt == "opus" && strings.Contains(strings.ToLower(errBuf.String()), "unknown encoder") {
			fallbackArgs := []string{"-hide_banner", "-loglevel", "error", "-f", "wav", "-i", "pipe:0", "-c:a", "opus", "-strict", "-2", "-b:a", "64k", "-f", "ogg", "pipe:1"}
			cmd2 := exec.CommandContext(runCtx, ffmpegPath, fallbackArgs...)
			platformProcess(cmd2)
			cmd2.Stdin = bytes.NewReader(wavBytes)
			outBuf.Reset()
			errBuf.Reset()
			cmd2.Stdout = &outBuf
			cmd2.Stderr = &errBuf
			if err2 := cmd2.Run(); err2 == nil {
				return outBuf.Bytes(), nil
			}
		}
		return nil, fmt.Errorf("ffmpeg による %s 変換に失敗しました: %v (%s)", targetFmt, err, strings.TrimSpace(errBuf.String()))
	}
	return outBuf.Bytes(), nil
}

func wavDurationSeconds(wavBytes []byte) float64 {
	if len(wavBytes) < 44 {
		return 0
	}
	byteRate := binary.LittleEndian.Uint32(wavBytes[28:32])
	if byteRate == 0 {
		return 0
	}
	pos := 12
	for pos+8 <= len(wavBytes) {
		chunkID := string(wavBytes[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(wavBytes[pos+4 : pos+8]))
		if chunkID == "data" {
			dataBytes := chunkSize
			if pos+8+dataBytes > len(wavBytes) {
				dataBytes = len(wavBytes) - (pos + 8)
			}
			if dataBytes < 0 {
				return 0
			}
			return float64(dataBytes) / float64(byteRate)
		}
		step := 8 + chunkSize
		if chunkSize%2 == 1 {
			step++
		}
		if step <= 0 {
			break
		}
		pos += step
	}
	return 0
}

func contentTypeForFormat(fmtName string) string {
	switch fmtName {
	case "opus":
		return "audio/opus"
	case "mp3":
		return "audio/mpeg"
	case "flac":
		return "audio/flac"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/wav"
	}
}

func (a *App) prepareSpeechCppVoiceFiles(cfg Config) (map[string]string, []string) {
	result := map[string]string{}
	var warnings []string
	ffmpeg := resolveFFmpegPath(cfg)
	cacheDir := filepath.Join(a.data, "speech-voices-wav")
	records := a.loadSlotRecords()

	for _, id := range voiceSlotIDs {
		rec, ok := records[id]
		if !ok || rec.Filename == "" {
			continue
		}
		full := filepath.Join(a.voicesDir(), filepath.Base(rec.Filename))
		st, err := os.Stat(full)
		if err != nil || st.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(full))
		if ext == ".wav" {
			result[id] = full
			continue
		}
		if ffmpeg == "" {
			warnings = append(warnings, fmt.Sprintf("%s (%s) は非WAVのため ffmpeg.exe が必要です", id, rec.Filename))
			continue
		}
		if err := os.MkdirAll(cacheDir, 0700); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s のWAVキャッシュ作成失敗: %v", id, err))
			continue
		}
		cachedWav := filepath.Join(cacheDir, id+".wav")
		metaFile := filepath.Join(cacheDir, id+".meta")
		sig := fmt.Sprintf("%s|%d|%d", rec.Filename, st.Size(), st.ModTime().UnixNano())
		if exists(cachedWav) {
			if prev, err := os.ReadFile(metaFile); err == nil && strings.TrimSpace(string(prev)) == sig {
				result[id] = cachedWav
				continue
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-y", "-i", full, "-ac", "1", "-ar", "48000", "-c:a", "pcm_s16le", cachedWav)
		platformProcess(cmd)
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		runErr := cmd.Run()
		cancel()
		if runErr != nil {
			warnings = append(warnings, fmt.Sprintf("%s のWAV変換に失敗: %v (%s)", id, runErr, strings.TrimSpace(errBuf.String())))
			continue
		}
		_ = os.WriteFile(metaFile, []byte(sig), 0600)
		result[id] = cachedWav
	}
	return result, warnings
}

func (a *App) markSpeechVoicesDirty() {
	a.mu.Lock()
	if a.speechSrv != nil {
		a.speechSrv.dirtyVoices = true
	}
	a.mu.Unlock()
}

func (a *App) stopSpeechServer() {
	a.mu.Lock()
	srv := a.speechSrv
	if srv != nil {
		srv.stopping = true
	}
	a.mu.Unlock()
	if srv == nil {
		return
	}
	if srv.terminate != nil {
		srv.terminate()
	}
	if srv.cmd != nil && srv.cmd.Process != nil {
		_ = srv.cmd.Process.Kill()
	}
	if srv.done != nil {
		select {
		case <-srv.done:
		case <-time.After(3 * time.Second):
		}
	}
	a.mu.Lock()
	if a.speechSrv == srv {
		a.speechSrv = nil
		if a.worker == nil {
			a.state.WorkerAlive = false
			if a.state.Phase != "error" {
				a.state.Phase = "stopped"
			}
		}
	}
	a.mu.Unlock()
}

func pickFreeLocalPort() (int, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (a *App) ensureSpeechServer(ctx context.Context) (*SpeechServer, error) {
	a.speechMu.Lock()
	defer a.speechMu.Unlock()

	a.mu.Lock()
	cfg := a.cfg
	existing := a.speechSrv
	a.mu.Unlock()

	if existing != nil && !existing.dirtyVoices {
		select {
		case <-existing.done:
			// Process already exited; restart below.
			a.stopSpeechServer()
		default:
			return existing, nil
		}
	}
	if existing != nil {
		a.stopSpeechServer()
	}

	exe := strings.Trim(strings.TrimSpace(cfg.SpeechCppExe), `"`)
	if exe == "" || !exists(exe) {
		return nil, errors.New("speech.exe が設定されていないか見つかりません。「3. 実行環境・モデル設定」で speech.exe を指定してください。")
	}
	modelSpec := strings.TrimSpace(cfg.SpeechCppModel)
	if modelSpec == "" {
		modelSpec = "irodori-tts-mf:q4_k"
	}
	device := strings.TrimSpace(cfg.SpeechCppDevice)
	if device == "" {
		device = "auto"
	}
	port, err := pickFreeLocalPort()
	if err != nil {
		return nil, fmt.Errorf("speech.cpp 用のローカルポート確保に失敗: %w", err)
	}

	voiceFiles, warnings := a.prepareSpeechCppVoiceFiles(cfg)
	for _, w := range warnings {
		a.appendAPILog("speech.cpp voice warning: " + w)
	}

	args := []string{"serve", modelSpec, "--device", device, "--host", "127.0.0.1", "--port", strconv.Itoa(port)}
	if cfg.SpeechCppThreads > 0 {
		args = append(args, "--threads", strconv.Itoa(cfg.SpeechCppThreads))
	}
	loadedVoices := map[string]bool{"none": true}
	for _, id := range voiceSlotIDs {
		if wavPath, ok := voiceFiles[id]; ok {
			args = append(args, "--add-voice", id+"="+wavPath)
			loadedVoices[id] = true
		}
	}

	logPath := filepath.Join(a.data, "speech-cpp.log")
	if st, e := os.Stat(logPath); e == nil && st.Size() > 2*1024*1024 {
		_ = os.Remove(logPath + ".1")
		_ = os.Rename(logPath, logPath+".1")
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintf(lf, "\n=== [%s] starting: %s %s ===\n", time.Now().Format("2006-01-02 15:04:05"), exe, strings.Join(args, " "))

	cmd := exec.Command(exe, args...)
	cmd.Dir = a.data
	platformProcess(cmd)
	cw := &cappedWriter{w: lf, remaining: 4 * 1024 * 1024}
	cmd.Stdout = cw
	cmd.Stderr = cw

	a.mu.Lock()
	a.state.Phase = "loading_model"
	a.state.LastHeartbeat = time.Now().UnixMilli()
	a.mu.Unlock()

	tStart := time.Now()
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return nil, fmt.Errorf("speech.exe の起動に失敗しました: %w", err)
	}
	terminate, attachErr := platformAfterStart(cmd)
	if attachErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = lf.Close()
		return nil, attachErr
	}

	srv := &SpeechServer{
		cmd:          cmd,
		baseURL:      fmt.Sprintf("http://127.0.0.1:%d", port),
		port:         port,
		done:         make(chan struct{}),
		loadedVoices: loadedVoices,
		device:       device,
		logPath:      logPath,
		terminate:    terminate,
	}

	a.mu.Lock()
	a.speechSrv = srv
	a.state.WorkerAlive = true
	a.state.LastHeartbeat = time.Now().UnixMilli()
	a.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		terminate()
		_ = lf.Close()
		a.mu.Lock()
		if a.speechSrv == srv {
			a.speechSrv = nil
			if a.worker == nil {
				a.state.WorkerAlive = false
			}
		}
		a.mu.Unlock()
		close(srv.done)
	}()

	// Wait until /health returns 200 (allows first-time model pull + Vulkan shader warmup).
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(300 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		select {
		case <-srv.done:
			tail := readLogTail(logPath, 600)
			return nil, fmt.Errorf("speech.cpp が起動途中で終了しました。speech-cpp.log を確認してください: %s", tail)
		case <-ctx.Done():
			a.stopSpeechServer()
			return nil, errors.New("speech.cpp の起動がキャンセルされました")
		case <-a.closing:
			a.stopSpeechServer()
			return nil, errors.New("アプリ終了のため中断しました")
		default:
		}
		a.mu.Lock()
		a.state.LastHeartbeat = time.Now().UnixMilli()
		a.mu.Unlock()

		resp, err := client.Get(srv.baseURL + "/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(350 * time.Millisecond)
	}
	if !ready {
		a.stopSpeechServer()
		tail := readLogTail(logPath, 600)
		return nil, fmt.Errorf("speech.cpp の起動がタイムアウトしました（300秒）。デバイス設定（例: Vulkan1）や speech-cpp.log を確認してください: %s", tail)
	}

	srv.loadSeconds = time.Since(tStart).Seconds()
	srv.modelID = fetchSpeechServerModelID(srv.baseURL)
	if srv.modelID == "" {
		srv.modelID = "Irodori-TTS-v4.1-Small-MF"
	}

	a.recordCustomEvent(map[string]any{
		"event":        "engine_loaded",
		"flow":         "speech.cpp (" + srv.device + ")",
		"quantization": modelSpec,
		"load_seconds": math.Round(srv.loadSeconds*100) / 100,
	})
	return srv, nil
}

func fetchSpeechServerModelID(baseURL string) string {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseURL + "/v1/models")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(resp.Body).Decode(&doc) == nil && len(doc.Data) > 0 {
		return doc.Data[0].ID
	}
	return ""
}

func readLogTail(path string, maxBytes int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
	}
	return strings.TrimSpace(string(b))
}

func (a *App) recordCustomEvent(ev map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ev["at"] = time.Now().Format("15:04:05")
	a.state.Events = append(a.state.Events, ev)
	if len(a.state.Events) > 60 {
		a.state.Events = a.state.Events[len(a.state.Events)-60:]
	}
}

type speechSynthParams struct {
	Text           string
	VoiceID        string
	Caption        string
	Speed          float64
	DurationScale  float64
	ResponseFormat string
	Steps          int
	Seed           any
	Seconds        float64
}

func (a *App) synthesizeViaSpeechCpp(ctx context.Context, srv *SpeechServer, cfg Config, p speechSynthParams) ([]byte, map[string]any, int, string) {
	reqFmt := strings.ToLower(strings.TrimSpace(p.ResponseFormat))
	if reqFmt == "" {
		reqFmt = "wav"
	}
	upstreamFmt := "wav"
	if reqFmt == "pcm" {
		upstreamFmt = "pcm"
	}
	voiceName := "none"
	if p.VoiceID != "" && srv.loadedVoices[p.VoiceID] {
		voiceName = p.VoiceID
	}

	bodyMap := map[string]any{
		"input":           p.Text,
		"voice":           voiceName,
		"response_format": upstreamFmt,
	}
	if srv.modelID != "" {
		bodyMap["model"] = srv.modelID
	}
	if p.Speed > 0 && p.Speed != 1.0 {
		bodyMap["speed"] = p.Speed
	}
	if p.DurationScale > 0 {
		bodyMap["duration_scale"] = p.DurationScale
	}
	if strings.TrimSpace(p.Caption) != "" {
		bodyMap["instructions"] = strings.TrimSpace(p.Caption)
	}
	if p.Steps > 0 {
		bodyMap["steps"] = p.Steps
	}
	if p.Seed != nil {
		bodyMap["seed"] = p.Seed
	}
	if p.Seconds >= 0.5 && p.Seconds <= 30.0 {
		bodyMap["seconds"] = p.Seconds
	}

	reqBytes, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, err.Error()
	}

	a.mu.Lock()
	a.state.Phase = "synthesizing"
	a.state.LastHeartbeat = time.Now().UnixMilli()
	a.mu.Unlock()

	t0 := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.baseURL+"/v1/audio/speech", bytes.NewReader(reqBytes))
	if err != nil {
		return nil, nil, http.StatusInternalServerError, err.Error()
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")

	client := &http.Client{Timeout: time.Duration(cfg.APITimeoutSeconds+30) * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, nil, http.StatusRequestTimeout, "Synthesis was cancelled."
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, nil, http.StatusGatewayTimeout, "Synthesis timed out."
		}
		return nil, nil, http.StatusBadGateway, "speech.cpp との通信に失敗しました: " + err.Error()
	}
	defer resp.Body.Close()

	rawAudio, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, http.StatusBadGateway, err.Error()
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, resp.StatusCode, fmt.Sprintf("speech.cpp error (%d): %s", resp.StatusCode, strings.TrimSpace(string(rawAudio)))
	}

	synthSec := time.Since(t0).Seconds()
	audioSec := 0.0
	if upstreamFmt == "wav" {
		audioSec = wavDurationSeconds(rawAudio)
	}

	outBytes := rawAudio
	if reqFmt != "wav" && reqFmt != "pcm" {
		a.mu.Lock()
		a.state.Phase = "finalizing_audio"
		a.mu.Unlock()
		ffmpeg := resolveFFmpegPath(cfg)
		encBytes, encErr := transcodeWavWithFFmpeg(ctx, ffmpeg, rawAudio, reqFmt)
		if encErr != nil {
			return nil, nil, http.StatusInternalServerError, encErr.Error()
		}
		outBytes = encBytes
	}

	rtf := 0.0
	if audioSec > 0 {
		rtf = synthSec / audioSec
	}
	seedVal := 0
	if sInt, ok := p.Seed.(int); ok {
		seedVal = sInt
	}
	meta := map[string]any{
		"content_type":           contentTypeForFormat(reqFmt),
		"format":                 reqFmt,
		"synthesis_seconds":      math.Round(synthSec*1000) / 1000,
		"audio_seconds":          math.Round(audioSec*1000) / 1000,
		"rtf":                    math.Round(rtf*1000) / 1000,
		"load_seconds":           math.Round(srv.loadSeconds*100) / 100,
		"graph_replays_this_run": float64(0),
		"seed":                   float64(seedVal),
		"backend":                "speech_cpp",
		"device":                 srv.device,
		"model":                  cfg.SpeechCppModel,
	}
	return outBytes, meta, http.StatusOK, ""
}

func (a *App) runSpeechCppAPISpeech(ctx context.Context, cfg Config, payload map[string]any, timeout time.Duration) ([]byte, map[string]any, int, string) {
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

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case a.jobSem <- struct{}{}:
		defer func() { <-a.jobSem }()
	case <-reqCtx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, nil, http.StatusRequestTimeout, "Client disconnected while waiting in synthesis queue."
		}
		return nil, nil, http.StatusServiceUnavailable, "Synthesis queue wait timeout."
	case <-a.closing:
		return nil, nil, http.StatusServiceUnavailable, "Server is shutting down."
	}

	a.mu.Lock()
	a.state.Busy = true
	a.state.Error = ""
	a.state.Phase = "starting"
	a.state.Step = nil
	a.state.JobStarted = time.Now().UnixMilli()
	a.state.ProgressAge = 0
	a.speechCancel = cancel
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.speechCancel = nil
		a.state.Busy = false
		if a.state.Error == "" && a.state.Phase != "cancelled" {
			a.state.Phase = "ready"
		}
		a.mu.Unlock()
	}()

	srv, err := a.ensureSpeechServer(reqCtx)
	if err != nil {
		a.fail(err)
		return nil, nil, http.StatusInternalServerError, err.Error()
	}

	text, _ := payload["text"].(string)
	caption, _ := payload["caption"].(string)
	voiceID, _ := payload["voice_id"].(string)
	fmtName, _ := payload["response_format"].(string)
	speed, _ := payload["speed"].(float64)
	durScale, _ := payload["duration_scale"].(float64)
	steps, _ := payload["steps"].(int)
	seconds, _ := payload["seconds"].(float64)

	audioBytes, meta, statusCode, errMsg := a.synthesizeViaSpeechCpp(reqCtx, srv, cfg, speechSynthParams{
		Text:           text,
		VoiceID:        voiceID,
		Caption:        caption,
		Speed:          speed,
		DurationScale:  durScale,
		ResponseFormat: fmtName,
		Steps:          steps,
		Seed:           payload["seed"],
		Seconds:        seconds,
	})
	if errMsg != "" {
		a.mu.Lock()
		if errors.Is(reqCtx.Err(), context.Canceled) {
			a.state.Phase = "cancelled"
		} else {
			a.state.Phase = "error"
			a.state.Error = errMsg
		}
		a.mu.Unlock()
		return nil, nil, statusCode, errMsg
	}

	a.recordCustomEvent(map[string]any{
		"event":      "api_result",
		"api_result": meta,
	})
	return audioBytes, meta, http.StatusOK, ""
}

func (a *App) startSpeechCppUIJob(req Request, voiceID string) {
	go func() {
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()

		timeout := time.Duration(cfg.APITimeoutSeconds) * time.Second
		if timeout < 120*time.Second {
			timeout = 120 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		select {
		case a.jobSem <- struct{}{}:
			defer func() { <-a.jobSem }()
		case <-a.closing:
			return
		}

		a.mu.Lock()
		a.speechCancel = cancel
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.speechCancel = nil
			a.mu.Unlock()
		}()

		srv, err := a.ensureSpeechServer(ctx)
		if err != nil {
			a.fail(err)
			return
		}

		durScale := req.DurationScale
		if durScale <= 0 {
			durScale = cfg.DurationScale
		}
		if durScale <= 0 {
			durScale = 0.85
		}

		wavBytes, meta, _, errMsg := a.synthesizeViaSpeechCpp(ctx, srv, cfg, speechSynthParams{
			Text:           req.Text,
			VoiceID:        voiceID,
			Caption:        req.Caption,
			Speed:          1.0,
			DurationScale:  durScale,
			ResponseFormat: "wav",
			Steps:          req.Steps,
			Seed:           req.Seed,
			Seconds:        req.Seconds,
		})
		if errMsg != "" {
			a.mu.Lock()
			a.state.Busy = false
			if errors.Is(ctx.Err(), context.Canceled) {
				a.state.Phase = "cancelled"
				a.state.Error = ""
			} else {
				a.state.Phase = "error"
				a.state.Error = errMsg
			}
			a.mu.Unlock()
			a.recordCustomEvent(map[string]any{"event": "error", "code": "speech_cpp", "message": errMsg})
			return
		}

		id := randomID()[:32]
		outDir := filepath.Join(a.data, "outputs")
		_ = os.MkdirAll(outDir, 0700)
		wavName := id + ".wav"
		jsonName := id + ".json"
		if err := os.WriteFile(filepath.Join(outDir, wavName), wavBytes, 0600); err != nil {
			a.fail(err)
			return
		}

		resultRow := map[string]any{
			"filename":               wavName,
			"label":                  req.Label,
			"preset":                 "speech_cpp:" + cfg.SpeechCppModel,
			"text":                   req.Text,
			"synthesis_seconds":      meta["synthesis_seconds"],
			"audio_seconds":          meta["audio_seconds"],
			"rtf":                    meta["rtf"],
			"load_seconds":           meta["load_seconds"],
			"graph_replays_this_run": 0,
			"graph_captures_this_run": 0,
			"graph":                  map[string]any{"reason": "speech_cpp_" + srv.device},
			"memory_after":           map[string]any{},
			"backend":                "speech_cpp",
			"device":                 srv.device,
		}
		_ = atomicJSON(filepath.Join(outDir, jsonName), resultRow)

		a.mu.Lock()
		a.state.Results = append([]map[string]any{resultRow}, a.state.Results...)
		if len(a.state.Results) > 50 {
			a.state.Results = a.state.Results[:50]
		}
		a.state.Busy = false
		a.state.Phase = "ready"
		a.state.Error = ""
		a.mu.Unlock()

		a.recordCustomEvent(map[string]any{"event": "result", "result": resultRow})
		a.recordCustomEvent(map[string]any{"event": "finished"})
	}()
}

func (a *App) runSpeechCppDiagnose() {
	go func() {
		a.mu.Lock()
		cfg := a.cfg
		a.state.Busy = true
		a.state.Phase = "diagnosing"
		a.state.Error = ""
		a.state.JobStarted = time.Now().UnixMilli()
		a.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		exe := strings.Trim(strings.TrimSpace(cfg.SpeechCppExe), `"`)
		ffmpeg := resolveFFmpegPath(cfg)
		fmts := probeFFmpegFormats(ctx, ffmpeg)

		diag := map[string]any{
			"backend":       "speech_cpp",
			"speech_exe":    exe,
			"ffmpeg_exe":    ffmpeg,
			"audio_formats": fmts,
			"model":         cfg.SpeechCppModel,
			"device":        cfg.SpeechCppDevice,
		}

		if exe == "" || !exists(exe) {
			diag["error"] = "speech.exe が見つかりません。GitHub から speech-*-windows-x64-vulkan.zip を展開し、speech.exe を指定してください。"
			a.mu.Lock()
			a.state.Diagnostic = diag
			a.state.Busy = false
			a.state.Phase = "error"
			a.state.Error = diag["error"].(string)
			a.mu.Unlock()
			a.recordCustomEvent(map[string]any{"event": "diagnostic", "diagnostic": diag})
			return
		}

		verCmd := exec.CommandContext(ctx, exe, "--version")
		platformProcess(verCmd)
		if vb, err := verCmd.CombinedOutput(); err == nil {
			diag["speech_version"] = strings.TrimSpace(string(vb))
		}

		devs, _, devErr := listSpeechCppDevices(ctx, exe)
		if devErr != nil {
			diag["error"] = devErr.Error()
		} else {
			diag["devices"] = devs
			hasVulkan := false
			for _, d := range devs {
				if strings.HasPrefix(strings.ToLower(d.Name), "vulkan") {
					hasVulkan = true
					break
				}
			}
			diag["vulkan_available"] = hasVulkan
		}

		a.mu.Lock()
		a.state.Diagnostic = diag
		a.state.Busy = false
		if devErr != nil {
			a.state.Phase = "error"
			a.state.Error = devErr.Error()
		} else {
			a.state.Phase = "diagnosed"
		}
		a.mu.Unlock()
		a.recordCustomEvent(map[string]any{"event": "diagnostic", "diagnostic": diag})
	}()
}

func (a *App) runSpeechCppPull() error {
	a.mu.Lock()
	if a.state.Busy {
		a.mu.Unlock()
		return errors.New("他の処理が実行中です。完了を待ってください。")
	}
	cfg := a.cfg
	exe := strings.Trim(strings.TrimSpace(cfg.SpeechCppExe), `"`)
	model := strings.TrimSpace(cfg.SpeechCppModel)
	if model == "" {
		model = "irodori-tts-mf:q4_k"
	}
	if exe == "" || !exists(exe) {
		a.mu.Unlock()
		return errors.New("先に speech.exe のパスを指定して保存してください。")
	}
	if strings.HasSuffix(strings.ToLower(model), ".gguf") {
		a.mu.Unlock()
		return errors.New("ローカル .gguf ファイルが指定されているためダウンロードは不要です。")
	}
	a.state.Busy = true
	a.state.Phase = "resolving_model"
	a.state.Error = ""
	a.state.JobStarted = time.Now().UnixMilli()
	a.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		a.mu.Lock()
		a.speechCancel = cancel
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.speechCancel = nil
			a.mu.Unlock()
		}()

		cmd := exec.CommandContext(ctx, exe, "pull", model)
		platformProcess(cmd)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			msg := fmt.Sprintf("モデル取得に失敗しました: %v (%s)", err, strings.TrimSpace(string(raw)))
			a.mu.Lock()
			a.state.Busy = false
			if errors.Is(ctx.Err(), context.Canceled) {
				a.state.Phase = "cancelled"
				a.state.Error = ""
			} else {
				a.state.Phase = "error"
				a.state.Error = msg
			}
			a.mu.Unlock()
			a.recordCustomEvent(map[string]any{"event": "error", "code": "speech_pull", "message": msg})
			return
		}
		a.mu.Lock()
		a.state.Busy = false
		a.state.Phase = "ready"
		a.state.Error = ""
		a.mu.Unlock()
		a.recordCustomEvent(map[string]any{"event": "finished", "detail": "モデル取得完了: " + model})
	}()
	return nil
}

// Keep sync imported explicitly for clarity when expanding concurrency helpers.
var _ sync.Locker
