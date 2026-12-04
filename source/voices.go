package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var voiceSlotIDs = []string{
	"V-01", "V-02", "V-03", "V-04", "V-05",
	"V-06", "V-07", "V-08", "V-09", "V-10",
}

var allowedVoiceExts = map[string]bool{
	".wav":  true,
	".flac": true,
	".mp3":  true,
	".m4a":  true,
	".ogg":  true,
	".opus": true,
	".aac":  true,
	".webm": true,
}

const maxVoiceUploadBytes = 30 * 1024 * 1024

type VoiceSlotRecord struct {
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	Bytes     int64  `json:"bytes"`
	UpdatedAt int64  `json:"updated_at"`
}

type VoiceSlotView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	Ready     bool   `json:"ready"`
	Bytes     int64  `json:"bytes"`
	UpdatedAt int64  `json:"updated_at"`
	Active    bool   `json:"active"`
}

type ResolvedVoice struct {
	VoiceID   string
	Reference string
	NoRef     bool
}

func validSlotID(id string) bool {
	for _, s := range voiceSlotIDs {
		if s == id {
			return true
		}
	}
	return false
}

func normalizeSlotID(raw string) string {
	s := strings.TrimSpace(strings.ToUpper(raw))
	if validSlotID(s) {
		return s
	}
	if strings.HasPrefix(s, "SLOT_") || strings.HasPrefix(s, "SLOT-") {
		num := s[5:]
		if len(num) == 1 {
			num = "0" + num
		}
		cand := "V-" + num
		if validSlotID(cand) {
			return cand
		}
	}
	return ""
}

func (a *App) voicesDir() string {
	return filepath.Join(a.data, "voices")
}

func (a *App) slotsMetaPath() string {
	return filepath.Join(a.voicesDir(), "slots.json")
}

func (a *App) loadSlotRecords() map[string]VoiceSlotRecord {
	records := map[string]VoiceSlotRecord{}
	b, err := os.ReadFile(a.slotsMetaPath())
	if err == nil {
		_ = json.Unmarshal(b, &records)
	}
	// Reconcile against actual files on disk inside data/voices.
	dir := a.voicesDir()
	for _, id := range voiceSlotIDs {
		rec := records[id]
		if rec.Filename != "" {
			full := filepath.Join(dir, filepath.Base(rec.Filename))
			if st, e := os.Stat(full); e == nil && !st.IsDir() {
				rec.Filename = filepath.Base(rec.Filename)
				rec.Bytes = st.Size()
				records[id] = rec
				continue
			}
			rec.Filename = ""
			rec.Bytes = 0
		}
		// Auto-discover V-01.<ext> placed manually in data/voices/.
		for ext := range allowedVoiceExts {
			cand := id + ext
			if st, e := os.Stat(filepath.Join(dir, cand)); e == nil && !st.IsDir() {
				rec.Filename = cand
				rec.Bytes = st.Size()
				if rec.UpdatedAt == 0 {
					rec.UpdatedAt = st.ModTime().Unix()
				}
				break
			}
		}
		if rec.Filename != "" || rec.Name != "" {
			records[id] = rec
		} else {
			delete(records, id)
		}
	}
	return records
}

func (a *App) saveSlotRecords(records map[string]VoiceSlotRecord) error {
	if err := os.MkdirAll(a.voicesDir(), 0700); err != nil {
		return err
	}
	return atomicJSON(a.slotsMetaPath(), records)
}

func (a *App) listVoiceSlots(activeSlot string, voiceMode string) []VoiceSlotView {
	records := a.loadSlotRecords()
	out := make([]VoiceSlotView, 0, len(voiceSlotIDs))
	for _, id := range voiceSlotIDs {
		rec := records[id]
		ready := rec.Filename != "" && exists(filepath.Join(a.voicesDir(), rec.Filename))
		out = append(out, VoiceSlotView{
			ID:        id,
			Name:      rec.Name,
			Filename:  rec.Filename,
			Ready:     ready,
			Bytes:     rec.Bytes,
			UpdatedAt: rec.UpdatedAt,
			Active:    voiceMode != "design" && ready && id == activeSlot,
		})
	}
	return out
}

func (a *App) slotAudioPath(slotID string) (string, string, error) {
	if !validSlotID(slotID) {
		return "", "", errors.New("Invalid voice slot ID")
	}
	records := a.loadSlotRecords()
	rec, ok := records[slotID]
	if !ok || rec.Filename == "" {
		return "", "", os.ErrNotExist
	}
	full := filepath.Join(a.voicesDir(), filepath.Base(rec.Filename))
	if !exists(full) {
		return "", "", os.ErrNotExist
	}
	return full, rec.Filename, nil
}

func (a *App) removeSlotFiles(slotID string) {
	dir := a.voicesDir()
	for ext := range allowedVoiceExts {
		_ = os.Remove(filepath.Join(dir, slotID+ext))
	}
}

func (a *App) registerVoiceBytes(slotID, origFilename string, data []byte, name string) (VoiceSlotView, error) {
	if !validSlotID(slotID) {
		return VoiceSlotView{}, errors.New("Invalid voice slot ID (use V-01 through V-10)")
	}
	if len(data) == 0 {
		return VoiceSlotView{}, errors.New("Voice file is empty")
	}
	if len(data) > maxVoiceUploadBytes {
		return VoiceSlotView{}, errors.New("Voice file exceeds 30 MiB limit")
	}
	ext := strings.ToLower(filepath.Ext(origFilename))
	if !allowedVoiceExts[ext] {
		return VoiceSlotView{}, fmt.Errorf("Unsupported audio format %q (use wav, flac, mp3, m4a, ogg, opus, aac, webm)", ext)
	}
	if err := os.MkdirAll(a.voicesDir(), 0700); err != nil {
		return VoiceSlotView{}, err
	}
	a.removeSlotFiles(slotID)
	filename := slotID + ext
	target := filepath.Join(a.voicesDir(), filename)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return VoiceSlotView{}, err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return VoiceSlotView{}, err
	}
	records := a.loadSlotRecords()
	rec := records[slotID]
	cleanName := strings.TrimSpace(name)
	if len([]rune(cleanName)) > 40 {
		cleanName = string([]rune(cleanName)[:40])
	}
	if cleanName != "" {
		rec.Name = cleanName
	} else if rec.Name == "" {
		stem := strings.TrimSuffix(filepath.Base(origFilename), filepath.Ext(origFilename))
		if len([]rune(stem)) > 40 {
			stem = string([]rune(stem)[:40])
		}
		rec.Name = stem
	}
	rec.Filename = filename
	rec.Bytes = int64(len(data))
	rec.UpdatedAt = time.Now().Unix()
	records[slotID] = rec
	if err := a.saveSlotRecords(records); err != nil {
		return VoiceSlotView{}, err
	}
	// If no active slot is currently ready, automatically select this slot.
	a.mu.Lock()
	cfg := a.cfg
	changed := false
	if cfg.VoiceMode != "design" {
		if cfg.ActiveVoiceSlot == "" {
			cfg.ActiveVoiceSlot = slotID
			changed = true
		} else if _, _, err := a.slotAudioPath(cfg.ActiveVoiceSlot); err != nil {
			cfg.ActiveVoiceSlot = slotID
			changed = true
		}
	}
	if changed {
		a.cfg = cfg
	}
	activeSlot := a.cfg.ActiveVoiceSlot
	voiceMode := a.cfg.VoiceMode
	a.mu.Unlock()
	if changed {
		_ = atomicJSON(filepath.Join(a.data, "config.json"), cfg)
	}
	return VoiceSlotView{
		ID:        slotID,
		Name:      rec.Name,
		Filename:  rec.Filename,
		Ready:     true,
		Bytes:     rec.Bytes,
		UpdatedAt: rec.UpdatedAt,
		Active:    voiceMode != "design" && activeSlot == slotID,
	}, nil
}

func (a *App) registerVoicePath(slotID, sourcePath, name string) (VoiceSlotView, error) {
	clean := strings.Trim(strings.TrimSpace(sourcePath), `"`)
	if clean == "" || !exists(clean) {
		return VoiceSlotView{}, errors.New("Source audio file was not found")
	}
	st, err := os.Stat(clean)
	if err != nil {
		return VoiceSlotView{}, err
	}
	if st.Size() > maxVoiceUploadBytes {
		return VoiceSlotView{}, errors.New("Voice file exceeds 30 MiB limit")
	}
	data, err := os.ReadFile(clean)
	if err != nil {
		return VoiceSlotView{}, err
	}
	return a.registerVoiceBytes(slotID, filepath.Base(clean), data, name)
}

func (a *App) renameVoiceSlot(slotID, name string) error {
	if !validSlotID(slotID) {
		return errors.New("Invalid voice slot ID")
	}
	clean := strings.TrimSpace(name)
	if len([]rune(clean)) > 40 {
		return errors.New("Display name must be 40 characters or fewer")
	}
	records := a.loadSlotRecords()
	rec := records[slotID]
	rec.Name = clean
	if rec.Filename == "" && rec.Name == "" {
		delete(records, slotID)
	} else {
		records[slotID] = rec
	}
	return a.saveSlotRecords(records)
}

func (a *App) deleteVoiceSlot(slotID string) error {
	if !validSlotID(slotID) {
		return errors.New("Invalid voice slot ID")
	}
	a.removeSlotFiles(slotID)
	records := a.loadSlotRecords()
	delete(records, slotID)
	if err := a.saveSlotRecords(records); err != nil {
		return err
	}
	// If the deleted slot was active, fall back to the first remaining ready slot.
	a.mu.Lock()
	cfg := a.cfg
	changed := false
	if cfg.ActiveVoiceSlot == slotID {
		next := ""
		for _, id := range voiceSlotIDs {
			if r, ok := records[id]; ok && r.Filename != "" && exists(filepath.Join(a.voicesDir(), r.Filename)) {
				next = id
				break
			}
		}
		cfg.ActiveVoiceSlot = next
		a.cfg = cfg
		changed = true
	}
	a.mu.Unlock()
	if changed {
		_ = atomicJSON(filepath.Join(a.data, "config.json"), cfg)
	}
	return nil
}

func (a *App) loadCustomVoiceAliases() map[string]string {
	out := map[string]string{}
	aliasPath := filepath.Join(a.voicesDir(), "voices.json")
	b, err := os.ReadFile(aliasPath)
	if err != nil {
		return out
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return out
	}
	for k, v := range raw {
		switch tv := v.(type) {
		case string:
			p := tv
			if !filepath.IsAbs(p) {
				p = filepath.Join(a.voicesDir(), p)
			}
			if exists(p) {
				out[strings.TrimSpace(k)] = p
			}
		case map[string]any:
			if rw, ok := tv["ref_wav"].(string); ok && strings.TrimSpace(rw) != "" {
				p := rw
				if !filepath.IsAbs(p) {
					p = filepath.Join(a.voicesDir(), p)
				}
				if exists(p) {
					out[strings.TrimSpace(k)] = p
				}
			}
		}
	}
	return out
}

func isNoRefVoiceID(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none", "no_ref", "no-ref", "null", "text-only":
		return true
	}
	return false
}

func (a *App) resolveVoiceForAPI(requested string, cfg Config) (ResolvedVoice, error) {
	req := strings.TrimSpace(requested)
	if req != "" && isNoRefVoiceID(req) {
		return ResolvedVoice{VoiceID: "none", NoRef: true}, nil
	}
	records := a.loadSlotRecords()
	// 1. Direct slot ID match (V-01..V-10 or slot_01..slot_10).
	if slotID := normalizeSlotID(req); slotID != "" {
		if rec, ok := records[slotID]; ok && rec.Filename != "" {
			full := filepath.Join(a.voicesDir(), rec.Filename)
			if exists(full) {
				return ResolvedVoice{VoiceID: slotID, Reference: full}, nil
			}
		}
		if !cfg.APIFallbackVoice {
			return ResolvedVoice{}, fmt.Errorf("Voice slot %s is empty.", slotID)
		}
	}
	// 2. Match by slot display name.
	if req != "" {
		for _, id := range voiceSlotIDs {
			rec := records[id]
			if rec.Filename != "" && rec.Name != "" && strings.EqualFold(rec.Name, req) {
				full := filepath.Join(a.voicesDir(), rec.Filename)
				if exists(full) {
					return ResolvedVoice{VoiceID: id, Reference: full}, nil
				}
			}
		}
	}
	// 3. Match custom voices.json alias or loose file in data/voices/.
	if req != "" {
		aliases := a.loadCustomVoiceAliases()
		if p, ok := aliases[req]; ok {
			return ResolvedVoice{VoiceID: req, Reference: p}, nil
		}
		if !strings.ContainsAny(req, `/\`) {
			for ext := range allowedVoiceExts {
				cand := filepath.Join(a.voicesDir(), req+ext)
				if exists(cand) {
					return ResolvedVoice{VoiceID: req, Reference: cand}, nil
				}
			}
		}
	}
	// 4. Default / fallback to active UI selection.
	if req == "" || cfg.APIFallbackVoice {
		if cfg.VoiceMode == "design" {
			return ResolvedVoice{VoiceID: "none", NoRef: true}, nil
		}
		if cfg.ActiveVoiceSlot != "" {
			if rec, ok := records[cfg.ActiveVoiceSlot]; ok && rec.Filename != "" {
				full := filepath.Join(a.voicesDir(), rec.Filename)
				if exists(full) {
					return ResolvedVoice{VoiceID: cfg.ActiveVoiceSlot, Reference: full}, nil
				}
			}
		}
		for _, id := range voiceSlotIDs {
			if rec, ok := records[id]; ok && rec.Filename != "" {
				full := filepath.Join(a.voicesDir(), rec.Filename)
				if exists(full) {
					return ResolvedVoice{VoiceID: id, Reference: full}, nil
				}
			}
		}
		return ResolvedVoice{VoiceID: "none", NoRef: true}, nil
	}
	return ResolvedVoice{}, fmt.Errorf("Unknown voice %q. Register a voice slot (V-01..V-10) or enable voice fallback.", req)
}

func detectLANIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			s := v4.String()
			if !seen[s] {
				seen[s] = true
				ips = append(ips, s)
			}
		}
	}
	sort.Strings(ips)
	return ips
}

func audioMimeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".m4a", ".aac":
		return "audio/mp4"
	case ".webm":
		return "audio/webm"
	default:
		return "application/octet-stream"
	}
}
