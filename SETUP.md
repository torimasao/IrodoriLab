# Irodori Lab セットアップ説明書（Windows 向け）

Irodori Lab は、**Python・PyTorch・Irodori-TTS 本体・モデル重みを同梱していません**。  
この手順書に沿ってご自身の PC へ Irodori-TTS 環境を導入し、Irodori Lab の設定画面にパスを指定して利用します。

---

## 0. 動作環境・推奨スペック

- **OS**: Windows 10 / 11 (64-bit)
- **GPU**: NVIDIA GPU（CUDA 12.8 対応）推奨
  - **VRAM 目安（Small-MF 非量子化・CUDA Graph ON 実測）**:
    - モデル常駐時：約 2.0 GB
    - 推論ピーク時：約 2.9 GB
    - **推奨 VRAM**: 単体利用なら **8 GB 以上**、他の 3D アプリやエンコーダー等と同時稼働する場合は **12 GB 以上** を推奨します。
  - CPU のみでも動作しますが、生成に数十秒以上かかります。
- **ディスク空き容量**: 10〜15 GB 以上（PyTorch + Irodori-TTS + モデル重み）

---

## STEP 1: 必要なツール（Git / uv）をインストール

PowerShell を開き、Git と Python パッケージ管理ツール `uv` を導入します（すでに導入済みの場合はスキップしてください）。

```powershell
# Git のインストール
winget install --id Git.Git -e

# uv のインストール（Python 3.11 の自動取得にも使えます）
powershell -ExecutionPolicy ByPass -c "irm https://astral.sh/uv/install.ps1 | iex"
```

インストール後、**PowerShell を一度閉じて開き直してください**（PATH を反映させるため）。

---

## STEP 2: Irodori-TTS をダウンロードして仮想環境を作成

日本語や空白を含まないフォルダ（例：`C:\irodori`）に構築することをおすすめします。

```powershell
mkdir C:\irodori
cd C:\irodori

# 1. Irodori-TTS 公式リポジトリを取得
git clone https://github.com/Aratako/Irodori-TTS.git
cd C:\irodori\Irodori-TTS

# 2. Python 3.11 の仮想環境を作成
uv venv --python 3.11 .venv

# 3. PyTorch + torchaudio を導入（NVIDIA GPU の場合: CUDA 12.8）
uv pip install --python .\.venv\Scripts\python.exe torch==2.10.0 torchaudio==2.10.0 --index-url https://download.pytorch.org/whl/cu128

# 4. Irodori-TTS 本体と音声エンコード用ライブラリを導入
uv pip install --python .\.venv\Scripts\python.exe -e . soundfile
```

> **CPU のみで使う場合** は、手順 3 の `--index-url` を `https://download.pytorch.org/whl/cpu` に変えて実行してください。  
> **INT8 / INT4 量子化プリセットを試したい場合** は、追加で `uv pip install --python .\.venv\Scripts\python.exe "torchao>=0.16.0,<0.17.0"` を実行してください。

導入が完了すると、以下のパスが出来上がります：
- **Python 実行ファイル**: `C:\irodori\Irodori-TTS\.venv\Scripts\python.exe`
- **Irodori-TTS ソースフォルダー**: `C:\irodori\Irodori-TTS`

---

## STEP 3: Irodori Lab を起動してパスを設定・診断する

1. 配布 ZIP を書き込み可能なフォルダー（例：`C:\Tools\IrodoriLab`）へ展開し、`IrodoriLab.exe` を起動します。
   - Windows SmartScreen の警告が出た場合は「詳細情報」→「実行」を押すか、同梱の `Build-Windows.cmd` でご自身の環境からソースビルドしてご利用ください。
2. 既定のブラウザーで Irodori Lab が開いたら、上部の **「3. 実行環境・モデル設定」** タブを開きます。
3. 各欄に STEP 2 で作成したパスを入力（「ファイルを選択」／「フォルダーを選択」ボタンで選択可能）します：

| 項目 | 入力例 |
| --- | --- |
| **Python 実行ファイル (`python.exe`)** | `C:\irodori\Irodori-TTS\.venv\Scripts\python.exe` |
| **Irodori-TTS ソースフォルダー** | 通常は**空欄のままで OK**（`pip install -e .` 済みなら不要）。直接指定する場合は `C:\irodori\Irodori-TTS` フォルダーを選択 |
| **Hugging Face キャッシュ (`HF_HOME`)** | 既定の `data\hf-cache` のままで OK |
| **ローカルモデル `.safetensors`** | 通常は空欄のままで OK |

4. モデル設定で以下を確認します：
   - **音声モデル**: `Small-MF — 量子化なし（4ステップ・推奨）`
   - **CUDA Graph を使う**: ON（推奨・2回目以降が大幅高速化されます）
   - **不足モデルの Hugging Face ダウンロードを許可する**: 初回は ON にしてください（初回生成時に `Aratako/Irodori-TTS-v4.1-Small-MF` とコーデックが自動取得されます）。
5. **「設定を保存」** → **「環境を診断」** を押し、`CUDA: 利用可能`・`互換API: 検出`・`対応音声形式: wav, flac, mp3, opus` 等と表示されれば準備完了です。

---

## STEP 4: ボイス（10 スロット）に参照音声を登録して試聴する

1. 上部の **「1. ボイス（10スロット）」** タブを開きます。
2. 右側の **`V-01`〜`V-10`** の中から登録したいスロットをクリックします。
3. **「表示名」**（例：`あかり`）を入力して **「保存」** し、**「音声ファイルを選択」** から明瞭な参照音声（WAV / MP3 / FLAC 等、5〜15 秒程度推奨）を登録します。
4. 左側の **「試聴（生成して再生）」** ボタンで生成後の自動再生を確認し、問題なければ **「適用」** を押します。
   - 「適用中」になったスロットが OpenAI 互換 API の既定ボイスとして即座に反映されます。
   - 参照音声なしで話し方指定（Caption）だけで喋らせたい場合は「参照なし（Voice Design）」を選んで「適用」します。

---

## STEP 5: OpenAI 互換 API / Codie（CODE27 1.6.0）と連携する

### 5-1. Irodori Lab 側の API 設定
1. 上部の **「2. OpenAI API / Codie 連携」** タブを開きます。
2. **「OpenAI 互換 API サーバーを有効にする」** を ON にします。
3. 同じ PC 上のアプリから使う場合は `127.0.0.1`、**LAN 内の Codie 端末から接続する場合は `0.0.0.0`** を選択します。
4. LAN 公開する場合は **「API キー」** を「自動生成」などで設定することを推奨します。
5. **「API 設定を保存・適用」** を押し、**「/v1/audio/speech 疎通テスト」** で成功することを確認します。

### 5-2. Windows ファイアウォール許可（LAN 内の Codie 端末から接続する場合）
管理者権限の PowerShell でポート（既定 `8088`）のプライベートネットワーク受信を許可します：

```powershell
New-NetFirewallRule -DisplayName "Irodori Lab OpenAI TTS API (8088)" -Direction Inbound -Protocol TCP -LocalPort 8088 -Profile Private -Action Allow
```

### 5-3. Codie（CODE27）側の設定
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

## よくあるトラブルと対処法

- **初回生成に時間がかかる**: 初回のみモデル読み込み（十数秒〜数十秒）と CUDA Graph 記録（数秒）が行われます。2回目以降はモデル常駐＋CUDA Graph 再利用で高速に応答します。
- **`torchao` が見つからないエラー**: `Small-MF（非量子化）` プリセットは `torchao` 不要です。量子化プリセットを使う場合のみ STEP 2 の `torchao` 追加インストールを行ってください。
- **音声の最後の方が崩れる・余計な音（ノイズや幻覚音）が入る**:
  - 参照音声に長い無音・息継ぎ・残響が含まれていると、Irodori-TTS の長さ予測（Duration Predictor）が必要以上に長い枠を割り当ててしまい、余った末尾にノイズが入ることがあります。
  - **「1. ボイス（10スロット）」タブの「発話の長さ補正（語尾崩れ対策）」** スライダーを `0.80〜0.85` 付近（既定 `0.85`）に下げて「試聴」→「適用」すると大きく改善します。早口すぎる場合は `0.90〜1.00` へ微調整してください。
  - また、参照音声は **5〜15 秒程度の無音・BGM・残響が少ない自然な話し声** にするとさらに安定します。
- **ブラウザーを閉じた後に設定画面をもう一度開きたい**: Irodori Lab は Windows の **タスクトレイに常駐** しています。タスクバー右下の `I` アイコンを**左クリック**すると管理画面を再度開けます。**右クリック**メニューから「管理画面を開く」「エンジン終了 / VRAM 解放」「終了」も操作できます。
- **VRAM 不足で遅くなる / 失敗する**: 他の GPU 使用アプリを閉じるか、「3. 実行環境・モデル設定」の詳細設定で「音声コーデック」を `CPU` に変更してください。
- **Codie 端末から接続テストが通らない**: 待ち受け範囲が `0.0.0.0` になっているか、PC と Codie 端末が同じ LAN（Wi-Fi）にいるか、STEP 5-2 のファイアウォール許可が入っているか確認してください。
