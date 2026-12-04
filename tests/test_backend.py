from __future__ import annotations
import importlib.util
import json
from pathlib import Path
import queue
import socket
import subprocess
import sys
import threading
import time
from types import SimpleNamespace
import pytest
import torch

BACKEND = Path(__file__).resolve().parents[1] / 'source' / 'backend'
sys.path.insert(0, str(BACKEND))
from policy import validate_config, validate_request, next_bucket, Cancelled
from graphs import signature, map_tensors, copy_tree, pad_forward, GraphAdapter


def config(**kw):
    c = dict(preset='mf', device='cpu', codec_device='cpu', graphs=False,
             python=sys.executable, source_dir='', cache_dir='', checkpoint='',
             allow_download=False, max_graphs=2, graph_budget_mib=512,
             free_guard_mib=2048, bucket_frames=0, idle_unload_seconds=30)
    return {**c, **kw}


def test_valid_baseline():
    assert validate_config(config())['preset'] == 'mf'


@pytest.mark.parametrize('key,value', [('preset','fp8'),('device','oops'),('codec_device','oops'),
 ('max_graphs',0),('max_graphs',9),('max_graphs',True),('graph_budget_mib',32),
 ('free_guard_mib',100),('bucket_frames',3),('idle_unload_seconds',0),
 ('graphs','true'),('allow_download',1),('checkpoint','unsafe.pt'),('python','a\x00b')])
def test_invalid_configuration(key,value):
    with pytest.raises(ValueError):
        validate_config(config(**{key:value}))


@pytest.mark.parametrize('preset',['mf_int8','mf_int4','rf_int8','rf_int4'])
def test_quant_cpu_rejected(preset):
    with pytest.raises(ValueError,match='CUDA'):
        validate_config(config(preset=preset))


def test_cuda_quant_configuration_valid():
    assert validate_config(config(preset='mf_int8',device='cuda'))['preset']=='mf_int8'


@pytest.mark.parametrize('key,value',[('text',''),('text','x'*1201),('seed',-1),('seed',True),
 ('steps',81),('repeats',0),('repeats',6),('seconds',float('nan')),('seconds',0.1),
 ('caption','a'*501),('reference','/path/that/does/not/exist.wav')])
def test_invalid_request(key,value):
    with pytest.raises((ValueError,FileNotFoundError)):
        validate_request({'text':'test',key:value})


@pytest.mark.parametrize('n,b,result',[(59,4,60),(60,4,60),(61,4,64),(17,0,17),(1,16,16)])
def test_bucket_rounding(n,b,result):
    assert next_bucket(n,b)==result


def test_tensor_signature_includes_constants_shapes_and_dtypes():
    a={'x':torch.ones(2,3),'dt':0.25,'cache':[None,(torch.zeros(1),)]}
    b=map_tensors(a,lambda t:t+7)
    assert signature(a)==signature(b)  # Values copied, not captured as constants.
    assert signature(a)!=signature({**a,'dt':0.5})
    assert signature(a)!=signature({**a,'x':torch.ones(3,2)})
    assert signature(a)!=signature({**a,'x':torch.ones(2,3,dtype=torch.float64)})
    with pytest.raises(TypeError):signature(object())


def test_copy_tree_refreshes_text_masks_kv_and_delta():
    a={'x':torch.ones(1,2),'mask':torch.tensor([[True,False]]),'kv':[(torch.tensor([2.]),torch.tensor([3.]))], 'dt':torch.tensor([.25])}
    static=map_tensors(a,lambda t:t.clone())
    a['x'].fill_(9);a['mask'].fill_(False);a['kv'][0][0].fill_(5);a['dt'].fill_(.5)
    copy_tree(static,a)
    assert torch.equal(static['x'],a['x']) and static['x'].data_ptr()!=a['x'].data_ptr()
    assert not static['mask'].any() and static['kv'][0][0].item()==5
    assert static['dt'].item()==.5


@pytest.mark.parametrize('n,multiple',[(5,4),(8,4),(17,8),(7,0)])
def test_masked_padding_does_not_change_valid_tokens(n,multiple):
    x=torch.randn(2,n,4)
    original={'x_t':x,'latent_mask':None,'t':torch.ones(2)}
    padded,length=pad_forward(original,multiple)
    assert length==n
    assert torch.equal(padded['x_t'][:,:n],x)
    assert original['latent_mask'] is None
    if multiple:
        assert padded['latent_mask'][:,:n].all()
        assert not padded['latent_mask'][:,n:].any()
        # A masked reduction ignores the added positions.
        reduced=(padded['x_t']*padded['latent_mask'][...,None]).sum(1)
        assert torch.allclose(reduced,x.sum(1),atol=1e-6)


class Toy:
    def forward_with_encoded_conditions(self,x_t,t,delta_t=None,context_kv_cache=None,latent_mask=None):
        y=x_t*t[:,None,None]
        if delta_t is not None:y=y+delta_t[:,None,None]
        if context_kv_cache is not None:y=y+context_kv_cache[0][0]
        return y


def test_disabled_graph_adapter_is_exact_and_restorable():
    toy=Toy();before=toy.forward_with_encoded_conditions
    adapter=GraphAdapter(toy,enabled=False);adapter.install()
    x=torch.randn(1,3,2); t=torch.tensor([.5])
    assert torch.equal(toy.forward_with_encoded_conditions(x,t),before(x,t))
    assert adapter.stats()['eager']==1
    adapter.detach();assert toy.forward_with_encoded_conditions==before


def test_graph_cpu_fallback():
    toy=Toy();events=[]
    adapter=GraphAdapter(toy,enabled=True,emit=lambda event,**data:events.append((event,data)))
    x=torch.ones(1,2,2)
    assert torch.equal(adapter.forward(x,torch.ones(1)),x)
    assert adapter.last_reason=='not_cuda'
    assert events[0][1]['reason']=='not_cuda'


def test_cancel_checked_before_inference():
    def cancel():raise Cancelled()
    adapter=GraphAdapter(Toy(),enabled=False,check_cancel=cancel)
    with pytest.raises(Cancelled):adapter.forward(torch.ones(1,1,1),torch.ones(1))
    assert adapter.eager_calls==0


def fake_cuda(monkeypatch,free=8*2**30):
    import graphs
    monkeypatch.setattr(graphs,'all_cuda',lambda _:True)
    monkeypatch.setattr(torch.cuda,'mem_get_info',lambda *a:(free,8*2**30))
    monkeypatch.setattr(torch.cuda,'synchronize',lambda *a:None)
    monkeypatch.setattr(torch.cuda,'empty_cache',lambda:None)


def test_low_memory_skips_capture(monkeypatch):
    fake_cuda(monkeypatch,free=1024*2**20)
    adapter=GraphAdapter(Toy(),enabled=True,free_guard_mib=2048)
    for _ in range(3):adapter.forward(torch.ones(1,1,1),torch.ones(1))
    assert adapter.last_reason=='low_free_memory'
    assert adapter.capture_count==0 and adapter.eager_calls==3


def test_repeated_capture_failures_disable_adapter(monkeypatch):
    fake_cuda(monkeypatch)
    adapter=GraphAdapter(Toy(),enabled=True)
    def fail(*args):raise RuntimeError('test unsupported kernel')
    monkeypatch.setattr(adapter,'_capture',fail)
    for n in [1,2,3]:
        for _ in range(2):adapter.forward(torch.ones(1,n,1),torch.ones(1))
    assert adapter.fallbacks==3 and not adapter.enabled
    assert adapter.last_reason=='disabled_after_failures'


def test_unhealthy_cuda_context_is_not_silently_reused(monkeypatch):
    fake_cuda(monkeypatch)
    adapter=GraphAdapter(Toy(),enabled=True)
    def fail(*args):raise RuntimeError('capture error')
    monkeypatch.setattr(adapter,'_capture',fail)
    adapter.forward(torch.ones(1,1,1),torch.ones(1))
    monkeypatch.setattr(torch.cuda,'synchronize',fail)
    with pytest.raises(RuntimeError,match='unhealthy'):
        adapter.forward(torch.ones(1,1,1),torch.ones(1))


@pytest.mark.skipif(not torch.cuda.is_available(),reason='Requires real NVIDIA CUDA; not available in build environment')
def test_real_cuda_replay_updates_values_and_owns_output():
    toy=Toy(); adapter=GraphAdapter(toy,enabled=True,budget_mib=128,free_guard_mib=256)
    with torch.inference_mode():
        x=torch.randn(1,8,2,device='cuda');t=torch.tensor([.3],device='cuda');dt=torch.tensor([.1],device='cuda')
        args=dict(x_t=x,t=t,delta_t=dt,context_kv_cache=[(torch.tensor([.2],device='cuda'),)])
        for _ in range(3):old=adapter.forward(**args)
        copy=old.clone();args['x_t']=x+3;args['delta_t']=dt+.2
        output=adapter.forward(**args)
        assert torch.allclose(output,toy.forward_with_encoded_conditions(**args))
        assert torch.equal(old,copy)
        assert adapter.replays>=2
        adapter.clear()


@pytest.mark.skipif(not torch.cuda.is_available(),reason='Requires real NVIDIA CUDA; not available in build environment')
def test_real_cuda_capture_failure_restores_stream_and_falls_back_to_eager():
    class Uncapturable:
        def forward_with_encoded_conditions(self,x_t,t):
            # Creating a CUDA tensor from a Python scalar inside stream capture
            # triggers cudaErrorStreamCaptureUnsupported / Invalidated.
            scale=torch.tensor(2.0,device=x_t.device,dtype=x_t.dtype)
            return x_t*scale+t[:,None,None]
    model=Uncapturable();events=[]
    adapter=GraphAdapter(model,enabled=True,budget_mib=128,free_guard_mib=256,
                         emit=lambda event,**data:events.append((event,data)))
    with torch.inference_mode():
        x=torch.randn(1,4,2,device='cuda');t=torch.tensor([.5],device='cuda')
        expected=model.forward_with_encoded_conditions(x_t=x,t=t)
        out1=adapter.forward(x_t=x,t=t)
        out2=adapter.forward(x_t=x,t=t)
        assert torch.allclose(out1,expected)
        assert torch.allclose(out2,expected)
        assert torch.cuda.current_stream(x.device)==torch.cuda.default_stream(x.device)
        assert adapter.fallbacks==1
        assert adapter.last_reason=='capture_failed'
        assert any(e=='graph_notice' and d.get('reason')=='capture_failed' for e,d in events)


def test_timestep_embedding_patch_is_applied_and_restored():
    import types
    import graphs
    mod=types.ModuleType('_fake_irodori_model_for_patch_test')
    def get_timestep_embedding(timestep: torch.Tensor, dim: int) -> torch.Tensor:
        half=dim//2
        freqs=1000.0*torch.exp(-torch.log(torch.tensor(10000.0,device=timestep.device,dtype=torch.float32))*torch.arange(half,device=timestep.device,dtype=torch.float32)/half)
        args=timestep[:,None].float()*freqs[None,:]
        return torch.cat([torch.cos(args),torch.sin(args)],dim=-1).to(timestep.dtype)
    mod.get_timestep_embedding=get_timestep_embedding
    class FakeModel:
        def forward_with_encoded_conditions(self,x_t,t):return x_t
    FakeModel.__module__=mod.__name__
    sys.modules[mod.__name__]=mod
    try:
        model=FakeModel()
        adapter=GraphAdapter(model,enabled=True)
        adapter.install()
        assert mod.get_timestep_embedding is graphs._graph_safe_get_timestep_embedding
        t=torch.tensor([0.25,0.75],dtype=torch.float32)
        assert torch.allclose(mod.get_timestep_embedding(t,64),get_timestep_embedding(t,64),atol=1e-6,rtol=1e-6)
        adapter.detach()
        assert mod.get_timestep_embedding is get_timestep_embedding
    finally:
        sys.modules.pop(mod.__name__,None)


def test_offline_network_guard():
    code="import sys;sys.path.insert(0,sys.argv[1]);from worker import offline_network;import socket;offline_network();s=socket.socket();\ntry:s.connect(('127.0.0.1',1))\nexcept OSError as e: print(str(e))"
    p=subprocess.run([sys.executable,'-c',code,str(BACKEND)],capture_output=True,text=True,timeout=10)
    assert p.returncode==0 and 'offline mode' in p.stdout


def test_worker_demo_jsonl_reuse_cancel_and_files(tmp_path):
    c=tmp_path/'config.json';c.write_text(json.dumps(config()))
    process=subprocess.Popen([sys.executable,str(BACKEND/'worker.py'),'--config',str(c),'--output-dir',str(tmp_path/'out'),'--demo'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
    events=queue.Queue()
    def read():
        for line in process.stdout:events.put(json.loads(line))
    threading.Thread(target=read,daemon=True).start()
    def send(obj):process.stdin.write(json.dumps(obj)+'\n');process.stdin.flush()
    def until(name,timeout=10):
        found=[];end=time.monotonic()+timeout
        while time.monotonic()<end:
            e=events.get(timeout=max(.01,end-time.monotonic()));found.append(e)
            if e['event']==name:return found
        raise AssertionError(name)
    try:
        until('phase')
        send({'action':'synthesize','job_id':'one','request':{'text':'a'}})
        ev=until('finished')
        row=next(e['result'] for e in ev if e['event']=='result')
        assert row['demo'] and (tmp_path/'out'/row['filename']).is_file()
        assert row['preset']=='DEMO-NOT-TTS'
        assert any(e['event']=='heartbeat' for e in ev)
        send({'action':'synthesize','job_id':'two','request':{'text':'b'}})
        until('step');send({'action':'cancel'})
        until('cancelled')
        assert len(list((tmp_path/'out').glob('*.wav')))==1
    finally:
        send({'action':'shutdown'});process.wait(timeout=10)
    assert process.returncode==0


FAKE_RUNTIME = '''
import time, wave, torch
from types import SimpleNamespace
from dataclasses import dataclass
@dataclass
class RuntimeKey:
    checkpoint: str
    model_device: str
    model_precision: str='fp32'
    codec_device: str='cpu'
    codec_precision: str='fp32'
    compile_model: bool=False
    compile_dynamic: bool=False
class SamplingRequest:
    def __init__(self, **kw):self.__dict__.update(kw)
class Model:
    def forward_with_encoded_conditions(self,x_t,t):return x_t+t[:,None,None]
class InferenceRuntime:
    @classmethod
    def from_key(cls,key):
        print('UPSTREAM PRINT MUST NOT POLLUTE JSONL')
        obj=cls();obj.model=Model();obj.model_cfg=SimpleNamespace(flow_parameterization='meanflow');return obj
    def synthesize(self,req,log_fn=None,step_callback=None):
        if log_fn:log_fn('[runtime] prepare_reference: 1 ms')
        for i in range(5):
            if step_callback:step_callback(i,4)
            self.model.forward_with_encoded_conditions(torch.zeros(1,2,2),torch.ones(1))
            time.sleep(0.025)
        return SimpleNamespace(audio=torch.zeros(1,1600),sample_rate=16000,used_seed=req.seed,stage_timings=[('stub',0.1)],messages=[])
def save_wav(path,audio,sample_rate):
    with wave.open(path,'wb') as f:
        f.setparams((1,2,sample_rate,0,'NONE','not compressed'));f.writeframes(bytes(3200))
    return path
def download_hf_checkpoint(source):raise AssertionError('Test must use local checkpoint')
'''


def test_engine_adapter_uses_persistent_runtime_stub(tmp_path):
    safetensors=pytest.importorskip('safetensors.torch')
    pkg=tmp_path/'upstream'/'irodori_tts';pkg.mkdir(parents=True)
    (pkg/'__init__.py').write_text('')
    (pkg/'inference_runtime.py').write_text(FAKE_RUNTIME)
    weights=tmp_path/'model.safetensors'
    safetensors.save_file({'dummy':torch.zeros(1)},str(weights))
    c=tmp_path/'config.json';c.write_text(json.dumps(config(source_dir=str(pkg.parent),checkpoint=str(weights))))
    requests=''.join(json.dumps({'action':'synthesize','job_id':str(i),'request':{'text':'private text','repeats':1}})+'\n' for i in range(2))
    # Keep stdin open while requests finish; closing it intentionally cancels work.
    p=subprocess.Popen([sys.executable,str(BACKEND/'worker.py'),'--config',str(c),'--output-dir',str(tmp_path/'out')],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
    events=queue.Queue()
    threading.Thread(target=lambda:[events.put(json.loads(line)) for line in p.stdout],daemon=True).start()
    all_events=[]
    try:
        for i in range(2):
            p.stdin.write(json.dumps({'action':'synthesize','job_id':str(i),'request':{'text':'private text'}})+'\n');p.stdin.flush()
            while True:
                e=events.get(timeout=30);all_events.append(e)
                if e['event']=='error':raise AssertionError(e)
                if e['event']=='finished':break
        p.stdin.write('{"action":"shutdown"}\n');p.stdin.flush();p.wait(timeout=15)
        stderr=p.stderr.read()
        assert 'UPSTREAM PRINT' in stderr
    finally:
        if p.poll() is None:p.kill();p.wait(timeout=5)
    assert len([e for e in all_events if e['event']=='engine_loaded'])==1
    assert len([e for e in all_events if e['event']=='result'])==2
    for path in (tmp_path/'out').glob('*.json'):
        row=json.loads(path.read_text());assert 'private text' not in path.read_text()
        assert row['audio_seconds']==.1 and row['flow']=='meanflow'
        assert row['graph_replays_this_run']==0


def test_audio_codec_chunking_and_formats():
    from audio_codec import concat_audio_chunks, encode_audio, normalize_response_format, split_text_for_speech
    assert normalize_response_format(None, default='wav') == 'wav'
    assert normalize_response_format('MP3') == 'mp3'
    with pytest.raises(ValueError):
        normalize_response_format('exe')
    chunks = split_text_for_speech('初めまして、お会いできてとても嬉しいです。晴れの日も雨の日も、ずっとそばにいるので、仲良くしてくださいね。', min_chars=40)
    assert chunks == ['初めまして、お会いできてとても嬉しいです。', '晴れの日も雨の日も、ずっとそばにいるので、仲良くしてくださいね。']
    wave_t = torch.ones(1, 1600, dtype=torch.float32) * 0.2
    merged = concat_audio_chunks([wave_t, wave_t], chunks, 16000)
    assert merged.shape[1] > 3200
    assert encode_audio(merged, 16000, 'wav')[:4] == b'RIFF'
    assert len(encode_audio(wave_t, 16000, 'pcm')) == 3200
