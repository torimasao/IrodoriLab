# Irodori Lab v0.4.2

**Irodori-TTS** をローカル Windows PC で快適に扱うための **10 スロット音声管理 GUI・OpenAI 互換 TTS API サーバー** に加え、**CODE27 × LINE 連携機能（自発会話・双方向チャット・画像解析・スタンプ反応・グループチャット）** を統合したオールインワンツールです。

- **音声合成・Codie TTS 連携**：`speech.cpp`（Vulkan / 内蔵 Radeon・ミニ PC 対応）と PyTorch（NVIDIA CUDA Graph 対応）のデュアルエンジンで、Codie（CODE27 1.6.0）や OpenAI 互換クライアントへ自然な日本語音声を提供します。
- **CODE27 × LINE 連携（タブ 4 / v0.4.2）**
  - **多彩なランダム自発会話**：Open-Meteo の天気・傘アラートに加え、**興味キーワード別の最新情報**・グルメ/エンタメ等の軽いトレンド・時間帯別の気遣い・趣味雑談・季節/曜日の小話を連続回避付きで織り交ぜて話しかけます（月間 190 通の安全ガード付き）。
  - **画像添付解析・双方向 1 対 1・スタンプ反応・グループチャット**：LINE から送られた写真（高解像度でも 1 MiB 以内に自動リサイズ圧縮）やスタンプにキャラが返信可能。グループチャットでは**メンションなし応答 ON/OFF**と**グループ自発会話 ON/OFF**にも対応（いずれも `retention: "none"` で記憶汚染を防止）。
  - **単体 6 桁ペアリング＋安全分離ポート**：CODE27 本体との直接ペアリング・Windows DPAPI 暗号化・Webhook 専用ポート `18091` 完全分離に対応。**Tailscale Funnel** だけで独自ドメイン不要ですぐ開通できます。

> Python・PyTorch・Irodori-TTS 本体・`speech.cpp`・`ffmpeg`・モデル重みは同梱していません。  
> 音声合成の導入手順は **[SETUP.md](SETUP.md)**、LINE 連携の導入手順は **[LINE_SETUP.md](LINE_SETUP.md)** をご覧ください。

## ダウンロード（Windows 64bit）

1. Releases から最新の `IrodoriLab-v0.4.2-win64.zip` をダウンロードして展開します。
2. **[SETUP.md](SETUP.md)**（TTS 導入）および **[LINE_SETUP.md](LINE_SETUP.md)**（LINE 連携・Tailscale Funnel）に沿って設定し、`IrodoriLab.exe` を起動します。

---

## 主な機能

### 1. 音声合成（Irodori-TTS / 10 スロット / OpenAI 互換 API）
- **デュアル推論エンジン対応（画面から切替可能）**
  - **`speech.cpp` モード（Python 不要）**：[nyosegawa/speech.cpp](https://github.com/nyosegawa/speech.cpp) の Windows Vulkan 版を管理。AMD 内蔵 Radeon GPU やミニ PC で動作し、`ffmpeg.exe` 連携による CODE27 向け `opus` 自動変換にも対応。
  - **PyTorch モード（NVIDIA CUDA 向け）**：非量子化 CUDA `bf16` モデルの省 VRAM ロード＋CUDA Graph 自動高速化。
- **10 スロット音声管理（`V-01`〜`V-10`）**＆語尾崩れ対策（`duration_scale`、既定 `0.85`）。
- **OpenAI 互換 TTS API サーバー**：`GET /health`、`GET /v1/models`、`GET /v1/audio/voices`、`POST /v1/audio/speech`（`wav` / `mp3` / `opus` / `flac` / `pcm`）。

### 2. CODE27 × LINE 連携（v0.4.2）
- **CODE27 本体との単体 6 桁ペアリング**：タブ 4 から CODE27 本体の URL と 6 桁コードだけで直接ペアリングでき、署名鍵は外部ツール不要で安全に保存されます。
- **自発会話スケジューラ＆バラエティ制御**：8:00〜23:00 の間に 1 日 6 回（設定可）、20 分以上過ぎた過去枠は自動スキップして起動直後の連投を防止。興味キーワード最新情報・軽いトレンド・天気・気遣い・趣味雑談・季節の小話を直近履歴と重複しないようローテーション。
- **画像添付解析＋グループ 2 設定**：LINE Data API から画像を取得し、1 MiB 超過時は Go 標準ライブラリのみで自動リサイズ＆JPEG 圧縮して CODE27 へ送信。グループチャットでは「メンションなし応答 ON/OFF」と「グループ自発会話 ON/OFF」を切り替え可能（常に `retention: "none"` 固定で記憶汚染を防止）。
- **ポート完全分離＆DPAPI 保護**：LINE チャネル秘密情報と CODE27 ペアリング鍵は `data\line\vault.bin` に Windows DPAPI で暗号化保存。Webhook ポート（既定 `18091`）は `/line/webhook` と `/healthz` のみ受け付け、管理 UI や TTS API を外部に公開しません。

- **タスクトレイ常駐（Windows）**
  - ブラウザーを閉じても OpenAI API サーバーおよび LINE 自発会話／Webhook サーバーはバックグラウンドで稼働し続け、タスクトレイのアイコンからいつでも画面を開き直せます。
  - エクスプローラーの再起動やスリープ復帰時にトレイアイコンが消えてしまった場合も定期ヘルスチェックとイベント監視で自動復旧します。万が一見当たらない場合でも `IrodoriLab.exe` を再度起動すると、既存プロセスの管理画面をブラウザで開き直しトレイアイコンも復元します。

---

## 実機検証の目安（TTS 生成）

### パターン A：`speech.cpp` ＋ 内蔵 Radeon GPU（Vulkan）
- 環境：AMD Ryzen 7 5800H 内蔵 Radeon Graphics（Vega 8 / `Vulkan1`）・`irodori-tts-mf:q4_k`（0.86 GB）
- NVIDIA RTX 側 VRAM 消費：**0 MB**（共有メモリのみで完結）
- 生成速度：短い発話 約 **2.4〜4.5 秒** / 通常の 1 文 約 **5.4 秒** / CODE27 `opus` 実会話で動作確認済み

### パターン B：PyTorch ＋ NVIDIA CUDA（単体利用）
- 環境：RTX 3070 Laptop（VRAM 8GB）・`Aratako/Irodori-TTS-v4.1-Small-MF`（`bf16`・CUDA Graph ON）
- モデル常駐 VRAM：約 **2.0 GB** / 推論ピーク VRAM：約 **2.9 GB**
- 生成速度（6.52 秒音声）：初回 約 **5.5 秒** / 2回目以降（Graph 再利用）約 **0.66 秒（RTF 0.10）**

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

- 本アプリのコード（ラッパー・UI・API 統合・CUDA Graph アダプター・`speech.cpp` 連携・CODE27 LINE 連携）は [MIT License](LICENSE) で公開しています。
- OpenAI 互換音声エンコードおよび長文分割処理の一部は Aratako 氏による [Irodori-TTS-Server](https://github.com/Aratako/Irodori-TTS-Server)（[MIT License](licenses/Irodori-TTS-Server-LICENSE.txt)）を参考にしています。
- 推論本体 [Irodori-TTS](https://github.com/Aratako/Irodori-TTS)、[speech.cpp](https://github.com/nyosegawa/speech.cpp)、[FFmpeg](https://ffmpeg.org/) および各種モデル重み・コーデックは同梱しておらず、それぞれの配布元ライセンス・利用規約が適用されます。
- 本アプリは非公式の独立ツールです。
