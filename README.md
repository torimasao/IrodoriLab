# Irodori Lab v0.2.0

**Irodori-TTS** をローカル Windows PC で快適に扱うための **10 スロット音声管理 GUI ＆ OpenAI 互換 TTS API サーバー** です。  
Codie（CODE27 1.6.0）をはじめとする OpenAI 互換クライアント（`POST /v1/audio/speech`）から、自然な日本語イントネーションの音声合成を利用できます。

> Python・PyTorch・Irodori-TTS 本体・モデル重みは同梱していません。  
> 導入手順は **[SETUP.md](SETUP.md)** をご覧ください。

## ダウンロード（Windows 64bit）

1. [Releases](https://github.com/torimasao/IrodoriLab/releases) から最新の `IrodoriLab-v0.2.0-win64.zip` をダウンロードして展開します。
2. **[SETUP.md](SETUP.md)** の手順に沿って Python / Irodori-TTS を準備し、`IrodoriLab.exe` を起動します。

---

## 主な機能

- **10 スロット音声管理（`V-01`〜`V-10`）**
  - 参照音声（WAV / MP3 / FLAC 等）の登録・表示名編集・元音声再生・試聴・適用・削除を画面から操作可能。
  - 「参照なし（Voice Design + Caption）」モードにも対応。
- **OpenAI 互換 TTS API サーバー（管理 UI とポート分離）**
  - 対応エンドポイント：`GET /health`、`GET /v1/models`、`GET /v1/audio/voices`、`POST /v1/audio/speech`
  - 対応フォーマット：`wav` / `mp3` / `opus` / `flac` / `pcm`（`soundfile` により追加の `ffmpeg` なしで `mp3` 等に対応）
  - 句読点ベースの長文自動分割・話速（`speed`）・順番待ちキュー・任意 Bearer API キー認証・LAN 待ち受け（`0.0.0.0`）・ブラウザ終了後の常駐に対応。
  - 未知のモデル名／音声 ID を現在の設定モデル＆適用中スロットへ自動フォールバック可能（Codie 等の外部クライアント接続がスムーズ）。
- **CUDA Graph 高速化 ＆ 省 VRAM ロード**
  - 非量子化 CUDA `bf16` モデルを CPU 上で事前キャストしてから GPU 転送することで、ロード時の VRAM スパイクを抑制。
  - `irodori_tts` の `get_timestep_embedding` をディスク未改変のままメモリ上で CUDA Graph 対応化し、キャプチャ失敗時も安全に通常推論へフォールバック。
- **タスクトレイ常駐（Windows）**
  - ブラウザーを閉じてもバックグラウンドで API サーバーを稼働させ続け、タスクトレイのアイコン左クリックでいつでも管理画面を再表示できます。右クリックメニューから VRAM 解放・アプリ終了も可能です。
- **文末スマート分割 ＆ 発話の長さ補正による語尾崩れ対策**
  - 複数文を句点（`。！？`）ごとに自動分割して自然な間を挟んで連結し、さらに画面から **「発話の長さ補正（`duration_scale`、既定 `0.85`）」** を調整できるため、参照音声の長い間による語尾の音崩れ・幻覚音を抑えられます。

---

## 実機検証の目安（RTX 3070 Laptop / VRAM 8GB）

- 構成：`Aratako/Irodori-TTS-v4.1-Small-MF`（非量子化 `bf16`・CUDA・CUDA Graph ON）
- モデル常駐 VRAM：約 **2.0 GB** / 推論ピーク VRAM：約 **2.9 GB**（CUDA Graph 追加予約 約 104 MiB）
- 生成速度（6.52 秒の日本語音声）：
  - 初回（Graph 記録・数値検証込み）：約 **5.5 秒**
  - 2回目以降（Graph 再利用）：約 **0.66 秒（RTF 0.10）**

> 他の GPU 常駐アプリと併用する場合は VRAM 8GB 環境だと厳しくなるため、**12GB 以上の GPU** または **別 PC 上で LAN 向け API サーバーとして動かす構成** を推奨します。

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

- 本アプリのコード（ラッパー・UI・API 統合・CUDA Graph アダプター）は [MIT License](LICENSE) で公開しています。
- OpenAI 互換音声エンコードおよび長文分割処理の一部は Aratako 氏による [Irodori-TTS-Server](https://github.com/Aratako/Irodori-TTS-Server)（[MIT License](licenses/Irodori-TTS-Server-LICENSE.txt)）を参考にしています。
- 推論本体 [Irodori-TTS](https://github.com/Aratako/Irodori-TTS) および各種モデル重み・コーデックは同梱しておらず、それぞれの配布元ライセンス・利用規約が適用されます。
- 本アプリは非公式の独立ツールです。
