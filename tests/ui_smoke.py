"""Browser integration test. Explicit DEMO mode, never a real TTS benchmark."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
from playwright.sync_api import sync_playwright, expect

ROOT = Path(__file__).resolve().parents[1]
BINARY = Path(__import__('os').environ.get('IRODORI_LAB_TEST_BINARY', str(ROOT.parent / 'irodori-lab-linux')))
report = []

def check(name, condition=True):
    assert condition, name
    report.append({'test':name,'passed':True})

with tempfile.TemporaryDirectory(prefix='irodori-ui-') as tmp:
    proc = subprocess.Popen([str(BINARY),'--demo','--data-dir',tmp,'--no-browser','--no-idle-exit'],stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,env={**__import__('os').environ,'IRODORI_LAB_PYTHON':sys.executable})
    try:
        assert proc.stdout.readline().startswith('Irodori Lab')
        url=proc.stdout.readline().strip()
        token=url.split('#')[1]
        base=url.split('/#')[0]
        with sync_playwright() as p:
            browser=p.chromium.launch(executable_path=__import__('shutil').which('chromium'),headless=True,args=['--no-sandbox'])
            page=browser.new_page(viewport={'width':1440,'height':1100},device_scale_factor=1)
            console_errors=[]
            page.on('pageerror',lambda e:console_errors.append(str(e)))
            page.goto(url,wait_until='networkidle')
            expect(page.locator('#preset')).to_have_value('mf')
            check('default preset remains existing MF')
            expect(page.locator('#demoBanner')).to_be_visible()
            check('demo mode visibly labeled')
            check('token removed from URL', '#' not in page.url)
            page.locator('#diagnose').click()
            expect(page.locator('#phase')).to_have_text('\u8a3a\u65ad\u304c\u5b8c\u4e86\u3057\u307e\u3057\u305f',timeout=10000)
            expect(page.locator('#diagnosticBox')).to_be_visible()
            check('diagnosis completes and displays result')
            page.locator('#generate').click()
            expect(page.locator('#spinner')).to_be_visible(timeout=10000)
            expect(page.locator('#generate')).to_be_disabled()
            expect(page.locator('#preset')).to_be_disabled()
            check('busy indicator and duplicate prevention')
            transform1=page.locator('#spinner').evaluate('(e)=>getComputedStyle(e).transform')
            page.wait_for_timeout(170)
            transform2=page.locator('#spinner').evaluate('(e)=>getComputedStyle(e).transform')
            check('spinner actually rotates',transform1!=transform2)
            expect(page.locator('#phase')).to_have_text('\u4f5c\u6210\u304c\u5b8c\u4e86\u3057\u307e\u3057\u305f',timeout=15000)
            expect(page.locator('#spinner')).to_be_hidden()
            expect(page.locator('#results tr')).to_have_count(1)
            expect(page.locator('#audio')).to_be_visible()
            check('success stops spinner and exposes audio/result')
            with page.expect_download() as dl:
                page.locator('#results button').filter(has_text='WAV').click()
            download=dl.value
            check('authenticated WAV download',download.suggested_filename.endswith('.wav'))
            wav=Path(tmp)/'test.wav';download.save_as(wav)
            check('WAV bytes valid',wav.read_bytes().startswith(b'RIFF'))
            with page.expect_download() as dl:
                page.locator('#export').click()
            check('CSV export',dl.value.suggested_filename.endswith('.csv'))
            check('CSV formula injection escaped',page.evaluate('csvCell("=1+1")').startswith('"\''))
            unauthorized=page.request.get(base+'/api/state')
            check('API requires token',unauthorized.status==401)
            foreign=page.request.get(base+'/api/state',headers={'Authorization':'Bearer '+token,'Origin':'https://evil.example'})
            check('foreign Origin rejected',foreign.status==403)
            page.locator('#generate').click()
            expect(page.locator('#spinner')).to_be_visible()
            page.locator('#cancel').click()
            expect(page.locator('#phase')).to_have_text('\u30ad\u30e3\u30f3\u30bb\u30eb\u3057\u307e\u3057\u305f',timeout=10000)
            expect(page.locator('#spinner')).to_be_hidden()
            expect(page.locator('#results tr')).to_have_count(1)
            check('cancel is terminal without producing partial WAV')
            page.locator('#preset').select_option('rf_int8')
            expect(page.locator('#steps')).to_have_value('0')
            check('model switch resets steps to automatic')
            page.locator('#preset').select_option('mf_int8')
            page.locator('#runtimeDetails').evaluate('(e)=>e.open=false')
            page.screenshot(path=str(ROOT/'docs'/'UI-preview.png'),full_page=True)
            page.set_viewport_size({'width':760,'height':1000})
            page.wait_for_timeout(150)
            check('responsive page has no horizontal overflow',page.evaluate('document.documentElement.scrollWidth <= document.documentElement.clientWidth'))
            page.locator('#stop').click()
            expect(page.locator('#engineBadge')).to_have_text('\u30a8\u30f3\u30b8\u30f3\u672a\u8d77\u52d5',timeout=10000)
            check('engine stop releases child process')
            check('no frontend JavaScript exceptions',not console_errors)
            page.locator('#exit').click()
            browser.close()
        proc.wait(timeout=10)
        check('application exit',proc.returncode==0)
    finally:
        if proc.poll() is None:proc.kill();proc.wait(timeout=5)
(ROOT/'docs'/'ui-test-results.json').write_text(json.dumps({'mode':'DEMO test tone, NOT real TTS','tests':report},indent=2),encoding='utf-8')
print(json.dumps({'passed':len(report),'tests':report},indent=2))
