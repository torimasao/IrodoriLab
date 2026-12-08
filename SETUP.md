# Irodori Lab v0.4.2 セットアップ説明書（Windows 向け）

Irodori Lab は、**Python・PyTorch・Irodori-TTS 本体・`speech.cpp`・`ffmpeg`・モデル重みを同梱していません**。  
ご利用の PC に合わせて、以下の **2 つの導入方式のどちらか** を選んでセットアップしてください。

| 導入方式 | おすすめの環境 | メリット |
| --- | --- | --- |
| **方式 A：`speech.cpp`（Vulkan / 内蔵 GPU）** | AMD 内蔵 Radeon 搭載 PC・ミニ PC（SER5 等）・NVIDIA GPU を他アプリで使いたいデュアル GPU ノート | **Python / CUDA 不要・導入が簡単**、モデル 0.86 GB〜、メイン GPU の VRAM を消費しない |
| **方式 B：PyTorch（NVIDIA CUDA）** | VRAM 8GB〜12GB 以上の NVIDIA GPU 単体運用 | CUDA Graph により 2 回目以降 **0.6 秒台** の超高速生成が可能 |

---

## 方式 A：`speech.cpp`（Vulkan / 内蔵 Radeon・Python 不要）で導入する

### A-1. `speech.cpp`（Windows Vulkan 版）をダウンロード
1. [nyosegawa/speech.cpp Releases](https://github.com/nyosegawa/speech.cpp/releases) を開きます。
2. 最新リリースの **`speech-*-windows-x64-vulkan.zip`** をダウンロードします。
3. わかりやすいフォルダー（例：`C:\Tools\speech.cpp`）へ展開し、`speech.exe` と `speech.dll` が同じフォルダーにあることを確認します。

### A-2. `ffmpeg.exe` を準備する（CODE27 連携・MP3 参照音声を使う場合に推奨）
CODE27 は OpenAI 互換 TTS へ **`opus` 形式** を要求します。`speech.cpp` 本体は `wav` / `pcm` のみ対応のため、Irodori Lab が裏側で `ffmpeg.exe` を使って自動変換します（また、スロットに MP3 / M4A 音声を登録した際の自動 WAV 変換にも使います）。

- `winget` で導入する場合（PowerShell）：
  ```powershell
  winget install --id Gyan.FFmpeg -e
  ```
- または [gyan.dev FFmpeg Builds](https://www.gyan.dev/ffmpeg/builds/) から `ffmpeg-release-essentials.zip` をダウンロードし、`bin\ffmpeg.exe` を配置します。
- すでに PATH に通っている場合は、Irodori Lab 側の `ffmpeg.exe` 欄は空欄のままでも自動検出されます。

### A-3. Irodori Lab で設定して診断する
1. `IrodoriLab.exe` を起動し、上部の **「3. 実行環境・モデル設定」** タブを開きます。
2. **「使用する推論エンジン」** で **`speech.cpp（Vulkan 内蔵 GPU / CPU・Python 不要・軽量）`** を選択します。
3. **`speech.exe` 実行ファイル** の「ファイルを選択」から A-1 の `speech.exe` を指定します。
4. 必要に応じて **`ffmpeg.exe` 実行ファイル** も指定します（PATH に通っていれば空欄可）。
5. **「デバイス一覧を取得」** ボタンを押し、使用する GPU を選択します：
   - ミニ PC / 内蔵 GPU のみの環境：`Vulkan0`（または `auto`）
   - **RTX ＋ 内蔵 Radeon のデュアル GPU ノート PC**：一覧から **`AMD Radeon(TM) Graphics` 側のデバイス（例：`Vulkan1`）** を選ぶと、RTX の VRAM を消費せず安定動作します。
6. **「音声モデル / 量子化（GGUF）」** を選択します：
   - 内蔵 GPU・会話レスポンス重視：**`irodori-tts-mf:q4_k`**（0.86 GB・推奨）
   - 音質重視：**`irodori-tts-mf:q8_0`**（1.21 GB）または **`irodori-tts-mf`**（F16・1.92 GB）
7. **「設定を保存」** → **「環境を診断」** を押し、`Vulkan: 利用可能`・`対応音声形式: wav, pcm, opus, mp3, flac` 等が出れば準備完了です。
   - 初回のモデル取得は「選択モデルを事前ダウンロード」ボタンから事前に済ませておけます（未実行でも初回生成時に自動取得されます）。

---

## 方式 B：PyTorch（NVIDIA CUDA 12.8）で導入する

### B-0. 推奨スペック
- **GPU**: NVIDIA GPU（CUDA 12.8 対応）
  - 単体利用なら **VRAM 8 GB 以上**、他の 3D アプリ等と同時稼働する場合は **12 GB 以上** 推奨。
- **ディスク空き容量**: 10〜15 GB 以上

### B-1. Git / uv をインストール
PowerShell で以下を実行し、完了後に PowerShell を開き直します（導入済みならスキップ）。

```powershell
winget install --id Git.Git -e
powershell -ExecutionPolicy ByPass -c "irm https://astral.sh/uv/install.ps1 | iex"
```

### B-2. Irodori-TTS と仮想環境を作成
```powershell
mkdir C:\irodori
cd C:\irodori

git clone https://github.com/Aratako/Irodori-TTS.git
cd C:\irodori\Irodori-TTS

uv venv --python 3.11 .venv
uv pip install --python .\.venv\Scripts\python.exe torch==2.10.0 torchaudio==2.10.0 --index-url https://download.pytorch.org/whl/cu128
uv pip install --python .\.venv\Scripts\python.exe -e . soundfile
```

> CPU のみの場合は `--index-url https://download.pytorch.org/whl/cpu` に変更してください。  
> 実行時量子化プリセットを使う場合は追加で `uv pip install --python .\.venv\Scripts\python.exe "torchao>=0.16.0,<0.17.0"` を実行してください。

### B-3. Irodori Lab で設定して診断する
1. `IrodoriLab.exe` を起動し、**「3. 実行環境・モデル設定」** タブで **「使用する推論エンジン」** を **`PyTorch（CUDA / CPU・従来方式）`** にします。
2. 各欄を設定します：
   - **Python 実行ファイル (`python.exe`)**: `C:\irodori\Irodori-TTS\.venv\Scripts\python.exe`
   - **Irodori-TTS ソースフォルダー**: 通常は**空欄で OK**（直接指定する場合は `C:\irodori\Irodori-TTS` フォルダー）
   - **Hugging Face キャッシュ (`HF_HOME`)**: 既定の `data\hf-cache` のままで OK
   - **不足モデルの Hugging Face ダウンロードを許可する**: 初回は ON
3. **「設定を保存」** → **「環境を診断」** で `CUDA: 利用可能`・`互換API: 検出` を確認します。

---

## 共通ステップ 1：ボイス（10 スロット）に参照音声を登録して試聴する

1. 上部の **「1. ボイス（10スロット）」** タブを開きます。
2. 右側の **`V-01`〜`V-10`** の中から登録したいスロットをクリックします。
3. **「表示名」**（例：`あかり`）を入力して **「保存」** し、**「音声ファイルを選択」** から明瞭な参照音声（WAV / MP3 / FLAC 等、5〜15 秒程度推奨）を登録します。
4. 左側の **「試聴（生成して再生）」** ボタンで生成後の自動再生を確認し、問題なければ **「適用」** を押します。
   - 「適用中」になったスロットが OpenAI 互換 API の既定ボイスとして即座に反映されます。
   - 参照音声なしで話し方指定（Caption）だけで喋らせたい場合は「参照なし（Voice Design）」を選んで「適用」します。

---

## 共通ステップ 2：OpenAI 互換 API / Codie（CODE27 1.6.0）と連携する

### 1. Irodori Lab 側の API 設定
1. 上部の **「2. OpenAI API / Codie 連携」** タブを開きます。
2. **「OpenAI 互換 API サーバーを有効にする」** を ON にします。
3. 同じ PC 上のアプリから使う場合は `127.0.0.1`、**LAN 内の Codie 端末から接続する場合は `0.0.0.0`** を選択します。
4. LAN 公開する場合は **「API キー」** を「自動生成」などで設定することを推奨します。
5. **「API 設定を保存・適用」** を押し、**「/v1/audio/speech 疎通テスト」** で成功することを確認します。

### 2. Windows ファイアウォール許可（LAN 内の Codie 端末から接続する場合）
管理者権限の PowerShell でポート（既定 `8088`）のプライベートネットワーク受信を許可します：

```powershell
New-NetFirewallRule -DisplayName "Irodori Lab OpenAI TTS API (8088)" -Direction Inbound -Protocol TCP -LocalPort 8088 -RemoteAddress LocalSubnet -Profile Private -Action Allow
```

### 3. Codie（CODE27）側の設定
Irodori Lab の「Codie（CODE27）接続設定ガイド」に表示される値をそのまま入力します：

1. **アカウント追加（`custom_openai_compatible`）**
   - **ベース URL**: `http://<このPCのLAN IP>:8088/v1`（画面の「コピー」ボタンで取得）
   - **API キー**: Irodori Lab で設定した API キー（未設定の場合は任意のダミー文字列）
   - **能力（Capability）**: `tts` を有効化して接続テストを実行
2. **モデル設定 → 音声合成モデル**
   - **アカウント**: 上で作成したアカウント
   - **API 形式**: `openai_audio_speech`
   - **モデル**: `irodori-tts`
   - **音声**: 登録したスロット ID（例：`V-01`）
     - ※ Irodori Lab 側で「未登録の音声 ID が来た場合は『適用中』スロットで代替する」が ON になっていれば、Codie 側で別の音声名が入っていても Irodori Lab で「適用中」にしている声で再生されます。

---

## 共通ステップ 3：CODE27 × LINE 連携（自発会話・双方向チャット）を使う（v0.4.2）

Irodori Lab v0.4.2 では、上部の **「4. LINE 連携（自発会話・チャット）」** タブから、LINE 公式アカウント経由でのキャラクターとのチャット（1対1・スタンプ・グループ）および 1 日 6 回の自発会話を利用できます。

- **Tailscale Funnel 前提の分かりやすい手順書** を同梱の **[LINE_SETUP.md](LINE_SETUP.md)** にまとめています。
- 自発会話のみであれば追加のネットワーク設定は不要です。双方向チャットも **Tailscale Funnel** を使えば独自ドメインやルーターのポート開放なし・無料で開通できます。

---

## よくあるトラブルと対処法

- **`speech.cpp` モードで CODE27 から `opus` エラーが出る**:
  - `speech.cpp` は `wav`/`pcm` のみ対応のため、Irodori Lab が `ffmpeg.exe` を使って `opus` へ変換します。設定タブの **`ffmpeg.exe` 実行ファイル** を指定して「環境を診断」で `対応音声形式: ..., opus` になっているか確認してください。
- **デュアル GPU ノート PC で `speech.cpp` が起動しない・遅い**:
  - `auto` や `Vulkan0`（NVIDIA 側）ではなく、設定タブで「デバイス一覧を取得」を押して **内蔵 Radeon 側（例：`Vulkan1`）** を選んで保存してください。
- **初回生成に時間がかかる**:
  - 初回のみモデル読み込み（および Vulkan シェーダー生成 / CUDA Graph 記録）が行われます。2 回目以降はモデル常駐により大幅に高速化します。
- **音声の最後の方が崩れる・余計な音（ノイズや幻覚音）が入る**:
  - **「1. ボイス（10スロット）」タブの「発話の長さ補正（語尾崩れ対策）」** スライダーを `0.80〜0.85` 付近（既定 `0.85`）に下げて「試聴」→「適用」すると大きく改善します。早口すぎる場合は `0.90〜1.00` へ微調整してください。
- **ブラウザーを閉じた後に設定画面をもう一度開きたい**:
  - Irodori Lab は Windows の **タスクトレイに常駐** しています。タスクバー右下の `I` アイコンを**左クリック**すると管理画面を再度開けます。**右クリック**メニューから「管理画面を開く」「エンジン終了 / VRAM 解放」「終了」も操作できます。
  - タスクトレイアイコンは自動復旧機能を備えていますが、もしオーバーフロー（`^`）に隠れて見つからない場合でも、`IrodoriLab.exe` を再度開くだけで稼働中の管理画面をブラウザで開き直しトレイアイコンも復元します。
- **Codie 端末から接続テストが通らない**:
  - 待ち受け範囲が `0.0.0.0` になっているか、PC と Codie 端末が同じ LAN（Wi-Fi）にいるか、Windows ファイアウォール許可が入っているか確認してください。
