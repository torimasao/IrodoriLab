#!/usr/bin/env python3
"""Irodori Lab persistent engine. JSONL stdin/stdout; diagnostics on stderr.

Only this child process owns ML/CUDA state. Killing it releases its resources
without killing Companion, Amatukaze, or unrelated Python processes.
"""
from __future__ import annotations
import argparse
import contextlib
import gc
import hashlib
import importlib.metadata
import inspect
import json
import os
from pathlib import Path
import queue
import re
import socket
import sys
import threading
import time
import traceback
import uuid
import wave
import math
import struct
from audio_codec import CONTENT_TYPES, concat_audio_chunks, encode_audio, split_text_for_speech, supported_formats
from policy import PRESETS, Cancelled, validate_api_request, validate_config, validate_request

PROTOCOL = sys.stdout
WRITE_LOCK = threading.Lock()
STATE_LOCK = threading.Lock()
PHASE = "starting"
PROGRESS_AT = time.monotonic()
STOP = threading.Event()
JOB_ID = ""


def log_stderr(message):
    try:
        sys.stderr.write(f"[{time.strftime('%Y-%m-%d %H:%M:%S')}] {message}\n")
        sys.stderr.flush()
    except Exception:
        pass


def emit(event, **values):
    global PHASE, PROGRESS_AT
    if event in ("phase", "step", "result", "error", "cancelled"):
        with STATE_LOCK:
            if event == "phase":
                PHASE = values.get("phase", PHASE)
            PROGRESS_AT = time.monotonic()
    record = {"event": event, "job_id": JOB_ID, **values}
    with WRITE_LOCK:
        PROTOCOL.write(json.dumps(record, ensure_ascii=True, allow_nan=False) + "\n")
        PROTOCOL.flush()
        if event == "phase" and values.get("phase") != "idle":
            log_stderr(f"phase: {values.get('phase')}")
        elif event == "error":
            log_stderr(f"error ({values.get('code', '')}): {values.get('message', '')}")
        elif event == "engine_loaded":
            log_stderr(
                f"engine_loaded: flow={values.get('flow')} quant={values.get('quantization')} "
                f"load_seconds={values.get('load_seconds')} memory={values.get('memory')}"
            )
        elif event == "graph_ready":
            log_stderr(
                f"graph_ready: graphs={values.get('graphs')} estimated_mib={values.get('estimated_mib')}"
            )
        elif event == "graph_notice":
            detail = values.get("detail")
            suffix = f" detail={detail}" if detail else ""
            log_stderr(f"graph_notice: reason={values.get('reason')}{suffix}")


def heartbeat():
    while not STOP.wait(1):
        with STATE_LOCK:
            values = dict(phase=PHASE, progress_age_s=round(time.monotonic() - PROGRESS_AT, 1))
        emit("heartbeat", **values)


def offline_network():
    """Defense-in-depth for Python network APIs, not an OS firewall."""
    os.environ["HF_HUB_OFFLINE"] = "1"
    os.environ["TRANSFORMERS_OFFLINE"] = "1"
    original_connect = socket.socket.connect
    original_connect_ex = socket.socket.connect_ex
    def connect(sock, address):
        if sock.family in (socket.AF_INET, socket.AF_INET6):
            raise OSError("Irodori Lab offline mode: network download is disabled.")
        return original_connect(sock, address)
    def connect_ex(sock, address):
        if sock.family in (socket.AF_INET, socket.AF_INET6):
            raise OSError("Irodori Lab offline mode: network download is disabled.")
        return original_connect_ex(sock, address)
    socket.socket.connect = connect
    socket.socket.connect_ex = connect_ex


def environment(config):
    source = config.get("source_dir", "")
    if source:
        raw = Path(source).expanduser().resolve()
        candidates = [raw, raw / "src", raw.parent]
        resolved = None
        for cand in candidates:
            if (cand / "irodori_tts" / "inference_runtime.py").is_file():
                resolved = cand
                break
        if resolved is None:
            raise FileNotFoundError(
                "source_dir must contain irodori_tts/inference_runtime.py "
                "(select the Irodori-TTS folder, or leave blank if installed via pip/uv)."
            )
        sys.path.insert(0, str(resolved))
    cache = config.get("cache_dir", "")
    if cache:
        root = Path(cache).expanduser().resolve()
        root.mkdir(parents=True, exist_ok=True)
        os.environ["HF_HOME"] = str(root)
        os.environ["HF_HUB_CACHE"] = str(root / "hub")
        os.environ["HUGGINGFACE_HUB_CACHE"] = str(root / "hub")
    os.environ["HF_HUB_DISABLE_TELEMETRY"] = "1"
    os.environ["DO_NOT_TRACK"] = "1"
    os.environ["TOKENIZERS_PARALLELISM"] = "false"
    os.environ["PYTHONIOENCODING"] = "utf-8"
    os.environ["TORCHDYNAMO_DISABLE"] = "1"
    if config.get("graphs"):
        # Avoid FA3 variable packing/device-sync capture paths. No effect on
        # the default RTX 3070, but ensures the adapter's intended contract.
        os.environ["IRODORI_ATTENTION_BACKEND"] = "sdpa"
    if not config.get("allow_download", False):
        offline_network()
    else:
        os.environ.pop("HF_HUB_OFFLINE", None)
        os.environ.pop("TRANSFORMERS_OFFLINE", None)


def file_sha256(path):
    h = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def package_version(name):
    try:
        return importlib.metadata.version(name)
    except importlib.metadata.PackageNotFoundError:
        return "not-installed"


def diagnose(config):
    emit("phase", phase="diagnosing")
    result = dict(python=sys.version.split()[0], executable=sys.executable,
                  packages={n: package_version(n) for n in ("torch", "torchao", "torchaudio", "transformers", "safetensors", "huggingface-hub", "soundfile")},
                  audio_formats=supported_formats())
    try:
        import torch
        result["cuda_available"] = torch.cuda.is_available()
        result["torch_cuda"] = torch.version.cuda
        if result["cuda_available"]:
            result["gpu"] = torch.cuda.get_device_name(0)
            result["compute_capability"] = list(torch.cuda.get_device_capability(0))
            free, total = torch.cuda.mem_get_info()
            result["free_mib"] = round(free / 2**20)
            result["total_mib"] = round(total / 2**20)
        import irodori_tts.inference_runtime as ir
        result["runtime_source"] = str(Path(ir.__file__).resolve())
        result["source_sha256"] = hashlib.sha256(Path(ir.__file__).read_bytes()).hexdigest()
        required = ["InferenceRuntime", "RuntimeKey", "SamplingRequest", "download_hf_checkpoint", "save_wav"]
        missing = [n for n in required if not hasattr(ir, n)]
        result["api_compatible"] = not missing
        result["missing"] = missing
        result["step_callback"] = "step_callback" in inspect.signature(ir.InferenceRuntime.synthesize).parameters
        try:
            from irodori_tts.quantization import quantize_model
            result["live_quantization_api"] = callable(quantize_model)
        except ImportError:
            result["live_quantization_api"] = False
        emit("diagnostic", diagnostic=result)
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
        emit("diagnostic", diagnostic=result)
        raise


class Engine:
    def __init__(self, config, check_cancel):
        self.config = config
        self.check_cancel = check_cancel
        self.runtime = None
        self.graph = None
        self.loaded_at = None
        self.load_seconds = 0.0
        self.quantized_modules = 0
        self.quantization = None
        self.model_id = PRESETS[config["preset"]][0]
        self.source_hash = ""
        self.state_versions = {}

    def memory(self):
        import torch
        if self.config.get("device", "cuda") != "cuda" or not torch.cuda.is_available():
            return {}
        free, total = torch.cuda.mem_get_info()
        return dict(allocated_mib=round(torch.cuda.memory_allocated() / 2**20, 1),
                    reserved_mib=round(torch.cuda.memory_reserved() / 2**20, 1),
                    peak_allocated_mib=round(torch.cuda.max_memory_allocated() / 2**20, 1),
                    peak_reserved_mib=round(torch.cuda.max_memory_reserved() / 2**20, 1),
                    device_free_mib=round(free / 2**20, 1), device_total_mib=round(total / 2**20, 1))

    def load(self):
        if self.runtime is not None:
            return
        started = time.perf_counter()
        emit("phase", phase="loading_libraries")
        import torch
        import irodori_tts.inference_runtime as ir
        from graphs import GraphAdapter
        self.state_versions = {n: package_version(n) for n in ("torch", "torchao", "transformers", "safetensors")}
        source_bytes = Path(ir.__file__).read_bytes()
        self.source_hash = hashlib.sha256(source_bytes).hexdigest()
        device = self.config.get("device", "cuda")
        if device == "cuda" and not torch.cuda.is_available():
            raise RuntimeError("CUDA is unavailable in the selected Python. Run environment diagnosis.")
        if device == "cuda":
            torch.cuda.set_device(0)
        source, quant_type, expected_flow = PRESETS[self.config["preset"]]
        if quant_type or self.config["preset"].startswith("rf_"):
            try:
                import torchao  # noqa: F401
            except ImportError as exc:
                raise RuntimeError(
                    f"Quantized preset '{self.config['preset']}' requires 'torchao', "
                    "which is not installed in the selected Python environment. "
                    "Select the unquantized 'Small-MF' preset, or prepare an environment with torchao."
                ) from exc
        if "int4" in self.config["preset"] and torch.cuda.get_device_capability(0) < (8, 0):
            raise RuntimeError("INT4 requires compute capability 8.0 or newer.")
        emit("phase", phase="resolving_model")
        checkpoint = self.config.get("checkpoint", "")
        if checkpoint:
            if not Path(checkpoint).is_file():
                raise FileNotFoundError("Local checkpoint file was not found.")
        else:
            checkpoint = ir.download_hf_checkpoint(source)
        self.check_cancel()
        # Validate the file's real model kind, not just its display name.
        from safetensors import safe_open
        with safe_open(checkpoint, framework="pt", device="cpu") as f:
            meta = f.metadata() or {}
        quant_meta = meta.get("irodori_quantization_json")
        if quant_type and quant_meta:
            raise ValueError("Live MF quantization requires an unquantized MF checkpoint; refusing double quantization.")
        if self.config["preset"].startswith("rf_"):
            if not quant_meta:
                raise ValueError("The selected RF quantized preset requires a quantized checkpoint.")
            qm = json.loads(quant_meta)
            expected_type = "int8_weight_only" if self.config["preset"] == "rf_int8" else "int4_weight_only"
            if qm.get("quantization_type") != expected_type:
                raise ValueError("Local checkpoint quantization type does not match the preset.")
        if self.config["preset"] == "mf" and quant_meta:
            raise ValueError("The MF baseline preset requires unquantized weights.")
        if meta.get("config_json"):
            try:
                meta_cfg = json.loads(meta["config_json"])
            except Exception:
                meta_cfg = {}
            if isinstance(meta_cfg, dict):
                meta_flow = str(meta_cfg.get("flow_parameterization", "rf_velocity")).strip().lower()
                if meta_flow != expected_flow:
                    raise ValueError(
                        f"Checkpoint kind {meta_flow!r} does not match preset {expected_flow!r}."
                    )
        emit("phase", phase="loading_model")
        codec_device = self.config.get("codec_device", "cuda")
        # For unquantized CUDA bf16 checkpoints, cast weights to bf16 on CPU before
        # moving to CUDA so we avoid a transient fp32 (3+ GB) + bf16 VRAM spike.
        low_vram_cuda_bf16 = device == "cuda" and not quant_meta
        runtime = ir.InferenceRuntime.from_key(ir.RuntimeKey(
            checkpoint=str(checkpoint),
            model_device="cpu" if low_vram_cuda_bf16 else device,
            model_precision="fp32" if (low_vram_cuda_bf16 or device != "cuda") else "bf16",
            codec_device=codec_device, codec_precision="fp32",
            compile_model=False, compile_dynamic=False,
        ))
        if low_vram_cuda_bf16 and hasattr(runtime, "model_device") and hasattr(runtime, "_model_dtype"):
            self.check_cancel()
            with torch.no_grad():
                for param in runtime.model.parameters():
                    if param.is_floating_point() and param.dtype != torch.bfloat16:
                        param.data = param.data.to(dtype=torch.bfloat16)
                for child in runtime.model.modules():
                    for name, buf in child._buffers.items():
                        if buf is not None and buf.is_floating_point() and buf.dtype != torch.bfloat16:
                            child._buffers[name] = buf.to(dtype=torch.bfloat16)
            gc.collect()
            self.check_cancel()
            runtime.model.to(device="cuda")
            runtime.model_device = torch.device("cuda")
            runtime._model_dtype = torch.bfloat16
            if hasattr(runtime, "key"):
                import dataclasses
                if dataclasses.is_dataclass(runtime.key):
                    runtime.key = dataclasses.replace(
                        runtime.key, model_device="cuda", model_precision="bf16"
                    )
        flow = str(runtime.model_cfg.flow_parameterization)
        if flow != expected_flow:
            raise ValueError(f"Checkpoint kind {flow!r} does not match preset {expected_flow!r}.")
        self.check_cancel()
        if quant_type:
            emit("phase", phase="quantizing")
            from irodori_tts.quantization import quantize_model
            with torch.inference_mode():
                names = quantize_model(runtime.model, quantization_type=quant_type,
                                       profile="core", int4_group_size=128)
            self.quantized_modules = len(names)
            if not self.quantized_modules:
                raise RuntimeError("No modules were quantized; refusing to report quantization success.")
            self.quantization = quant_type
            gc.collect()
            torch.cuda.empty_cache()
        elif quant_meta:
            self.quantization = json.loads(quant_meta).get("quantization_type")
        self.check_cancel()
        self.runtime = runtime
        self.graph = GraphAdapter(
            runtime.model, enabled=self.config.get("graphs", False) and device == "cuda",
            max_graphs=self.config["max_graphs"], budget_mib=self.config["graph_budget_mib"],
            free_guard_mib=self.config["free_guard_mib"], bucket_frames=self.config["bucket_frames"],
            emit=emit, check_cancel=self.check_cancel,
        )
        self.graph.install()
        self.load_seconds = time.perf_counter() - started
        self.loaded_at = time.monotonic()
        emit("engine_loaded", model=source, flow=flow, quantization=self.quantization,
             quantized_modules=self.quantized_modules, load_seconds=round(self.load_seconds, 3),
             source_sha256=self.source_hash, versions=self.state_versions, memory=self.memory())

    def synthesize(self, request, output_dir, repeat):
        import torch
        import irodori_tts.inference_runtime as ir
        self.check_cancel()
        self.graph.before_request()
        device = self.config.get("device", "cuda")
        if device == "cuda":
            torch.cuda.synchronize()
            torch.cuda.reset_peak_memory_stats()
        before = self.memory()
        before_graph = self.graph.stats()
        emit("phase", phase="preparing_reference")
        chunk_min = int(self.config.get("api_chunk_min_chars", 40) or 40)
        chunking_on = bool(self.config.get("api_chunking_enabled", True))
        if chunking_on and not request["seconds"]:
            chunks = split_text_for_speech(request["text"], min_chars=chunk_min)
        else:
            chunks = [request["text"]]
        has_step_cb = "step_callback" in inspect.signature(self.runtime.synthesize).parameters
        sig_params = inspect.signature(ir.SamplingRequest).parameters
        req_scale = float(request.get("duration_scale") or 0.0)
        duration_scale = req_scale if req_scale > 0 else float(self.config.get("duration_scale", 0.85) or 0.85)
        if not has_step_cb:
            emit("notice", code="no_step_callback")
        started = time.perf_counter()
        audios = []
        sample_rate = None
        used_seed = request["seed"]
        all_stage_timings = []
        for idx, chunk_text in enumerate(chunks, start=1):
            self.check_cancel()
            chunk_seed = int(request["seed"]) + (idx - 1) if request.get("seed") is not None else None
            fields = dict(text=chunk_text, caption=request["caption"] or None,
                          ref_wav=request["reference"] or None, no_ref=not bool(request["reference"]),
                          num_candidates=1, decode_mode="sequential", seed=chunk_seed,
                          num_steps=request["steps"] or None, seconds=request["seconds"] or None,
                          max_seconds=30.0)
            if "duration_scale" in sig_params and not request["seconds"]:
                fields["duration_scale"] = duration_scale
            req = ir.SamplingRequest(**fields)
            def progress(completed, total, chunk_idx=idx):
                self.check_cancel()
                emit("step", completed=int(completed), total=int(total), repeat=chunk_idx if len(chunks) > 1 else repeat,
                     phase="synthesizing" if completed < total else "decoding")
                if completed == total:
                    emit("phase", phase="decoding")
            def log_line(message):
                self.check_cancel()
                # Only controlled phase messages, never text/reference contents.
                if "prepare_reference:" in message:
                    emit("phase", phase="duration_prediction")
                elif "predict_duration:" in message:
                    emit("phase", phase="synthesizing")
                elif "sample_meanflow:" in message or "sample_rf:" in message:
                    emit("phase", phase="decoding")
                elif "decode" in message and "[runtime]" in message:
                    emit("phase", phase="finalizing_audio")
            kwargs = dict(log_fn=log_line)
            if has_step_cb:
                kwargs["step_callback"] = progress
            res = self.runtime.synthesize(req, **kwargs)
            audios.append(res.audio)
            if sample_rate is None:
                sample_rate = int(res.sample_rate)
            if idx == 1:
                used_seed = int(res.used_seed)
            for k, v in res.stage_timings:
                all_stage_timings.append((f"chunk_{idx}:{k}" if len(chunks) > 1 else str(k), v))
        if device == "cuda":
            torch.cuda.synchronize()
        synthesis_seconds = time.perf_counter() - started
        self.check_cancel()
        emit("phase", phase="saving")
        merged_audio = concat_audio_chunks(audios, chunks, sample_rate or 48000)
        output_dir.mkdir(parents=True, exist_ok=True)
        name = uuid.uuid4().hex + ".wav"
        temporary = output_dir / ("." + name + ".tmp.wav")
        target = output_dir / name
        try:
            ir.save_wav(str(temporary), merged_audio, sample_rate or 48000)
            self.check_cancel()
            os.replace(temporary, target)
        finally:
            temporary.unlink(missing_ok=True)
        audio_seconds = int(merged_audio.shape[-1]) / int(sample_rate or 48000)
        graph_stats = self.graph.stats()
        row = dict(filename=name, created=time.strftime("%Y-%m-%dT%H:%M:%S%z"),
                   preset=self.config["preset"], model=self.model_id, flow=self.runtime.model_cfg.flow_parameterization,
                   quantization=self.quantization, steps=request["steps"] or (4 if self.runtime.model_cfg.flow_parameterization == "meanflow" else 40),
                   seed=int(used_seed or 0), repeat=repeat, label=request["label"], chunks=len(chunks),
                   duration_scale=round(duration_scale, 3),
                   text_sha256=hashlib.sha256(request["text"].encode("utf-8")).hexdigest(),
                   reference_sha256=file_sha256(request["reference"]) if request["reference"] else None,
                   caption_sha256=hashlib.sha256(request["caption"].encode("utf-8")).hexdigest(),
                   synthesis_seconds=round(synthesis_seconds, 4), audio_seconds=round(audio_seconds, 4),
                   rtf=round(synthesis_seconds/audio_seconds, 4) if audio_seconds else None,
                   load_seconds=round(self.load_seconds, 3),
                   memory_before=before, memory_after=self.memory(), graph=graph_stats,
                   graph_replays_this_run=graph_stats["replays"]-before_graph["replays"],
                   graph_captures_this_run=graph_stats["captures"]-before_graph["captures"],
                   stages={str(k): round(float(v), 4) for k, v in all_stage_timings},
                   source_sha256=self.source_hash, versions=self.state_versions,
                   watermark_applied=any("silentcipher_watermark" in str(k) for k, _ in all_stage_timings),
                   device=device, codec_device=self.config.get("codec_device", "cuda"),
                   graph_budget_mib=self.config["graph_budget_mib"], free_guard_mib=self.config["free_guard_mib"])
        target.with_suffix(".json").write_text(json.dumps(row, ensure_ascii=False, indent=2), encoding="utf-8")
        emit("result", result=row)
        return row

    def synthesize_api(self, request):
        import torch
        import irodori_tts.inference_runtime as ir
        self.check_cancel()
        self.graph.before_request()
        device = self.config.get("device", "cuda")
        if device == "cuda":
            torch.cuda.synchronize()
            torch.cuda.reset_peak_memory_stats()
        before_graph = self.graph.stats()
        emit("phase", phase="preparing_reference")
        if request["chunking_enabled"] and request["seconds"] <= 0:
            chunks = split_text_for_speech(request["text"], min_chars=request["chunk_min_chars"])
        else:
            chunks = [request["text"]]
        speed = float(request["speed"])
        base_scale = float(request.get("duration_scale") or self.config.get("duration_scale", 0.85) or 0.85)
        duration_scale = base_scale / speed
        seconds = (request["seconds"] / speed) if request["seconds"] > 0 else None
        sig_params = inspect.signature(ir.SamplingRequest).parameters
        has_step_cb = "step_callback" in inspect.signature(self.runtime.synthesize).parameters
        audios = []
        sample_rate = None
        used_seed = request["seed"]
        started = time.perf_counter()
        for idx, chunk_text in enumerate(chunks, start=1):
            self.check_cancel()
            fields = dict(
                text=chunk_text,
                caption=request["caption"] or None,
                ref_wav=request["reference"] or None,
                no_ref=not bool(request["reference"]),
                num_candidates=1,
                decode_mode="sequential",
                num_steps=request["steps"] or None,
                seconds=seconds,
                max_seconds=30.0,
            )
            if request["seed"] is not None:
                fields["seed"] = int(request["seed"])
            if "duration_scale" in sig_params:
                fields["duration_scale"] = duration_scale
            req = ir.SamplingRequest(**fields)
            def progress(completed, total, chunk_idx=idx):
                self.check_cancel()
                emit("step", completed=int(completed), total=int(total), repeat=chunk_idx,
                     phase="synthesizing" if completed < total else "decoding")
            def log_line(message):
                self.check_cancel()
                if "prepare_reference:" in message:
                    emit("phase", phase="duration_prediction")
                elif "predict_duration:" in message:
                    emit("phase", phase="synthesizing")
                elif "sample_meanflow:" in message or "sample_rf:" in message:
                    emit("phase", phase="decoding")
                elif "decode" in message and "[runtime]" in message:
                    emit("phase", phase="finalizing_audio")
            kwargs = dict(log_fn=log_line)
            if has_step_cb:
                kwargs["step_callback"] = progress
            res = self.runtime.synthesize(req, **kwargs)
            audio = res.audio.detach().cpu()
            if audio.ndim == 1:
                audio = audio.unsqueeze(0)
            audios.append(audio)
            if sample_rate is None:
                sample_rate = int(res.sample_rate)
            if used_seed is None:
                used_seed = int(res.used_seed)
        if device == "cuda":
            torch.cuda.synchronize()
        synthesis_seconds = time.perf_counter() - started
        self.check_cancel()
        emit("phase", phase="saving")
        merged = concat_audio_chunks(audios, chunks, sample_rate or 48000)
        fmt = request["response_format"]
        encoded = encode_audio(merged, sample_rate or 48000, fmt)
        target = Path(request["output_file"]).resolve()
        target.parent.mkdir(parents=True, exist_ok=True)
        temporary = target.with_name("." + target.name + ".tmp")
        try:
            temporary.write_bytes(encoded)
            self.check_cancel()
            os.replace(temporary, target)
        finally:
            temporary.unlink(missing_ok=True)
        audio_seconds = int(merged.shape[-1]) / int(sample_rate or 48000)
        graph_stats = self.graph.stats()
        payload = dict(
            output_file=str(target),
            format=fmt,
            content_type=CONTENT_TYPES[fmt],
            bytes=len(encoded),
            chunks=len(chunks),
            seed=int(used_seed or 0),
            synthesis_seconds=round(synthesis_seconds, 4),
            audio_seconds=round(audio_seconds, 4),
            rtf=round(synthesis_seconds / audio_seconds, 4) if audio_seconds else None,
            graph_replays_this_run=graph_stats["replays"] - before_graph["replays"],
            graph_captures_this_run=graph_stats["captures"] - before_graph["captures"],
            memory_after=self.memory(),
        )
        emit("api_result", api_result=payload)
        return payload

    def unload(self):
        if self.graph:
            self.graph.detach()
        self.graph = None
        self.runtime = None
        gc.collect()
        import torch
        if torch.cuda.is_available():
            torch.cuda.empty_cache()


def demo_synthesize(request, output_dir, cancel):
    """UI test ONLY. A clearly labeled test tone, NOT synthesized speech."""
    for i in range(5):
        if cancel.is_set():
            raise Cancelled()
        emit("step", completed=i, total=4, phase="demo")
        time.sleep(0.3)
    name = uuid.uuid4().hex + ".wav"
    output_dir.mkdir(parents=True, exist_ok=True)
    with wave.open(str(output_dir/name), "wb") as w:
        w.setparams((1, 2, 16000, 0, "NONE", "not compressed"))
        w.writeframes(b"".join(struct.pack("<h", int(1500*math.sin(2*math.pi*440*i/16000))) for i in range(8000)))
    result = dict(filename=name, preset="DEMO-NOT-TTS", synthesis_seconds=1.5, audio_seconds=0.5,
                  graph_replays_this_run=0, graph_captures_this_run=0,
                  memory_after={}, graph={}, label="UI TEST TONE ONLY", demo=True)
    (output_dir/Path(name).with_suffix(".json")).write_text(json.dumps(result), encoding="utf-8")
    emit("result", result=result)


def demo_api_speech(request, cancel):
    """Demo-mode handler for OpenAI API /v1/audio/speech (UI/Go tests only)."""
    if cancel.is_set():
        raise Cancelled()
    fmt = request["response_format"]
    pcm_bytes = b"".join(struct.pack("<h", int(1500 * math.sin(2 * math.pi * 440 * i / 16000))) for i in range(4000))
    target = Path(request["output_file"]).resolve()
    target.parent.mkdir(parents=True, exist_ok=True)
    if fmt == "pcm":
        data = pcm_bytes
    elif fmt == "wav":
        import io
        buf = io.BytesIO()
        with wave.open(buf, "wb") as w:
            w.setparams((1, 2, 16000, 0, "NONE", "not compressed"))
            w.writeframes(pcm_bytes)
        data = buf.getvalue()
    else:
        import torch
        samples = torch.tensor(
            [0.15 * math.sin(2 * math.pi * 440 * i / 16000) for i in range(4000)],
            dtype=torch.float32,
        ).unsqueeze(0)
        data = encode_audio(samples, 16000, fmt)
    target.write_bytes(data)
    payload = dict(
        output_file=str(target),
        format=fmt,
        content_type=CONTENT_TYPES[fmt],
        bytes=len(data),
        chunks=1,
        seed=int(request["seed"] or 42),
        synthesis_seconds=0.05,
        audio_seconds=0.25,
        rtf=0.2,
        graph_replays_this_run=0,
        graph_captures_this_run=0,
        memory_after={},
        demo=True,
    )
    emit("api_result", api_result=payload)


def iter_stdin_lines():
    """Yield lines from sys.stdin without holding a blocking Windows pipe read lock.

    On Windows, a background thread blocked in synchronous ReadFile() on an anonymous
    stdin pipe can deadlock against DLL initialization (such as numpy/OpenBLAS) that
    queries stdin handle metadata on the main thread. Polling with PeekNamedPipe
    avoids holding the synchronous pipe lock while waiting for commands.
    """
    if sys.platform != "win32":
        yield from sys.stdin
        return
    try:
        import ctypes
        from ctypes import wintypes
        import msvcrt
        fd = sys.stdin.fileno()
        handle = msvcrt.get_osfhandle(fd)
    except Exception:
        yield from sys.stdin
        return
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    peek = kernel32.PeekNamedPipe
    peek.argtypes = [
        wintypes.HANDLE,
        wintypes.LPVOID,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.DWORD),
        ctypes.POINTER(wintypes.DWORD),
        ctypes.POINTER(wintypes.DWORD),
    ]
    peek.restype = wintypes.BOOL
    error_broken_pipe = 109
    error_handle_eof = 38
    buf = bytearray()
    while not STOP.is_set():
        avail = wintypes.DWORD(0)
        if not peek(handle, None, 0, None, ctypes.byref(avail), None):
            err = ctypes.get_last_error()
            if err in (error_broken_pipe, error_handle_eof):
                break
            if not buf:
                yield from sys.stdin
                return
            break
        if avail.value == 0:
            STOP.wait(0.02)
            continue
        chunk = os.read(fd, min(int(avail.value), 65536))
        if not chunk:
            break
        buf.extend(chunk)
        while True:
            nl = buf.find(b"\n")
            if nl < 0:
                if len(buf) > 200_000:
                    yield bytes(buf).decode("utf-8", errors="replace")
                    buf.clear()
                break
            line = bytes(buf[: nl + 1]).decode("utf-8", errors="replace")
            del buf[: nl + 1]
            yield line
    if buf:
        yield bytes(buf).decode("utf-8", errors="replace")


def main():
    global JOB_ID
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True)
    parser.add_argument("--output-dir", required=True)
    parser.add_argument("--diagnose", action="store_true")
    parser.add_argument("--demo", action="store_true")
    args = parser.parse_args()
    config = validate_config(json.loads(Path(args.config).read_text(encoding="utf-8-sig")))
    environment(config)
    outdir = Path(args.output_dir).resolve()
    threading.Thread(target=heartbeat, daemon=True).start()
    commands = queue.Queue()
    current = {"cancel": threading.Event()}
    def read_commands():
        try:
            for line in iter_stdin_lines():
                if len(line) > 100_000:
                    emit("error", code="invalid_command", message="Command too large.")
                    continue
                command = json.loads(line)
                action = command.get("action")
                if action in ("cancel", "shutdown"):
                    current["cancel"].set()
                    if action == "shutdown":
                        commands.put((command, current["cancel"]))
                elif action in ("synthesize", "api_speech"):
                    event = threading.Event()
                    current["cancel"] = event
                    commands.put((command, event))
                else:
                    emit("error", code="invalid_command", message="Unknown worker command.")
        except Exception as exc:
            emit("error", code="stdin_error", message=f"{type(exc).__name__}: {exc}")
        finally:
            current["cancel"].set()
            commands.put(({"action": "shutdown"}, current["cancel"]))
    with contextlib.redirect_stdout(sys.stderr):
        if args.diagnose:
            try:
                if args.demo:
                    emit("diagnostic", diagnostic={"demo": True, "python": sys.version.split()[0], "api_compatible": True})
                else:
                    diagnose(config)
            except Exception as exc:
                emit("error", code="diagnosis_failed", message=f"{type(exc).__name__}: {str(exc)[:1800]}")
            STOP.set()
            return
        threading.Thread(target=read_commands, daemon=True).start()
        engine = None
        emit("phase", phase="idle")
        while True:
            try:
                command, cancel = commands.get(timeout=config["idle_unload_seconds"])
            except queue.Empty:
                emit("notice", code="idle_exit")
                break  # Exit the CUDA process, not just empty_cache (full release).
            if command.get("action") == "shutdown":
                break
            JOB_ID = str(command.get("job_id", ""))
            def check_cancel():
                if cancel.is_set():
                    raise Cancelled()
            try:
                action = command.get("action")
                if action == "api_speech":
                    request = validate_api_request(command.get("request", {}))
                    check_cancel()
                    if args.demo:
                        emit("phase", phase="demo")
                        demo_api_speech(request, cancel)
                    else:
                        if engine is None:
                            engine = Engine(config, check_cancel)
                        else:
                            engine.check_cancel = check_cancel
                            if engine.graph:
                                engine.graph.check_cancel = check_cancel
                        engine.load()
                        engine.synthesize_api(request)
                else:
                    request = validate_request(command.get("request", {}))
                    check_cancel()
                    if args.demo:
                        emit("phase", phase="demo")
                        demo_synthesize(request, outdir, cancel)
                    else:
                        if engine is None:
                            engine = Engine(config, check_cancel)
                        else:
                            engine.check_cancel = check_cancel
                            if engine.graph:
                                engine.graph.check_cancel = check_cancel
                        engine.load()
                        for repeat in range(1, request["repeats"] + 1):
                            check_cancel()
                            engine.synthesize(request, outdir, repeat)
                emit("finished")
            except Cancelled:
                emit("cancelled")
            except Exception as exc:
                emit("error", code="engine_error", message=f"{type(exc).__name__}: {str(exc)[:1800]}")
                traceback.print_exc(file=sys.stderr)
                # Partial quantization, OOM, or device errors must not leave an
                # apparently healthy resident engine. Parent starts a fresh one.
                break
            finally:
                emit("phase", phase="idle")
                JOB_ID = ""
        if engine:
            try:
                engine.unload()
            except Exception:
                pass
    STOP.set()


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        emit("error", code="startup_error", message=f"{type(exc).__name__}: {str(exc)[:1800]}")
        traceback.print_exc(file=sys.stderr)
        raise SystemExit(1)
