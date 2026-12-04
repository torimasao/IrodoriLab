# Irodori Lab v0.3.0

**Irodori-TTS** をローカル Windows PC で快適に扱うための **10 スロット音声管理 GUI ＆ OpenAI 互換 TTS API サーバー** です。  
Codie（CODE27 1.6.0）をはじめとする OpenAI 互換クライアント（`POST /v1/audio/speech`）から、自然な日本語イントネーションの音声合成を利用できます。

**v0.3.0 新機能：`speech.cpp`（Vulkan / AMD 内蔵 Radeon・ミニ PC 対応）バックエンドを追加！**
Python 環境や NVIDIA CUDA がなくても、`speech.cpp` を使って **内蔵 GPU（Vulkan）やミニ PC 上で軽量に動作** でき、CODE27 が要求する **`opus` 形式への自動変換** にも対応しました。

> Python・PyTorch・Irodori-TTS 本体・`speech.cpp`・`ffmpeg`・モデル重みは同梱していません。  
> 導入手順は **[SETUP.md](SETUP.md)** をご覧ください。

## ダウンロード（Windows 64bit）

1. [Releases](https://github.com/torimasao/IrodoriLab/releases) から最新の `IrodoriLab-v0.3.0-win64.zip` をダウンロードして展開します。
2. **[SETUP.md](SETUP.md)** の手順に沿って **`speech.cpp`（Vulkan / おすすめ・Python 不要）** または **PyTorch（NVIDIA CUDA）** を準備し、`IrodoriLab.exe` を起動します。

---

## 主な機能

- **デュアル推論エンジン対応（画面から切替可能）**
  - **`speech.cpp` モード（v0.3.0 NEW!）**
    - [nyosegawa/speech.cpp](https://github.com/nyosegawa/speech.cpp)（C++ / ggml）の Windows Vulkan 版をバックエンドとして管理。
    - **Python・PyTorch・CUDA 不要**。AMD 内蔵 Radeon GPU やミニ PC（Beelink SER5 等）で軽快に動作。
    - 画面から `speech.exe devices` を自動取得し、デュアル GPU ノート PC でも **内蔵 Radeon（例：`Vulkan1`）を明示指定** して NVIDIA GPU との VRAM 競合を回避可能。
    - GGUF 量子化モデル（`irodori-tts-mf:q4_k` 0.86 GB / `q8_0` 1.21 GB / `f16` 1.92 GB）の選択・事前ダウンロードに対応。
    - `ffmpeg.exe` 連携により、CODE27 向けの **`opus` / `mp3` / `flac` 自動変換** および 10 スロットの非 WAV 参照音声（MP3/M4A 等）の自動 WAV 化に対応。
  - **PyTorch モード（従来・NVIDIA CUDA 向け）**
    - 非量子化 CUDA `bf16` モデルの省 VRAM ロード＋CUDA Graph 自動高速化（キャプチャ失敗時の安全フォールバック付き）。
- **10 スロット音声管理（`V-01`〜`V-10`）**
  - 参照音声（WAV / MP3 / FLAC 等）の登録・表示名編集・元音声再生・試聴（自動再生）・適用・削除を画面から操作可能（PyTorch / `speech.cpp` 共通）。
  - 「参照なし（Voice Design + Caption）」モードにも対応。
- **OpenAI 互換 TTS API サーバー（管理 UI とポート分離）**
  - 対応エンドポイント：`GET /health`、`GET /v1/models`、`GET /v1/audio/voices`、`POST /v1/audio/speech`
  - 対応フォーマット：`wav` / `mp3` / `opus` / `flac` / `pcm`
  - 句読点ベースの長文自動分割・話速（`speed`）・順番待ちキュー・任意 Bearer API キー認証・LAN 待ち受け（`0.0.0.0`）・ブラウザ終了後の常駐に対応。
  - 未知のモデル名／音声 ID を現在の設定モデル＆適用中スロットへ自動フォールバック可能（Codie 等の外部クライアント接続がスムーズ）。
- **タスクトレイ常駐（Windows）**
  - ブラウザーを閉じてもバックグラウンドで API サーバーを稼働させ続け、タスクトレイのアイコン左クリックでいつでも管理画面を再表示できます。右クリックメニューからエンジン終了・VRAM 解放・アプリ終了も可能です。
- **語尾崩れ対策（`duration_scale`）**
  - 画面から **「発話の長さ補正（`duration_scale`、既定 `0.85`）」** を調整でき、参照音声の長い間による語尾の音崩れ・幻覚音を抑えられます。

---

## 実機検証の目安

### パターン A：`speech.cpp` ＋ 内蔵 Radeon GPU（Vulkan）
- 環境：AMD Ryzen 7 5800H 内蔵 Radeon Graphics（Vega 8 / `Vulkan1`）・`irodori-tts-mf:q4_k`（0.86 GB）
- NVIDIA RTX 側 VRAM 消費：**0 MB**（共有メモリのみで完結）
- 生成速度：
  - 短い発話（5〜11 文字）：約 **2.4〜4.5 秒**（初回音声到達 **約 1.6〜2.1 秒**）
  - 通常の 1 文（34 文字・5.3 秒音声）：約 **5.4 秒**（CPU の約 2.7 倍高速）
  - CODE27 からの `opus` 要求による実会話：タイムアウトせず正常動作を確認済み

### パターン B：PyTorch ＋ NVIDIA CUDA（単体利用）
- 環境：RTX 3070 Laptop（VRAM 8GB）・`Aratako/Irodori-TTS-v4.1-Small-MF`（`bf16`・CUDA Graph ON）
- モデル常駐 VRAM：約 **2.0 GB** / 推論ピーク VRAM：約 **2.9 GB**
- 生成速度（6.52 秒の日本語音声）：初回 約 **5.5 秒** / 2回目以降（Graph 再利用）約 **0.66 秒（RTF 0.10）**

---

## ソースからのビルド方法（Windows）

Go 1.23 以降があれば、同梱の [Build-Windows.cmd](Build-Windows.cmd) または以下で `IrodoriLab.exe` をビルドできます：

```powershell
cd source
$env:GOOS="windows"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w -H windowsgui" -o "..\IrodoriLab.exe" .
```

テスト実行：

```powershell
cd source
go vet ./...
go test -v ./...
```

---

## ライセンスと謝辞

- 本アプリのコード（ラッパー・UI・API 統合・CUDA Graph アダプター・`speech.cpp` 連携）は [MIT License](LICENSE) で公開しています。
- OpenAI 互換音声エンコードおよび長文分割処理の一部は Aratako 氏による [Irodori-TTS-Server](https://github.com/Aratako/Irodori-TTS-Server)（[MIT License](licenses/Irodori-TTS-Server-LICENSE.txt)）を参考にしています。
- 推論本体 [Irodori-TTS](https://github.com/Aratako/Irodori-TTS)、[speech.cpp](https://github.com/nyosegawa/speech.cpp)、[FFmpeg](https://ffmpeg.org/) および各種モデル重み・コーデックは同梱しておらず、それぞれの配布元ライセンス・利用規約が適用されます。
- 本アプリは非公式の独立ツールです。
