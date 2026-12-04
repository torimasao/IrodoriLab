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

setInterval(clock, 250);
init();
