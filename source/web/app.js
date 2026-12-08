'use strict';
const $ = id => document.getElementById(id);
let token = location.hash.slice(1) || sessionStorage.getItem('irodori-lab-token') || '';
if (token) {
  sessionStorage.setItem('irodori-lab-token', token);
  history.replaceState(null, '', location.pathname);
}

const configStrings = [
  'engine_backend', 'python', 'source_dir', 'cache_dir', 'checkpoint', 'preset', 'device', 'codec_device',
  'speech_cpp_exe', 'speech_cpp_model', 'speech_cpp_device', 'ffmpeg_exe',
  'api_bind', 'api_key', 'api_model_name', 'api_default_format', 'default_caption'
];
const configNumbers = [
  'max_graphs', 'graph_budget_mib', 'free_guard_mib', 'bucket_frames', 'idle_unload_seconds',
  'speech_cpp_threads',
  'api_port', 'api_chunk_min_chars', 'api_timeout_seconds', 'duration_scale'
];
const configBooleans = [
  'graphs', 'allow_download', 'api_enabled', 'api_accept_any_model',
  'api_fallback_voice', 'api_chunking_enabled', 'api_keep_alive'
];

const names = {
  mf: 'Small-MF / 基準',
  mf_int8: 'MF + 実行時INT8',
  mf_int4: 'MF + 実行時INT4',
  rf_int8: '通常RF / INT8',
  rf_int4: '通常RF / INT4',
  'DEMO-NOT-TTS': 'デモ・TTSではありません'
};

const phases = {
  idle: '待機中',
  starting: '処理を開始しています',
  diagnosing: '環境を診断中',
  loading_libraries: '推論ライブラリを準備中',
  resolving_model: 'モデル・キャッシュを確認中',
  loading_model: '音声モデルを読み込んでいます',
  quantizing: 'MFモデルを量子化しています',
  preparing_reference: '参照音声・入力を準備中',
  duration_prediction: '音声の長さを予測中',
  synthesizing: '音声を生成しています',
  graph_prepare: 'CUDA Graphを記録中',
  graph_verify: 'Graphの数値検証中',
  decoding: '音声へ変換しています',
  finalizing_audio: '音声を仕上げています',
  saving: '音声を保存しています',
  ready: '作成が完了しました',
  cancelled: 'キャンセルしました',
  cancelling: 'キャンセルを要求しています',
  error: '処理を続行できませんでした',
  stopped: 'エンジンを終了しました',
  stopping: 'エンジンを終了しています',
  unloaded: '待機終了・エンジン解放済み',
  diagnosed: '診断が完了しました',
  demo: 'デモ用のテスト音を作成中'
};

const reasons = {
  waiting_for_shape: '同じ形状の再登場を待っています',
  not_cuda: 'CUDA以外なので通常推論',
  unsupported_argument: 'Graph非対応の引数を検出',
  low_free_memory: '空きVRAM不足のため通常推論',
  retention_budget_exceeded: '保持予算超過のためGraphを破棄',
  capture_failed: '記録・数値検証に失敗。通常推論へ戻しました',
  disabled_after_failures: '連続失敗のためGraphを無効化',
  disabled: 'Graph無効',
  replay: 'Graphを再実行'
};

let latest = null, results = [], lastResult = '', audioURL = null, refAudioURL = null;
let connected = false, lastPhase = '', saving = false, pendingAuditionPlay = false;
let voiceSlots = [], activeVoiceSlot = 'V-01', selectedSlotId = 'V-01', voiceMode = 'custom';
let lanIPs = [], currentTab = 'voices';
let lineLoadedOnce = false, lineRefreshCounter = 0;

async function api(path, body) {
  const options = { headers: { Authorization: 'Bearer ' + token } };
  if (body !== undefined) {
    options.method = 'POST';
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(body);
  }
  const response = await fetch('/api/' + path, options);
  if (!response.ok) {
    let message;
    try { message = (await response.json()).error; }
    catch { message = response.status === 401 ? '認証が切れています。EXEから画面を開き直してください。' : 'HTTP ' + response.status; }
    throw new Error(message || '処理に失敗しました');
  }
  return response.json();
}

function showError(message) {
  $('errorBox').textContent = message;
  $('errorBox').classList.remove('hidden');
}

function protect(fn) {
  return async (...args) => {
    try { await fn(...args); }
    catch (e) { showError(String(e.message || e)); }
  };
}

function n(value, digits = 2) {
  return typeof value === 'number' && Number.isFinite(value) ? value.toFixed(digits) : '—';
}

function fmtBytes(b) {
  if (!b) return '0 B';
  if (b >= 1048576) return (b / 1048576).toFixed(2) + ' MB';
  if (b >= 1024) return (b / 1024).toFixed(1) + ' KB';
  return b + ' B';
}

/* ==================== TABS ==================== */
function switchTab(tab) {
  currentTab = tab;
  document.querySelectorAll('.tab-panel').forEach(p => p.classList.add('hidden'));
  const target = $('tab-' + tab);
  if (target) target.classList.remove('hidden');
  document.querySelectorAll('.tab-btn').forEach(btn => {
    const active = btn.dataset.tab === tab;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-selected', active ? 'true' : 'false');
  });
  if (tab === 'line') {
    const firstLoad = !lineLoadedOnce;
    lineLoadedOnce = true;
    loadLineStatus(firstLoad, firstLoad).catch(e => showLineError(String(e.message || e)));
  }
}
document.querySelectorAll('.tab-btn').forEach(btn => {
  btn.onclick = () => switchTab(btn.dataset.tab);
});

/* ==================== CONFIG ==================== */
function gather() {
  const c = {};
  for (const k of configStrings) {
    const el = $(k);
    c[k] = el ? el.value.trim().replace(/^"|"$/g, '') : '';
  }
  for (const k of configNumbers) {
    const el = $(k);
    c[k] = el ? Number(el.value) : 0;
  }
  for (const k of configBooleans) {
    const el = $(k);
    c[k] = el ? Boolean(el.checked) : false;
  }
  c.voice_mode = voiceMode;
  c.active_voice_slot = activeVoiceSlot;
  return c;
}

function syncEngineVisibility() {
  const backend = $('engine_backend') ? $('engine_backend').value : 'pytorch';
  const isSpeech = backend === 'speech_cpp';
  if ($('speechCppSettingsBlock')) $('speechCppSettingsBlock').classList.toggle('hidden', !isSpeech);
  if ($('pytorchSettingsBlock')) $('pytorchSettingsBlock').classList.toggle('hidden', isSpeech);
  if ($('engineBackendNote')) {
    $('engineBackendNote').textContent = isSpeech
      ? 'speech.cpp（GGML / Vulkan）を使用します。Python 不要で、AMD 内蔵 Radeon やミニ PC でも軽快に動作します。'
      : 'PyTorch（Python）を使用します。NVIDIA CUDA 環境や CUDA Graph・torchao 量子化向けです。';
  }
}

function populateSpeechDeviceOptions(devices, selectedValue) {
  const sel = $('speech_cpp_device');
  if (!sel) return;
  const current = selectedValue || sel.value || 'auto';
  const entries = [{ value: 'auto', label: 'auto（最初の GPU / 自動）' }];
  const seen = new Set(['auto']);
  for (const d of (devices || [])) {
    if (!d.name || seen.has(d.name)) continue;
    seen.add(d.name);
    const kindLabel = d.kind === 'igpu' ? '内蔵GPU' : (d.kind === 'gpu' ? 'GPU' : d.kind);
    entries.push({ value: d.name, label: `${d.name}（${kindLabel}）— ${d.description}` });
  }
  if (!seen.has(current)) {
    entries.push({ value: current, label: current });
  }
  sel.replaceChildren();
  for (const e of entries) {
    const opt = document.createElement('option');
    opt.value = e.value;
    opt.textContent = e.label;
    if (e.value === current) opt.selected = true;
    sel.appendChild(opt);
  }
}

function note() {
  syncEngineVisibility();
  const backend = $('engine_backend') ? $('engine_backend').value : 'pytorch';
  if (backend === 'speech_cpp') {
    const sm = $('speech_cpp_model') ? $('speech_cpp_model').value : 'irodori-tts-mf:q4_k';
    const sd = $('speech_cpp_device') ? $('speech_cpp_device').value : 'auto';
    $('voiceEngineSummary').textContent = `speech.cpp · ${sm}（${sd}）`;
    return;
  }
  const p = $('preset').value;
  $('presetNote').textContent =
    p === 'mf' ? '現在推奨の高速 MeanFlow モデルです（4ステップ）。CUDA Graph と組み合わせて低遅延生成が可能です。' :
    p.startsWith('mf_') ? 'Small-MF を読み込んだ後にメモリ上の重みだけを量子化します（torchao 必須）。' :
    '通常 RF の量子化版です（自動 40 ステップ）。モデル変更時はステップ数を自動へ戻します。';
  const gText = $('graphs').checked ? 'CUDA Graph ON' : 'Graph OFF';
  $('voiceEngineSummary').textContent = (names[p] || p) + '（' + $('device').value.toUpperCase() + ' · ' + gText + '）';
}

async function save(statusTargetId = 'saved') {
  if (saving) throw new Error('設定の保存中です');
  saving = true;
  try {
    const res = await api('config', gather());
    if (statusTargetId && $(statusTargetId)) {
      $(statusTargetId).textContent = '保存しました';
    }
    if (res.api) renderApiStatus(res.api);
    updateCodieGuide();
    note();
  } finally {
    saving = false;
  }
}

/* ==================== 10-SLOT VOICES ==================== */
function renderVoiceMode() {
  const isCustom = voiceMode !== 'design';
  $('voiceModeCustom').classList.toggle('active', isCustom);
  $('voiceModeDesign').classList.toggle('active', !isCustom);
  $('voiceSelectField').classList.toggle('hidden', !isCustom);
  $('selectedVoiceIdLabel').textContent = isCustom ? ('ID: ' + selectedSlotId) : 'ID: none';
}

function createWaveElement(ready) {
  const div = document.createElement('div');
  div.className = 'wave ' + (ready ? 'filled' : 'empty');
  for (let i = 1; i <= 9; i++) {
    const bar = document.createElement('span');
    bar.className = 'wb' + i;
    div.appendChild(bar);
  }
  return div;
}

function renderVoiceSlots() {
  const grid = $('slotsGrid');
  grid.replaceChildren();
  let readyCount = 0;
  for (const s of voiceSlots) {
    if (s.ready) readyCount++;
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'slot-card' +
      (s.ready ? ' ready' : '') +
      (s.active ? ' active-slot' : '') +
      (s.id === selectedSlotId ? ' selected' : '');
    btn.onclick = () => {
      selectedSlotId = s.id;
      renderVoiceSlots();
    };
    const top = document.createElement('div');
    top.className = 'slot-top';
    const dot = document.createElement('span');
    dot.className = 'slot-dot';
    const idSpan = document.createElement('span');
    idSpan.textContent = s.id;
    top.append(dot, idSpan);

    const st = document.createElement('div');
    st.className = 'slot-status';
    st.textContent = s.active ? '適用中' : (s.ready ? '利用可' : '空');

    const nm = document.createElement('div');
    nm.className = 'slot-name';
    nm.textContent = s.name || (s.ready ? s.filename : '未登録');

    btn.append(top, st, nm, createWaveElement(s.ready));
    grid.appendChild(btn);
  }
  $('slotCountPill').textContent = `登録済 ${readyCount} / 10`;

  // Dropdown
  const sel = $('voiceSelect');
  sel.replaceChildren();
  const readySlots = voiceSlots.filter(s => s.ready);
  if (!readySlots.length) {
    const opt = document.createElement('option');
    opt.value = '';
    opt.textContent = '音声未登録（右のスロットから登録してください）';
    sel.appendChild(opt);
  } else {
    for (const s of readySlots) {
      const opt = document.createElement('option');
      opt.value = s.id;
      opt.textContent = `${s.id}${s.name ? ' — ' + s.name : ''}${s.active ? '（適用中）' : ''}`;
      if (s.id === selectedSlotId) opt.selected = true;
      sel.appendChild(opt);
    }
  }

  // Editor panel
  const cur = voiceSlots.find(s => s.id === selectedSlotId) || voiceSlots[0];
  if (cur) {
    $('editorSlotBadge').textContent = cur.id;
    $('editorApiVoiceId').textContent = cur.id;
    const stEl = $('editorSlotState');
    stEl.className = 'slot-state' + (cur.active ? ' active' : (cur.ready ? ' ready' : ''));
    stEl.textContent = cur.active ? '適用中（OpenAI API の既定ボイス）' : (cur.ready ? '利用可' : '空（音声未登録）');
    $('slotNameInput').value = cur.name || '';
    $('editorFileInfo').textContent = cur.ready
      ? `${cur.filename}（${fmtBytes(cur.bytes)}）`
      : '未登録 — WAV / MP3 / FLAC 等を選択して登録してください';
    $('playRefBtn').disabled = !cur.ready;
    $('deleteSlotBtn').disabled = !cur.ready;
    if (!cur.ready) {
      $('refAudio').classList.add('hidden');
      $('refAudio').removeAttribute('src');
    }
  }

  // Header active voice pill
  const activeObj = voiceSlots.find(s => s.id === activeVoiceSlot && s.ready);
  if (voiceMode === 'design') {
    $('activeVoicePill').textContent = '適用中: none（Voice Design）';
  } else if (activeObj) {
    $('activeVoicePill').textContent = `適用中: ${activeObj.id}${activeObj.name ? ' (' + activeObj.name + ')' : ''}`;
  } else {
    $('activeVoicePill').textContent = '適用中: 未登録（参照なし）';
  }
  renderVoiceMode();
  updateCodieGuide();
}

function updateDurationScaleLabel() {
  const el = $('duration_scale');
  const out = $('durationScaleVal');
  if (!el || !out) return;
  const v = Number(el.value || 0.85);
  const tag = v <= 0.80 ? '短め・語尾重視' : (v <= 0.90 ? '推奨・語尾安定' : (v <= 1.02 ? '標準' : 'ゆったり'));
  out.textContent = `${v.toFixed(2)}（${tag}）`;
}

async function refreshVoices() {
  const data = await api('voices');
  voiceSlots = data.slots || [];
  activeVoiceSlot = data.active_voice_slot || '';
  voiceMode = data.voice_mode || 'custom';
  if ($('default_caption')) $('default_caption').value = data.default_caption || '';
  if ($('duration_scale') && typeof data.duration_scale === 'number' && data.duration_scale > 0) {
    $('duration_scale').value = data.duration_scale.toFixed(2);
    updateDurationScaleLabel();
  }
  if (data.voices_dir && $('voicesDirHint')) $('voicesDirHint').textContent = data.voices_dir;
  if (Array.isArray(data.lan_ips)) {
    lanIPs = data.lan_ips;
    populateLanIPs();
  }
  if (!voiceSlots.some(s => s.id === selectedSlotId)) {
    selectedSlotId = activeVoiceSlot || (voiceSlots[0] ? voiceSlots[0].id : 'V-01');
  }
  renderVoiceSlots();
}

/* ==================== CODIE GUIDE & API STATUS ==================== */
function populateLanIPs() {
  const sel = $('lanIpSelect');
  if (!sel) return;
  const prev = sel.value;
  sel.replaceChildren();
  const candidates = [...lanIPs, '127.0.0.1'];
  for (const ip of candidates) {
    const opt = document.createElement('option');
    opt.value = ip;
    opt.textContent = ip === '127.0.0.1' ? '127.0.0.1（この PC 内のみ）' : `${ip}（LAN 接続用）`;
    sel.appendChild(opt);
  }
  if (prev && candidates.includes(prev)) sel.value = prev;
  updateCodieGuide();
}

function updateCodieGuide() {
  if (!$('codieBaseUrl')) return;
  const bind = $('api_bind').value;
  const port = $('api_port').value || '8088';
  const key = $('api_key').value.trim();
  const model = $('api_model_name').value.trim() || 'irodori-tts';
  const fmt = $('api_default_format').value || 'wav';
  const host = bind === '0.0.0.0' ? ($('lanIpSelect').value || lanIPs[0] || '127.0.0.1') : '127.0.0.1';
  const baseUrl = `http://${host}:${port}/v1`;
  const activeObj = voiceSlots.find(s => s.id === activeVoiceSlot && s.ready);
  const voiceId = voiceMode === 'design' ? 'none' : (activeObj ? activeObj.id : 'none');

  $('lanIpRow').classList.toggle('hidden', bind !== '0.0.0.0');
  $('codieBaseUrl').textContent = baseUrl;
  $('codieModelOut').textContent = model;
  $('codieVoiceOut').textContent = voiceId;
  const auth = key ? ` -H "Authorization: Bearer ${key}"` : '';
  $('curlSample').textContent =
    `curl ${baseUrl}/audio/speech -H "Content-Type: application/json"${auth} -d "{\\"model\\":\\"${model}\\",\\"voice\\":\\"${voiceId}\\",\\"input\\":\\"こんにちは。テストです。\\",\\"response_format\\":\\"${fmt}\\"}" --output test.${fmt}`;
}

function renderApiStatus(st) {
  if (!st) return;
  const badge = $('apiHeaderBadge');
  const tag = $('apiListenTag');
  if (st.running) {
    badge.textContent = `● OpenAI API 稼働中 (${st.listen_addr})`;
    badge.className = 'pill api-badge running';
    if (tag) tag.textContent = st.listen_addr;
  } else {
    badge.textContent = '○ OpenAI API 停止中';
    badge.className = 'pill api-badge stopped';
    if (tag) tag.textContent = '停止中';
  }
  if (st.error) {
    $('apiErrorBox').textContent = 'API サーバー起動エラー: ' + st.error;
    $('apiErrorBox').classList.remove('hidden');
  } else {
    $('apiErrorBox').classList.add('hidden');
  }
  $('apiMetricsPill').textContent = `処理 ${st.total_requests || 0} 回 · キュー ${st.queue_depth || 0}`;
  const logs = st.logs || [];
  $('apiLogs').textContent = logs.length ? logs.join('\n') : 'まだ API リクエストはありません。';
}

/* ==================== EVENT HANDLERS ==================== */
$('voiceModeCustom').onclick = () => { voiceMode = 'custom'; renderVoiceMode(); updateCodieGuide(); };
$('voiceModeDesign').onclick = () => { voiceMode = 'design'; renderVoiceMode(); updateCodieGuide(); };
$('voiceSelect').onchange = () => {
  if ($('voiceSelect').value) {
    selectedSlotId = $('voiceSelect').value;
    renderVoiceSlots();
  }
};

$('saveSlotNameBtn').onclick = protect(async () => {
  await api('voices/rename', { slot: selectedSlotId, name: $('slotNameInput').value });
  await refreshVoices();
  $('voiceActionMsg').textContent = `${selectedSlotId} の表示名を保存しました。`;
});

$('uploadSlotFileBtn').onclick = () => { $('slotFileInput').click(); };
$('slotFileInput').onchange = protect(async () => {
  const file = $('slotFileInput').files[0];
  $('slotFileInput').value = '';
  if (!file) return;
  const form = new FormData();
  form.append('slot', selectedSlotId);
  form.append('name', $('slotNameInput').value.trim());
  form.append('file', file);
  const resp = await fetch('/api/voices/upload', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + token },
    body: form
  });
  if (!resp.ok) {
    let msg;
    try { msg = (await resp.json()).error; } catch { msg = 'HTTP ' + resp.status; }
    throw new Error(msg || '音声ファイルの登録に失敗しました');
  }
  await refreshVoices();
  $('voiceActionMsg').textContent = `${selectedSlotId} に参照音声を登録しました。`;
});

$('playRefBtn').onclick = protect(async () => {
  const resp = await fetch('/api/voices/audio/' + encodeURIComponent(selectedSlotId), {
    headers: { Authorization: 'Bearer ' + token }
  });
  if (!resp.ok) throw new Error('参照音声を読み込めませんでした');
  const blob = await resp.blob();
  if (refAudioURL) URL.revokeObjectURL(refAudioURL);
  refAudioURL = URL.createObjectURL(blob);
  const el = $('refAudio');
  el.src = refAudioURL;
  el.classList.remove('hidden');
  await el.play();
});

$('deleteSlotBtn').onclick = protect(async () => {
  if (!confirm(`${selectedSlotId} の登録音声を削除しますか？`)) return;
  await api('voices/delete', { slot: selectedSlotId });
  await refreshVoices();
  $('voiceActionMsg').textContent = `${selectedSlotId} を削除しました。`;
});

$('duration_scale').oninput = updateDurationScaleLabel;

$('applyVoiceBtn').onclick = protect(async () => {
  await api('voices/select', {
    slot: selectedSlotId,
    voice_mode: voiceMode,
    default_caption: $('default_caption').value,
    duration_scale: Number($('duration_scale').value || 0.85)
  });
  await refreshVoices();
  $('voiceActionMsg').textContent = voiceMode === 'design'
    ? '「参照なし（Voice Design）」を適用しました。'
    : `${selectedSlotId} を適用中に設定しました（OpenAI API でも即反映）。`;
});

$('auditionBtn').onclick = protect(async () => {
  const txt = $('auditionText').value.trim();
  if (!txt) throw new Error('試聴テキストを入力してください。');
  pendingAuditionPlay = true;
  try {
    await api('voices/audition', {
      slot: selectedSlotId,
      voice_mode: voiceMode,
      text: txt,
      caption: $('default_caption').value,
      duration_scale: Number($('duration_scale').value || 0.85)
    });
  } catch (e) {
    pendingAuditionPlay = false;
    throw e;
  }
  $('voiceActionMsg').textContent = '試聴音声を生成しています…完了すると自動で再生されます。';
  await pollOnce();
});

$('genApiKeyBtn').onclick = () => {
  const chars = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789';
  const arr = new Uint8Array(24);
  crypto.getRandomValues(arr);
  let out = 'ird-';
  for (const b of arr) out += chars[b % chars.length];
  $('api_key').value = out;
  updateCodieGuide();
};

$('saveApiBtn').onclick = protect(() => save('apiSaveStatus'));
$('testApiBtn').onclick = protect(async () => {
  await save('apiSaveStatus');
  $('apiSaveStatus').textContent = 'API 疎通テスト実行中…（初回はモデル読込に数十秒かかります）';
  const r = await api('api-test', { text: 'こんにちは。OpenAI互換APIの接続テストです。' });
  $('apiSaveStatus').textContent = `テスト成功: voice=${r.voice} / ${r.format} / ${fmtBytes(r.bytes)} / ${n(r.synthesis_seconds)}s`;
  await pollOnce();
});

$('copyBaseUrlBtn').onclick = protect(async () => {
  await navigator.clipboard.writeText($('codieBaseUrl').textContent);
  $('apiSaveStatus').textContent = 'ベース URL をコピーしました';
});
$('copyCurlBtn').onclick = protect(async () => {
  await navigator.clipboard.writeText($('curlSample').textContent);
  $('apiSaveStatus').textContent = 'curl コマンドをコピーしました';
});

['api_bind', 'api_port', 'api_key', 'api_model_name', 'api_default_format', 'lanIpSelect'].forEach(id => {
  const el = $(id);
  if (el) {
    el.oninput = updateCodieGuide;
    el.onchange = updateCodieGuide;
  }
});

$('save').onclick = protect(() => save('saved'));
$('diagnose').onclick = protect(async () => {
  await save('saved');
  await api('diagnose', {});
  await pollOnce();
});

$('cancel').onclick = protect(async () => { await api('cancel', {}); await pollOnce(); });
$('stop').onclick = protect(async () => {
  if (latest?.busy && !confirm('推論エンジンを強制終了します。作成途中の音声は破棄します。続行しますか？')) return;
  await api('stop', {});
  await pollOnce();
});
$('exit').onclick = protect(async () => {
  if (latest?.busy && !confirm('生成中です。エンジンを停止して終了しますか？')) return;
  await api('exit', {});
  $('connection').textContent = 'アプリを終了しました。このタブを閉じてください。';
  $('connection').classList.remove('hidden');
  token = '';
  connected = false;
});

document.querySelectorAll('[data-browse]').forEach(b => b.onclick = protect(async () => {
  const kind = b.dataset.browse;
  const v = await api('browse', { kind });
  if (v.path) {
    const mapId = {
      source: 'source_dir',
      cache: 'cache_dir',
      speech_cpp: 'speech_cpp_exe',
      ffmpeg: 'ffmpeg_exe'
    };
    const targetId = mapId[kind] || kind;
    if ($(targetId)) $(targetId).value = v.path;
  }
}));

$('engine_backend').onchange = () => {
  note();
  $('saved').textContent = 'エンジンを変更しました。「設定を保存」で反映されます。';
};
$('speech_cpp_model').onchange = () => {
  note();
  $('saved').textContent = 'モデルを変更しました。「設定を保存」で反映されます。';
};
$('speech_cpp_device').onchange = () => {
  note();
  $('saved').textContent = 'デバイスを変更しました。「設定を保存」で反映されます。';
};
$('detectSpeechDevicesBtn').onclick = protect(async () => {
  const exe = $('speech_cpp_exe').value.trim().replace(/^"|"$/g, '');
  $('speechDevicesNote').textContent = 'デバイス一覧を取得しています…';
  const res = await api('speech/devices', { speech_cpp_exe: exe });
  const devs = res.devices || [];
  populateSpeechDeviceOptions(devs, $('speech_cpp_device').value);
  $('speechDevicesNote').textContent = devs.length
    ? `${devs.length} 件のデバイスを検出しました。使いたい GPU（例: 内蔵 Radeon は Vulkan1 等）を選んで「設定を保存」してください。`
    : 'デバイスを検出できませんでした。Vulkan ドライバーと speech.exe を確認してください。';
  note();
});
$('pullSpeechModelBtn').onclick = protect(async () => {
  await save('saved');
  $('speechPullNote').textContent = 'モデルをダウンロードしています…（回線速度により数分かかります）';
  await api('speech/pull', {});
  await pollOnce();
});

$('preset').onchange = () => {
  note();
  $('saved').textContent = '構成を変更しました。「設定を保存」で反映されます。';
};
$('graphs').onchange = note;
$('device').onchange = note;

/* ==================== STATE / METRICS / RESULTS ==================== */
function updateBusy(s) {
  $('spinner').classList.toggle('hidden', !s.busy);
  $('idleDot').classList.toggle('hidden', s.busy);
  $('diagnose').disabled = s.busy;
  $('save').disabled = s.busy;
  $('saveApiBtn').disabled = s.busy;
  $('auditionBtn').disabled = s.busy;
  $('testApiBtn').disabled = s.busy;
  if ($('detectSpeechDevicesBtn')) $('detectSpeechDevicesBtn').disabled = s.busy;
  if ($('pullSpeechModelBtn')) $('pullSpeechModelBtn').disabled = s.busy;
  $('cancel').disabled = !s.busy;
  $('stop').disabled = !s.worker_alive;
  $('engineBadge').textContent = s.worker_alive ? 'エンジン起動中' : 'エンジン未起動';
  [...configStrings, ...configNumbers, ...configBooleans].forEach(k => {
    const el = $(k);
    if (el) el.disabled = s.busy;
  });
  document.querySelectorAll('[data-browse]').forEach(b => b.disabled = s.busy);
  $('phase').textContent = phases[s.phase] || s.phase;
  $('stepProgress').classList.toggle('hidden', !s.busy || !s.step?.total);
  $('stepLine').textContent = s.busy && s.step?.total
    ? `拡散ステップ ${s.step.completed} / ${s.step.total}${s.step.repeat ? ' ・回/チャンク ' + s.step.repeat : ''}`
    : '';
  if (s.step?.total) {
    $('stepProgress').max = s.step.total;
    $('stepProgress').value = s.step.completed;
  }
  if (s.error) { showError(s.error); } else { $('errorBox').classList.add('hidden'); }
}

function renderDiagnostic(d) {
  if (!d) return;
  const box = $('diagnosticBox');
  box.classList.remove('hidden');
  if (d.backend === 'speech_cpp') {
    const fmts = d.audio_formats || {};
    const okList = Object.entries(fmts).filter(([, v]) => v).map(([k]) => k).join(', ');
    const lines = [
      `エンジン: speech.cpp（${d.speech_version || 'バージョン未取得'}）`,
      `Vulkan: ${d.vulkan_available ? '利用可能' : '未検出（CPU 動作）'}　設定モデル: ${d.model || '—'}　選択デバイス: ${d.device || 'auto'}`,
      `対応音声形式: ${okList || 'wav, pcm'}${d.ffmpeg_exe ? '（ffmpeg 検出済）' : '（ffmpeg 未設定：opus/mp3 変換には ffmpeg.exe が必要）'}`
    ];
    if (Array.isArray(d.devices) && d.devices.length) {
      lines.push('検出デバイス:');
      for (const dev of d.devices) {
        lines.push(`  - ${dev.name} [${dev.kind}]: ${dev.description}`);
      }
      populateSpeechDeviceOptions(d.devices, $('speech_cpp_device').value);
    }
    if (d.error) lines.push(d.error);
    box.textContent = lines.join('\n');
    return;
  }
  const p = d.packages || {};
  const fmts = d.audio_formats || {};
  const lines = [
    d.demo ? 'デモ診断（モデルは検査していません）' : `CUDA: ${d.cuda_available ? '利用可能' : '利用不可 / 未確認'}　互換API: ${d.api_compatible ? '検出' : '未確認'}`,
    `Python ${d.python || '—'} / PyTorch ${p.torch || '—'} / torchao ${p.torchao || '—'} / soundfile ${p.soundfile || '—'}`
  ];
  if (d.gpu) lines.push(`${d.gpu}　空き ${d.free_mib} / ${d.total_mib} MiB`);
  if (Object.keys(fmts).length) {
    const okList = Object.entries(fmts).filter(([, v]) => v).map(([k]) => k).join(', ');
    lines.push('対応音声形式: ' + (okList || 'wav, pcm'));
  }
  if (d.runtime_source) lines.push('Irodori ソース: ' + d.runtime_source);
  if (d.error) lines.push(d.error);
  box.textContent = lines.join('\n');
}

function renderMetrics(r) {
  if (!r) return;
  $('metricTime').textContent = n(r.synthesis_seconds) + ' s';
  if (r.backend === 'speech_cpp') {
    $('metricGraph').textContent = r.device || 'Vulkan';
    $('metricMemory').textContent = 'GGUF';
    $('metricFree').textContent = '共有/自動';
    $('metricDetail').textContent = `speech.cpp（${r.device || 'auto'}） / 音声 ${n(r.audio_seconds)}秒 / RTF ${n(r.rtf, 3)} / 起動読込 ${n(r.load_seconds)}秒。`;
    return;
  }
  $('metricGraph').textContent = String(r.graph_replays_this_run ?? '—') + ' 回';
  const m = r.memory_after || {};
  $('metricMemory').textContent = n(m.peak_allocated_mib, 0) + ' MiB';
  $('metricFree').textContent = n(m.device_free_mib, 0) + ' MiB';
  const g = r.graph || {};
  $('metricDetail').textContent = r.demo
    ? 'デモ値です。GPU・実モデルは測定していません。'
    : `音声 ${n(r.audio_seconds)}秒 / RTF ${n(r.rtf, 3)} / Graph作成 ${r.graph_captures_this_run ?? 0}個。${reasons[g.reason] || g.reason || ''}。読込 ${n(r.load_seconds)}秒。`;
}

function eventText(e) {
  if (e.event === 'phase') return `[${e.at}] ${phases[e.phase] || e.phase}`;
  if (e.event === 'graph_notice') return `[${e.at}] Graph: ${reasons[e.reason] || e.reason}${e.detail ? '\n' + e.detail : ''}`;
  if (e.event === 'graph_ready') return `[${e.at}] Graph記録完了 / 保持 ${e.graphs}個 / 追加予約 ${e.estimated_mib} MiB`;
  if (e.event === 'engine_loaded') return `[${e.at}] モデル読込完了 / ${e.flow} / ${e.quantization || '非量子化'} / ${e.load_seconds}秒`;
  if (e.event === 'error') return `[${e.at}] ${e.code}: ${e.message}`;
  if (e.event === 'notice') return `[${e.at}] ${e.code === 'idle_exit' ? '待機時間に達したためエンジン終了' : e.code}`;
  if (e.event === 'result') return `[${e.at}] WAV保存 / ${e.result?.synthesis_seconds}秒`;
  if (e.event === 'api_result') return `[${e.at}] OpenAI API応答 / ${e.api_result?.format} / ${e.api_result?.synthesis_seconds}秒`;
  if (e.event === 'finished') return `[${e.at}] 完了`;
  if (e.event === 'cancelled') return `[${e.at}] キャンセル`;
  if (e.event === 'diagnostic') return `[${e.at}] 環境診断`;
  return '';
}

async function blobArtifact(name) {
  const r = await fetch('/api/artifact/' + encodeURIComponent(name), { headers: { Authorization: 'Bearer ' + token } });
  if (!r.ok) throw new Error('保存ファイルを開けませんでした');
  return r.blob();
}

async function loadAudio(r, play = false) {
  const blob = await blobArtifact(r.filename);
  if (audioURL) URL.revokeObjectURL(audioURL);
  audioURL = URL.createObjectURL(blob);
  $('audio').src = audioURL;
  $('audio').classList.remove('hidden');
  $('audioNote').textContent = (names[r.preset] || r.preset) + ' / ' + (r.label || 'メモなし') + (r.demo ? ' ・テスト音' : '');
  if (play) await $('audio').play();
}

function renderResults(rows) {
  // Compare table removed in 3-tab UI; keep latest audio playback in sidebar.
}

function clock() {
  if (!latest) return;
  const s = latest;
  if (s.busy && s.job_started) {
    $('elapsed').textContent = n((Date.now() - s.job_started) / 1000, 1) + ' s';
  } else if (lastPhase !== s.phase) {
    $('elapsed').textContent = s.job_started ? n((Date.now() - s.job_started) / 1000, 1) + ' s' : '—';
  }
  lastPhase = s.phase;
  if (s.worker_alive) {
    const age = Math.max(0, (Date.now() - s.last_heartbeat) / 1000);
    $('heartbeat').textContent = age > 6
      ? `エンジンの応答を ${n(age, 0)}秒 確認できていません。必要なら VRAM 解放を使用してください。`
      : `エンジン応答 ${n(age, 0)}秒前 / 進捗更新から ${n(s.progress_age_s, 0)}秒。`;
  } else {
    $('heartbeat').textContent = '推論プロセスは停止中です（生成または API 受信時に自動起動）。';
  }
}

async function pollOnce() {
  const s = await api('state');
  latest = s;
  connected = true;
  $('connection').classList.add('hidden');
  $('demoBanner').classList.toggle('hidden', !s.demo);
  updateBusy(s);
  renderDiagnostic(s.diagnostic);
  if (s.api) renderApiStatus(s.api);
  if (s.line) renderLineQuickStatus(s.line);
  if (currentTab === 'line') {
    lineRefreshCounter = (lineRefreshCounter + 1) % 15;
    if (lineRefreshCounter === 0) {
      loadLineStatus(false, false).catch(() => {});
    }
  }
  $('events').textContent = (s.events || []).map(eventText).filter(Boolean).slice(-22).join('\n');
  const rows = s.results || [], key = rows.map(r => r.filename).join('|');
  if (key !== lastResult) {
    const shouldPlay = pendingAuditionPlay;
    lastResult = key;
    results = rows;
    renderResults(rows);
    renderMetrics(rows[0]);
    if (rows[0]) {
      if (shouldPlay) {
        pendingAuditionPlay = false;
        loadAudio(rows[0], true).then(() => {
          $('voiceActionMsg').textContent = '試聴音声を再生しています（右側のプレーヤーでも再再生できます）。';
        }).catch(() => {
          $('voiceActionMsg').textContent = '試聴音声を作成しました。右側のプレーヤーから再生してください。';
        });
      } else {
        loadAudio(rows[0], false).catch(e => showError(e.message));
      }
    }
  } else if (!s.busy && pendingAuditionPlay) {
    pendingAuditionPlay = false;
    if (s.phase === 'cancelled') {
      $('voiceActionMsg').textContent = '試聴をキャンセルしました。';
    } else if (s.error) {
      $('voiceActionMsg').textContent = '';
    }
  }
  clock();
}

async function pollLoop() {
  if (!token) return;
  try { await pollOnce(); }
  catch (e) {
    connected = false;
    $('connection').textContent = 'アプリとの接続を確認できません。 ' + e.message;
    $('connection').classList.remove('hidden');
  }
  if (token) setTimeout(pollLoop, 700);
}

async function init() {
  if (!token) {
    $('connection').textContent = 'IrodoriLab.exe から画面を開いてください。';
    $('connection').classList.remove('hidden');
    return;
  }
  try {
    const v = await api('config');
    for (const k of [...configStrings, ...configNumbers]) {
      const el = $(k);
      if (el) el.value = v.config[k] ?? '';
    }
    if (v.config.speech_cpp_device && $('speech_cpp_device')) {
      const sel = $('speech_cpp_device');
      if (![...sel.options].some(o => o.value === v.config.speech_cpp_device)) {
        const opt = document.createElement('option');
        opt.value = v.config.speech_cpp_device;
        opt.textContent = v.config.speech_cpp_device;
        sel.appendChild(opt);
      }
      sel.value = v.config.speech_cpp_device;
    }
    for (const k of configBooleans) {
      const el = $(k);
      if (el) el.checked = Boolean(v.config[k]);
    }
    voiceMode = v.config.voice_mode || 'custom';
    activeVoiceSlot = v.config.active_voice_slot || 'V-01';
    selectedSlotId = activeVoiceSlot || 'V-01';
    if (Array.isArray(v.lan_ips)) {
      lanIPs = v.lan_ips;
      populateLanIPs();
    }
    $('dataDir').textContent = '保存先: ' + v.data_dir;
    updateDurationScaleLabel();
    note();
    await refreshVoices().catch(() => {});
    await pollOnce();
    pollLoop();
  } catch (e) {
    showError(e.message);
  }
}

/* ==================== LINE BRIDGE TAB ==================== */
function showLineError(msg) {
  const box = $('lineErrorBox');
  if (!box) return;
  if (msg) {
    box.textContent = msg;
    box.classList.remove('hidden');
  } else {
    box.classList.add('hidden');
  }
}

function setInlineBadge(id, text, cls) {
  const el = $(id);
  if (!el) return;
  el.textContent = text;
  el.className = 'badge-inline' + (cls ? ' ' + cls : '');
}

function renderLineQuickStatus(q) {
  const badge = $('lineHeaderBadge');
  if (!badge || !q) return;
  if (q.webhook_error) {
    badge.textContent = '▲ LINE Webhook エラー';
    badge.className = 'pill api-badge stopped';
  } else if (q.webhook_active) {
    badge.textContent = `● LINE: 自動${q.enabled ? 'ON' : 'OFF'} · Webhook待機`;
    badge.className = 'pill api-badge running';
  } else if (q.enabled) {
    badge.textContent = `● LINE: 自発ON (${q.today_sent || 0}/${q.daily_count || 6})`;
    badge.className = 'pill api-badge running';
  } else {
    badge.textContent = '○ LINE: 停止中';
    badge.className = 'pill api-badge stopped';
  }
}

function updateLineTailscaleCmd() {
  const pre = $('lineTailscaleCmd');
  const portEl = $('line_webhook_port');
  if (!pre || !portEl) return;
  const p = Number(portEl.value) || 18091;
  pre.textContent = `tailscale funnel --bg --https=443 http://127.0.0.1:${p}`;
}

function formatLineTime(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString('ja-JP', { hour: '2-digit', minute: '2-digit' });
}

function slotStatusText(st) {
  switch (st) {
    case 'sent': return ['送信済', 'ok'];
    case 'pending': return ['待機中', ''];
    case 'skipped_missed': return ['過去枠スキップ', 'warn'];
    case 'skipped_limit': return ['月間上限停止', 'warn'];
    case 'skipped_busy': return ['会話中延期', 'warn'];
    case 'failed': return ['失敗', 'err'];
    default: return [st || '—', ''];
  }
}

function splitCommaList(str) {
  return String(str || '').split(/[,\u3001]/).map(s => s.trim()).filter(Boolean);
}

function renderLineSlots(slots) {
  const tbody = $('lineSlotsBody');
  if (!tbody) return;
  tbody.replaceChildren();
  if (!slots || !slots.length) {
    const tr = document.createElement('tr');
    const td = document.createElement('td');
    td.colSpan = 4;
    td.className = 'empty';
    td.textContent = 'スケジュール枠がありません';
    tr.appendChild(td);
    tbody.appendChild(tr);
    return;
  }
  for (const sl of slots) {
    const tr = document.createElement('tr');
    const tdIdx = document.createElement('td');
    tdIdx.textContent = '#' + (Number(sl.index || 0) + 1);

    const tdTime = document.createElement('td');
    tdTime.textContent = formatLineTime(sl.scheduled_at);

    const tdStatus = document.createElement('td');
    const [lbl, cls] = slotStatusText(sl.status);
    const span = document.createElement('span');
    span.className = 'badge-inline' + (cls ? ' ' + cls : '');
    span.textContent = lbl;
    tdStatus.appendChild(span);

    const tdDetail = document.createElement('td');
    tdDetail.textContent = sl.message_preview || sl.topic_summary || sl.error || '予定時刻待ち';

    tr.append(tdIdx, tdTime, tdStatus, tdDetail);
    tbody.appendChild(tr);
  }
}

function renderLineSnapshot(d, fillForm) {
  if (!d) return;
  showLineError('');
  const cfg = d.config || {};
  const sec = d.secrets || {};
  const dev = d.device || {};
  const st = d.state || {};

  // KPI cards
  if (dev.reachable) {
    $('lineDeviceKpi').textContent = `接続OK（Slot ${dev.slot || 1}）`;
    $('lineDeviceKpiSub').textContent = `${dev.device_url || '—'} / ${dev.active_state || 'Idle'}`;
  } else if (dev.paired) {
    $('lineDeviceKpi').textContent = 'ペアリング済（未確認/オフライン）';
    $('lineDeviceKpiSub').textContent = dev.error || dev.device_url || '接続テストで確認してください';
  } else {
    $('lineDeviceKpi').textContent = '未ペアリング';
    $('lineDeviceKpiSub').textContent = dev.device_url || 'URL入力後に6桁ペアリングしてください';
  }

  const lineOK = sec.has_channel_access_token && sec.has_channel_secret && sec.has_user_id;
  $('lineAutoKpi').textContent = `${lineOK ? '認証済' : '認証未設定'} / ${cfg.enabled ? '自発ON' : '自発OFF'}`;
  $('lineTodayKpi').textContent = `本日 ${d.today_sent_count || 0}/${cfg.daily_count || 6} · 今月 ${st.monthly_push_used || 0}/${cfg.monthly_push_limit || 190}`;

  if (d.webhook_active) {
    $('lineWebhookKpi').textContent = '待ち受け中';
    $('lineWebhookKpiSub').textContent = d.webhook_url || `http://127.0.0.1:${cfg.webhook_port || 18091}/line/webhook`;
    if ($('lineWebhookTag')) $('lineWebhookTag').textContent = `待機 :${cfg.webhook_port || 18091}`;
  } else if (d.webhook_error) {
    $('lineWebhookKpi').textContent = '起動エラー';
    $('lineWebhookKpiSub').textContent = d.webhook_error;
    if ($('lineWebhookTag')) $('lineWebhookTag').textContent = 'エラー';
  } else {
    $('lineWebhookKpi').textContent = '停止中';
    $('lineWebhookKpiSub').textContent = `ポート ${cfg.webhook_port || 18091}（必要なとき ON）`;
    if ($('lineWebhookTag')) $('lineWebhookTag').textContent = '停止中';
  }

  // Inline badges
  setInlineBadge('linePairStatusPill', dev.paired ? `ペアリング済 (${sec.codie_user_id_masked || 'OK'})` : '未ペアリング', dev.paired ? 'ok' : 'warn');
  setInlineBadge('lineTokenBadge', sec.has_channel_access_token ? `設定済 (${sec.channel_access_token_masked})` : '未設定', sec.has_channel_access_token ? 'ok' : 'warn');
  setInlineBadge('lineSecretBadge', sec.has_channel_secret ? `設定済 (${sec.channel_secret_masked})` : '未設定', sec.has_channel_secret ? 'ok' : 'warn');
  setInlineBadge('lineUserBadge', sec.has_user_id ? `設定済 (${sec.user_id_masked})` : '未設定', sec.has_user_id ? 'ok' : 'warn');

  renderLineQuickStatus({
    enabled: Boolean(cfg.enabled),
    webhook_enabled: Boolean(cfg.webhook_enabled),
    webhook_active: Boolean(d.webhook_active),
    webhook_port: cfg.webhook_port || 18091,
    today_sent: d.today_sent_count || 0,
    daily_count: cfg.daily_count || 6,
    webhook_error: d.webhook_error || ''
  });

  renderLineSlots(st.slots || []);

  const gSel = $('line_group_target_select');
  const knownGroups = Array.isArray(st.known_groups) ? st.known_groups : [];
  if (gSel) {
    const prevVal = ($('line_group_proactive_target_id')?.value || cfg.group_proactive_target_id || '').trim();
    gSel.replaceChildren();
    const defOpt = document.createElement('option');
    defOpt.value = '';
    defOpt.textContent = knownGroups.length ? '自動選択（最新グループを優先）' : '自動選択（グループ発言・参加後に自動検出）';
    gSel.appendChild(defOpt);
    for (const g of knownGroups) {
      const opt = document.createElement('option');
      opt.value = g.id || '';
      const tail = String(g.id || '').slice(-4);
      opt.textContent = `${g.name ? g.name + ' ' : (g.type || 'group') + ' '}(****${tail})`;
      gSel.appendChild(opt);
    }
    if (prevVal && [...gSel.options].some(o => o.value === prevVal)) {
      gSel.value = prevVal;
    } else {
      gSel.value = '';
    }
  }
  if ($('lineKnownGroupsHint')) {
    $('lineKnownGroupsHint').textContent = knownGroups.length
      ? `検出済みグループ: ${knownGroups.length}件 · 1対1の画像添付解析（1MiB自動圧縮）およびグループ自発会話（記憶非共有）に対応`
      : 'まだグループが検出されていません（Bot参加グループで誰かが1回発言すると自動登録されます） · 1対1の画像添付解析対応';
  }

  if (fillForm) {
    if ($('line_device_url')) $('line_device_url').value = cfg.device_url || '';
    if ($('line_enabled')) $('line_enabled').checked = Boolean(cfg.enabled);
    if ($('line_daily_count')) $('line_daily_count').value = cfg.daily_count ?? 6;
    if ($('line_start_hour')) $('line_start_hour').value = cfg.start_hour ?? 8;
    if ($('line_end_hour')) $('line_end_hour').value = cfg.end_hour ?? 23;
    if ($('line_monthly_push_limit')) $('line_monthly_push_limit').value = cfg.monthly_push_limit ?? 190;
    if ($('line_weather_city')) $('line_weather_city').value = cfg.weather_city || '';
    if ($('line_topic_keywords')) $('line_topic_keywords').value = (cfg.topic_keywords || []).join(', ');
    if ($('line_save_device_history')) $('line_save_device_history').checked = Boolean(cfg.save_to_device_history);
    if ($('line_webhook_enabled')) $('line_webhook_enabled').checked = Boolean(cfg.webhook_enabled);
    if ($('line_webhook_port')) $('line_webhook_port').value = cfg.webhook_port ?? 18091;
    if ($('line_reply_speech')) $('line_reply_speech').value = cfg.reply_speech || 'none';
    if ($('line_allow_only_user')) $('line_allow_only_user').checked = Boolean(cfg.allow_only_configured_user);
    if ($('line_fallback_push')) $('line_fallback_push').checked = Boolean(cfg.fallback_push_on_reply_timeout);
    if ($('line_group_enabled')) $('line_group_enabled').checked = Boolean(cfg.group_enabled);
    if ($('line_group_reply_without_mention')) $('line_group_reply_without_mention').checked = Boolean(cfg.group_reply_without_mention);
    if ($('line_group_proactive_enabled')) $('line_group_proactive_enabled').checked = Boolean(cfg.group_proactive_enabled);
    if ($('line_group_proactive_target_id')) $('line_group_proactive_target_id').value = cfg.group_proactive_target_id || '';
    if (gSel) gSel.value = cfg.group_proactive_target_id || '';
    if ($('line_group_triggers')) $('line_group_triggers').value = (cfg.group_trigger_words || []).join(', ');
    updateLineTailscaleCmd();
  }
  const logs = (d.events || []).map(ev => `[${ev.time}] ${ev.level ? ev.level.toUpperCase() + ': ' : ''}${ev.message}`);
  if ($('lineEventsLog')) {
    $('lineEventsLog').textContent = logs.length ? logs.slice(-30).join('\n') : 'まだ LINE イベントはありません。';
  }
}

async function loadLineStatus(probeDevice, fillForm) {
  const path = probeDevice ? 'line/status?probe=1' : 'line/status';
  const d = await api(path);
  renderLineSnapshot(d, fillForm);
  return d;
}

function gatherLinePayload() {
  return {
    config: {
      enabled: Boolean($('line_enabled')?.checked),
      daily_count: Number($('line_daily_count')?.value || 6),
      start_hour: Number($('line_start_hour')?.value ?? 8),
      end_hour: Number($('line_end_hour')?.value || 23),
      monthly_push_limit: Number($('line_monthly_push_limit')?.value || 190),
      weather_city: ($('line_weather_city')?.value || '').trim(),
      topic_keywords: splitCommaList($('line_topic_keywords')?.value),
      save_to_device_history: Boolean($('line_save_device_history')?.checked),
      device_url: ($('line_device_url')?.value || '').trim().replace(/\/+$/, ''),
      webhook_enabled: Boolean($('line_webhook_enabled')?.checked),
      webhook_port: Number($('line_webhook_port')?.value || 18091),
      reply_speech: $('line_reply_speech')?.value || 'none',
      allow_only_configured_user: Boolean($('line_allow_only_user')?.checked),
      group_enabled: Boolean($('line_group_enabled')?.checked),
      group_reply_without_mention: Boolean($('line_group_reply_without_mention')?.checked),
      group_proactive_enabled: Boolean($('line_group_proactive_enabled')?.checked),
      group_proactive_target_id: ($('line_group_proactive_target_id')?.value || '').trim(),
      group_trigger_words: splitCommaList($('line_group_triggers')?.value),
      fallback_push_on_reply_timeout: Boolean($('line_fallback_push')?.checked)
    },
    secrets: {
      channel_access_token: ($('line_channel_token')?.value || '').trim(),
      channel_secret: ($('line_channel_secret')?.value || '').trim(),
      user_id: ($('line_user_id')?.value || '').trim()
    }
  };
}

function protectLine(fn) {
  return async (...args) => {
    try {
      showLineError('');
      await fn(...args);
    } catch (e) {
      showLineError(String(e.message || e));
    }
  };
}

if ($('line_webhook_port')) {
  $('line_webhook_port').oninput = updateLineTailscaleCmd;
}
if ($('line_group_target_select')) {
  $('line_group_target_select').onchange = () => {
    if ($('line_group_proactive_target_id')) {
      $('line_group_proactive_target_id').value = $('line_group_target_select').value;
    }
  };
}
if ($('lineRefreshBtn')) {
  $('lineRefreshBtn').onclick = protectLine(async () => {
    await loadLineStatus(true, false);
    $('linePairMsg').textContent = '最新状態を確認しました。';
  });
}
if ($('linePairBeginBtn')) {
  $('linePairBeginBtn').onclick = protectLine(async () => {
    const url = ($('line_device_url').value || '').trim();
    if (!url) throw new Error('CODE27 本体の URL を入力してください。');
    $('linePairMsg').textContent = 'CODE27 本体へペアリングコードを要求しています…';
    const res = await api('line/pair/begin', { device_url: url });
    renderLineSnapshot(res.snapshot, false);
    $('linePairMsg').textContent = 'CODE27 本体画面に表示された 6 桁コードを入力して「確定」を押してください。';
  });
}
if ($('linePairConfirmBtn')) {
  $('linePairConfirmBtn').onclick = protectLine(async () => {
    const code = ($('linePairCode').value || '').trim();
    if (!code) throw new Error('6 桁のペアリングコードを入力してください。');
    $('linePairMsg').textContent = 'ペアリングを確定しています…';
    const res = await api('line/pair/confirm', { pairing_code: code });
    $('linePairCode').value = '';
    renderLineSnapshot(res.snapshot, true);
    $('linePairMsg').textContent = 'ペアリングが完了し、暗号化保存しました。';
  });
}
if ($('lineDeviceTestBtn')) {
  $('lineDeviceTestBtn').onclick = protectLine(async () => {
    $('linePairMsg').textContent = 'CODE27 本体へ接続確認しています…';
    const res = await api('line/device/test', {});
    const ds = res.device || {};
    $('linePairMsg').textContent = ds.reachable
      ? `接続成功: Slot ${ds.slot} / 状態 ${ds.active_state || 'Idle'}`
      : `接続未確認: ${ds.error || '到達できません'}`;
    await loadLineStatus(true, false);
  });
}
if ($('lineTestTopicsBtn')) {
  $('lineTestTopicsBtn').onclick = protectLine(async () => {
    $('lineActionStatus').textContent = '天気・興味キーワード・最新ニュースを取得しています…';
    const res = await api('line/test/topics', {});
    const tp = res.topics || {};
    const lines = [`地域: ${tp.city || '—'}`];
    if (tp.weather) {
      lines.push(`天気: ${tp.weather.condition} / ${tp.weather.temperature_c}℃ (今日 ${tp.weather.today_condition})`);
      if (tp.weather.raining_now) lines.push('※現在雨が降っています');
      else if (tp.weather.rain_expected_soon) lines.push(`※${tp.weather.rain_start_hour || 'これから'}から雨予報`);
    } else if (tp.weather_error) {
      lines.push('天気取得エラー: ' + tp.weather_error);
    }
    if (Array.isArray(tp.interest_news) && tp.interest_news.length) {
      lines.push('\n興味キーワード最新情報:');
      for (const it of tp.interest_news.slice(0, 5)) {
        lines.push(`- [${it.query || '興味'}] ${it.title}`);
      }
    } else if (tp.interest_error) {
      lines.push('\n興味キーワード取得エラー: ' + tp.interest_error);
    }
    if (Array.isArray(tp.trend_news) && tp.trend_news.length) {
      lines.push('\nトレンド・暮らしの話題:');
      for (const it of tp.trend_news.slice(0, 4)) {
        lines.push(`- [${it.query || 'トレンド'}] ${it.title}`);
      }
    }
    if (Array.isArray(tp.news) && tp.news.length) {
      lines.push('\n一般ニュース候補:');
      for (const it of tp.news.slice(0, 4)) {
        lines.push(`- [${it.source}] ${it.title}`);
      }
    } else if (tp.news_error) {
      lines.push('\nニュース取得エラー: ' + tp.news_error);
    }
    $('lineTestOutput').textContent = lines.join('\n');
    $('lineActionStatus').textContent = '天気＆話題の取得が完了しました（LINE 送信なし）。';
  });
}
if ($('lineTestPreviewBtn')) {
  $('lineTestPreviewBtn').onclick = protectLine(async () => {
    const mode = $('line_test_mode')?.value || 'auto';
    const target = $('line_test_target')?.value || 'user';
    $('lineActionStatus').textContent = 'CODE27 で話題プレビューを生成しています…（LINE 送信なし）';
    const res = await api('line/test/preview', { mode, target });
    const r = res.result || {};
    const targetLabel = target === 'group' ? 'グループ' : '1対1';
    $('lineTestOutput').textContent = `【対象: ${targetLabel} / 話題】${r.selection?.summary || r.selection?.mode || '—'}\n\n【生成メッセージ】\n${r.message || '—'}`;
    $('lineActionStatus').textContent = '話題プレビューを生成しました（無料枠消費 0）。';
  });
}
if ($('lineTestPushBtn')) {
  $('lineTestPushBtn').onclick = protectLine(async () => {
    const mode = $('line_test_mode')?.value || 'auto';
    const target = $('line_test_target')?.value || 'user';
    const targetLabel = target === 'group' ? 'グループチャット' : '個人チャット(1対1)';
    if (!confirm(`生成したメッセージを今すぐ「${targetLabel}」へ 1 通送信しますか？（月間 Push 枠を 1 通使用します）`)) return;
    $('lineActionStatus').textContent = 'メッセージを生成して LINE へ送信しています…';
    const res = await api('line/test/push', { mode, target });
    const r = res.result || {};
    $('lineTestOutput').textContent = `【送信完了 (${targetLabel} / ${r.monthly_push_used}/${r.monthly_limit}通)】\n話題: ${r.selection?.summary || '—'}\n\n${r.message || ''}`;
    $('lineActionStatus').textContent = 'LINE へ 1 通送信しました！';
    if (res.snapshot) renderLineSnapshot(res.snapshot, false);
  });
}
if ($('lineTestPingBtn')) {
  $('lineTestPingBtn').onclick = protectLine(async () => {
    const text = ($('line_ping_text')?.value || '').trim();
    $('lineActionStatus').textContent = 'LINE へ疎通テストを送信しています…';
    const res = await api('line/test/ping', { text });
    $('lineActionStatus').textContent = `LINE 疎通テストを送信しました（今月 ${res.monthly_push_used} 通目）。`;
    if (res.snapshot) renderLineSnapshot(res.snapshot, false);
  });
}
if ($('lineRerollBtn')) {
  $('lineRerollBtn').onclick = protectLine(async () => {
    const res = await api('line/schedule/reroll', {});
    if (res.snapshot) renderLineSnapshot(res.snapshot, false);
    $('lineActionStatus').textContent = '本日の未送信枠時刻を再抽選しました。';
  });
}
if ($('lineCopyTailscaleBtn')) {
  $('lineCopyTailscaleBtn').onclick = protectLine(async () => {
    await navigator.clipboard.writeText($('lineTailscaleCmd').textContent);
    $('lineSaveNote').textContent = 'Tailscale Funnel コマンドをコピーしました。';
  });
}
if ($('lineSaveBtn')) {
  $('lineSaveBtn').onclick = protectLine(async () => {
    const payload = gatherLinePayload();
    const res = await api('line/settings', payload);
    if ($('line_channel_token')) $('line_channel_token').value = '';
    if ($('line_channel_secret')) $('line_channel_secret').value = '';
    if ($('line_user_id')) $('line_user_id').value = '';
    renderLineSnapshot(res.snapshot, true);
    $('lineSaveNote').textContent = 'LINE 設定と認証情報を暗号化保存し、Webhook 状態を反映しました。';
  });
}

setInterval(clock, 250);
init();
