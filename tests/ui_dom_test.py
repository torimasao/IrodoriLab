"""Offline Chromium DOM tests; mocked API, no localhost-policy bypass.
This is NOT a browser-to-real-server or real-TTS integration test.
"""
import base64
import io
import json
from pathlib import Path
import re
import shutil
import wave
from playwright.sync_api import sync_playwright, expect
ROOT=Path(__file__).resolve().parents[1]
web=ROOT/'source'/'web'
html=(web/'index.html').read_text(encoding='utf-8')
html=re.sub(r'<link[^>]+>|<script[^>]*></script>','',html)
css=(web/'style.css').read_text(encoding='utf-8')
js=(web/'app.js').read_text(encoding='utf-8')
audio=io.BytesIO()
with wave.open(audio,'wb') as w:
    w.setparams((1,2,16000,0,'NONE','not compressed'));w.writeframes(bytes(16000))
audio64=base64.b64encode(audio.getvalue()).decode()
mock=r'''
Object.defineProperty(window,'sessionStorage',{value:{getItem:()=> 'offline-dom-token',setItem:()=>{}}});
history.replaceState=()=>{};
window.__cfg={python:'C:\\Irodori\\.venv\\Scripts\\python.exe',source_dir:'C:\\Irodori',cache_dir:'C:\\Models\\huggingface',checkpoint:'',preset:'mf',device:'cuda',codec_device:'cuda',graphs:true,allow_download:false,max_graphs:2,graph_budget_mib:512,free_guard_mib:2048,bucket_frames:0,idle_unload_seconds:180};
window.__state={phase:'idle',busy:false,demo:true,worker_alive:false,error:'',events:[],results:[],last_heartbeat:Date.now()};
let timer;
const reply=(v)=>Promise.resolve(new Response(JSON.stringify(v),{status:200,headers:{'Content-Type':'application/json'}}));
window.fetch=(url,options={})=>{
 const s=window.__state,body=options.body?JSON.parse(options.body):null;
 s.last_heartbeat=Date.now();
 if(url==='/api/config') {if(body)window.__cfg=body;return reply(body?{ok:true}:{config:window.__cfg,data_dir:'C:\\IrodoriLab\\data'});}
 if(url==='/api/state')return reply(s);
 if(url==='/api/diagnose'){
  s.busy=true;s.worker_alive=true;s.phase='diagnosing';s.job_started=Date.now();
  setTimeout(()=>{s.busy=false;s.phase='diagnosed';s.worker_alive=false;s.diagnostic={demo:true,python:'3.11 (mock)',api_compatible:true};},200);
  return reply({ok:true});
 }
 if(url==='/api/generate'){
  s.busy=true;s.error='';s.worker_alive=true;s.phase='demo';s.job_started=Date.now();s.step={completed:1,total:4};
  timer=setTimeout(()=>{s.busy=false;s.phase='ready';s.results.unshift({filename:'a'.repeat(32)+'.wav',preset:'DEMO-NOT-TTS',label:'DOM MOCK ONLY',repeat:1,synthesis_seconds:1.5,audio_seconds:.5,graph_replays_this_run:0,graph_captures_this_run:0,memory_after:{},graph:{},demo:true});},1500);
  return reply({ok:true});
 }
 if(url==='/api/cancel'){clearTimeout(timer);s.busy=false;s.phase='cancelled';return reply({ok:true});}
 if(url==='/api/stop'){clearTimeout(timer);s.busy=false;s.phase='stopped';s.worker_alive=false;return reply({ok:true});}
 if(url==='/api/exit')return reply({ok:true});
 if(url.startsWith('/api/artifact/'))return Promise.resolve(new Response(Uint8Array.from(atob('__AUDIO__'),c=>c.charCodeAt(0)),{status:200,headers:{'Content-Type':'audio/wav'}}));
 return reply({ok:true});
};
'''.replace('__AUDIO__',audio64)
checks=[]
def check(name,ok=True):
    assert ok,name
    checks.append({'test':name,'passed':True})
with sync_playwright() as p:
    browser=p.chromium.launch(executable_path=shutil.which('chromium'),headless=True,args=['--no-sandbox'])
    page=browser.new_page(viewport={'width':1440,'height':1100})
    errors=[];page.on('pageerror',lambda e:errors.append(str(e)))
    page.set_content(html)
    page.add_style_tag(content=css)
    page.add_script_tag(content=mock)
    page.add_script_tag(content=js)
    expect(page.locator('#preset')).to_have_value('mf')
    check('MF baseline is default')
    expect(page.locator('#demoBanner')).to_be_visible()
    check('demo warning is visible')
    page.locator('#diagnose').click()
    expect(page.locator('#diagnosticBox')).to_be_visible(timeout=10000)
    check('diagnosis displayed')
    page.locator('#generate').click()
    expect(page.locator('#spinner')).to_be_visible()
    expect(page.locator('#generate')).to_be_disabled()
    expect(page.locator('#preset')).to_be_disabled()
    check('busy and duplicate-click controls')
    t1=page.locator('#spinner').evaluate('(e)=>getComputedStyle(e).transform')
    page.wait_for_timeout(180)
    t2=page.locator('#spinner').evaluate('(e)=>getComputedStyle(e).transform')
    check('spinner CSS actually animates',t1!=t2)
    expect(page.locator('#phase')).to_have_text('\u4f5c\u6210\u304c\u5b8c\u4e86\u3057\u307e\u3057\u305f',timeout=10000)
    expect(page.locator('#spinner')).to_be_hidden()
    expect(page.locator('#audio')).to_be_visible()
    check('success UI and audio controls')
    page.locator('#generate').click();expect(page.locator('#spinner')).to_be_visible();page.locator('#cancel').click()
    expect(page.locator('#phase')).to_have_text('\u30ad\u30e3\u30f3\u30bb\u30eb\u3057\u307e\u3057\u305f',timeout=10000)
    expect(page.locator('#spinner')).to_be_hidden()
    check('cancel state stays visible')
    page.locator('#steps').fill('4');page.locator('#preset').select_option('rf_int8');expect(page.locator('#steps')).to_have_value('0')
    check('switching to RF resets step count')
    check('CSV formula injection quoted',page.evaluate('csvCell("=1+1")').startswith('"\''))
    page.evaluate("renderResults([{preset:'mf',filename:'x.wav',label:'<img src=x onerror=alert(1)>'}])")
    check('labels rendered as text, not HTML',page.locator('#results img').count()==0)
    page.evaluate("__state.error='Simulated engine error';__state.phase='error';__state.busy=false")
    expect(page.locator('#errorBox')).to_have_text('Simulated engine error',timeout=10000)
    expect(page.locator('#spinner')).to_be_hidden()
    check('error stops busy indicator and is visible')
    page.locator('#stop').click();expect(page.locator('#engineBadge')).to_have_text('\u30a8\u30f3\u30b8\u30f3\u672a\u8d77\u52d5',timeout=10000)
    check('stop response changes engine badge')
    page.set_viewport_size({'width':760,'height':1000})
    check('responsive no page-level horizontal overflow',page.evaluate('document.documentElement.scrollWidth<=document.documentElement.clientWidth'))
    check('no uncaught JavaScript errors',not errors)
    # Fresh preview contains no fabricated performance measurements.
    preview=browser.new_page(viewport={'width':1440,'height':1100})
    preview.set_content(html);preview.add_style_tag(content=css);preview.add_script_tag(content=mock);preview.add_script_tag(content=js)
    expect(preview.locator('#preset')).to_have_value('mf')
    preview.locator('#preset').select_option('mf_int8')
    preview.locator('#runtimeDetails').evaluate('(e)=>e.open=false')
    preview.screenshot(path=str(ROOT/'docs'/'UI-preview.png'),full_page=True)
    browser.close()
(ROOT/'docs'/'ui-dom-results.json').write_text(json.dumps({'mode':'Offline DOM + mock API; not real server/TTS','tests':checks},indent=2),encoding='utf-8')
print(json.dumps({'passed':len(checks),'tests':checks},indent=2))
