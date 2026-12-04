# 出典とAPI照合

確認日：2026-12-02（日本時間）。以下はブラウザー経由で内容を確認した一次資料です。
本パッケージには公式ソース一式・重みを転載していません。実行時に指定した既存環境の公式APIを使用します。

1. Irodori-TTS公式ソース
   https://github.com/Aratako/Irodori-TTS
2. 高水準推論API
   https://raw.githubusercontent.com/Aratako/Irodori-TTS/main/irodori_tts/inference_runtime.py
   `RuntimeKey` / `InferenceRuntime.from_key` / `SamplingRequest` /
   `synthesize(log_fn, step_callback)` / `SamplingResult` / `save_wav`。
3. 量子化API
   https://raw.githubusercontent.com/Aratako/Irodori-TTS/main/irodori_tts/quantization.py
   `quantize_model(model, quantization_type=..., profile="core", int4_group_size=128)`。
   実行時MF量子化はこのAPIを利用した本試作の検証経路で、作者が本アプリでのMF量子化を保証したという意味ではありません。
4. モデルforwardとMFサンプラー
   https://raw.githubusercontent.com/Aratako/Irodori-TTS/main/irodori_tts/model.py
   https://raw.githubusercontent.com/Aratako/Irodori-TTS/main/irodori_tts/meanflow.py
   `forward_with_encoded_conditions`、MFのdelta_tを含む入力形状・更新を照合。
5. 量子化モデル
   https://huggingface.co/Aratako/Irodori-TTS-v4.1-Small-Quantized
   通常RFモデル由来、weight-onlyのINT8/INT4、推論はbf16、torchao、cu128 extra。
6. 現在利用中のMF
   https://huggingface.co/Aratako/Irodori-TTS-v4.1-Small-MF
   MF方式、自動4ステップ、通常RFとの設定差。
7. 公式依存定義
   https://raw.githubusercontent.com/Aratako/Irodori-TTS/main/pyproject.toml
   privateセットアップは取得したコミットのuv.lockをfrozenで使用。現行ソースAPIは今後変わり得ます。
8. PyTorch CUDA semantics
   https://docs.pytorch.org/docs/2.15/notes/cuda.html
   CUDA Graphの静的入力・ウォームアップ・メモリ保持・再実行の制約。
9. ユーザー提示のRosso記事
   https://note.com/rosso_blog/n/n3eaee67d2c70
   添付PDF「irodori-TTS を速くする方法を理解したい」。
   特に14ページの直接CUDAGraph記録・静的バッファ、18ページの準備時間/常駐VRAM/ピークの区別を参考にした。
   本版は拡散forwardのみを記録し、記事の3関数全部の最適化・大量バケット事前準備・通常RFの8-step Swayを再現していない。
   記事のRTX3080実測を本アプリやRTX3070の性能値として転用していない。

既存のCODE27 Companionソースはこの作成環境にはなく、内部構造との接続検証はしていません。
本番実行時には推論APIファイルのSHA256と主要Pythonパッケージのバージョンを結果JSONに記録します。
分離セットアップ時にはGitコミットもdata/isolated-runtime.jsonへ記録します。
