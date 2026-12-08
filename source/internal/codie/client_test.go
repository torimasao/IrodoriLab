package codie

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSignatureAndPairFlow(t *testing.T) {
	sig := Signature("POST", "/v1/api/data/user/chat/turns", "1700000000", "nonce-1", "json", "abc", "user-1", "sec-1")
	if len(sig) != 64 {
		t.Fatalf("unexpected signature length: %d", len(sig))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case Prefix + "/auth/bootstrap":
			_, _ = w.Write([]byte(`{"success":true,"data":{"user_id":"user-123","device_logged_in":true}}`))
		case Prefix + "/auth/pair/request":
			_, _ = w.Write([]byte(`{"success":true,"data":{"challenge_id":"chal-999"}}`))
		case Prefix + "/auth/pair/confirm":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["challenge_id"] != "chal-999" || req["pairing_code"] != "654321" || req["auth_scope"] != "permanent" {
				t.Fatalf("unexpected confirm body: %+v", req)
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"local_secret":"sec-abc","local_session_id":"sess-1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, Credentials{})
	uid, chal, err := c.PairBegin(context.Background())
	if err != nil {
		t.Fatalf("PairBegin failed: %v", err)
	}
	if uid != "user-123" || chal != "chal-999" {
		t.Fatalf("unexpected pair begin: uid=%s chal=%s", uid, chal)
	}
	cred, err := c.PairConfirm(context.Background(), uid, chal, "654321")
	if err != nil {
		t.Fatalf("PairConfirm failed: %v", err)
	}
	if cred.UserID != "user-123" || cred.Secret != "sec-abc" || cred.Session != "sess-1" {
		t.Fatalf("unexpected cred: %+v", cred)
	}
}

func TestTurnAndPublishRemark(t *testing.T) {
	backendState := "Idle"
	remarkSaved := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Local-Sig") == "" || r.Header.Get("X-Local-User-Id") != "u1" {
			http.Error(w, `{"success":false,"code":"UNAUTHORIZED","message":"missing sig"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case Prefix + "/data/user/character/list":
			_, _ = w.Write([]byte(`{"success":true,"data":[{"slot_number":1,"cloud_id":"char-1"}]}`))
		case Prefix + "/data/user/ai/backend":
			_, _ = w.Write([]byte(`{"success":true,"data":{"active_state":"` + backendState + `"}}`))
		case Prefix + "/data/user/chat/turns":
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"turn-1","state":"completed","assistant_text":"やっほー！"}}`))
		case Prefix + "/data/user/agent/results":
			var body struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			remarkSaved = body.Text
			_, _ = w.Write([]byte(`{"success":true,"data":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, Credentials{UserID: "u1", Secret: "s1"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	turn, err := c.StartTurn(ctx, "hello", nil, "none", "full", false)
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	turn, err = c.WaitTurn(ctx, turn, nil)
	if err != nil || turn.Text != "やっほー！" {
		t.Fatalf("WaitTurn unexpected: turn=%+v err=%v", turn, err)
	}

	scope, err := c.ChatScope(ctx)
	if err != nil {
		t.Fatalf("ChatScope failed: %v", err)
	}
	if err := c.PublishRemark(ctx, scope, "おやすみ"); err != nil {
		t.Fatalf("PublishRemark failed: %v", err)
	}
	if remarkSaved != "おやすみ" {
		t.Fatalf("remark not saved: %q", remarkSaved)
	}

	backendState = "Busy"
	if err := c.PublishRemark(ctx, scope, "だめなとき"); err == nil || !strings.Contains(err.Error(), "idle") {
		t.Fatalf("expected non-idle error, got %v", err)
	}
}

func TestStartTurnImageMultipart(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 20, G: 180, B: 90, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()

	var (
		gotMode   string
		gotHash   string
		gotReq    string
		gotImg    []byte
		gotCType  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case Prefix + "/data/user/slot":
			_, _ = w.Write([]byte(`{"success":true,"data":{"slot_number":1}}`))
		case Prefix + "/data/user/chat/turns":
			gotMode = r.Header.Get("X-Local-Payload-Mode")
			gotHash = r.Header.Get("X-Local-Body-Hash")
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				t.Fatalf("ParseMultipartForm: %v", err)
			}
			gotReq = r.FormValue("request")
			fh := r.MultipartForm.File["image"][0]
			gotCType = fh.Header.Get("Content-Type")
			f, err := fh.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			gotImg, _ = io.ReadAll(f)
			_, _ = w.Write([]byte(`{"success":true,"data":{"turn_id":"img-1","state":"completed","assistant_text":"きれいな緑だね！"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, Credentials{UserID: "u1", Secret: "s1"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	turn, err := c.StartTurn(ctx, "この画像どう？", pngBytes, "none", "full", false)
	if err != nil {
		t.Fatalf("StartTurn image failed: %v", err)
	}
	if turn.Text != "きれいな緑だね！" {
		t.Fatalf("unexpected text: %q", turn.Text)
	}
	if gotMode != "multipart" || gotHash != "UNSIGNED-PAYLOAD" {
		t.Fatalf("unexpected multipart signing headers mode=%q hash=%q", gotMode, gotHash)
	}
	if gotCType != "image/png" || !bytes.Equal(gotImg, pngBytes) {
		t.Fatalf("image part mismatch ctype=%q len=%d want=%d", gotCType, len(gotImg), len(pngBytes))
	}
	var reqMap map[string]any
	if err := json.Unmarshal([]byte(gotReq), &reqMap); err != nil {
		t.Fatal(err)
	}
	inp := reqMap["input"].(map[string]any)
	if inp["type"] != "image_text" || inp["text"] != "この画像どう？" {
		t.Fatalf("unexpected input field: %+v", inp)
	}

	// Oversized image > 1 MiB must be rejected.
	tooBig := make([]byte, (1<<20)+10)
	if _, err := c.StartTurn(ctx, "big", tooBig, "none", "full", false); err == nil {
		t.Fatal("expected error for oversized image")
	}
}
