"""Validation shared by the real engine and the test harness. No ML imports."""
from __future__ import annotations
from pathlib import Path
import math

PRESETS = {
    "mf": ("Aratako/Irodori-TTS-v4.1-Small-MF", None, "meanflow"),
    "mf_int8": ("Aratako/Irodori-TTS-v4.1-Small-MF", "int8-weight-only", "meanflow"),
    "mf_int4": ("Aratako/Irodori-TTS-v4.1-Small-MF", "int4-weight-only", "meanflow"),
    "rf_int8": ("Aratako/Irodori-TTS-v4.1-Small-Quantized/int8-weight-only", None, "rf_velocity"),
    "rf_int4": ("Aratako/Irodori-TTS-v4.1-Small-Quantized/int4-weight-only", None, "rf_velocity"),
}

class Cancelled(Exception):
    pass


def bounded_int(value, name: str, lo: int, hi: int) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or not lo <= value <= hi:
        raise ValueError(f"{name} must be an integer from {lo} to {hi}.")
    return value


def validate_config(c: dict) -> dict:
    c = dict(c)
    if c.get("preset") not in PRESETS:
        raise ValueError("Unknown model preset.")
    if c.get("device", "cuda") not in ("cuda", "cpu"):
        raise ValueError("device must be cuda or cpu.")
    if c.get("codec_device", "cuda") not in ("cuda", "cpu"):
        raise ValueError("codec_device must be cuda or cpu.")
    if c.get("device", "cuda") == "cpu" and c["preset"] != "mf":
        raise ValueError("Quantized presets in this trial require NVIDIA CUDA.")
    for name, default, lo, hi in [
        ("max_graphs", 2, 1, 8), ("graph_budget_mib", 512, 64, 4096),
        ("free_guard_mib", 2048, 256, 8192), ("bucket_frames", 0, 0, 16),
        ("idle_unload_seconds", 180, 30, 3600),
    ]:
        c[name] = bounded_int(c.get(name, default), name, lo, hi)
    for name in ("graphs", "allow_download"):
        if type(c.get(name, False)) is not bool:
            raise ValueError(f"{name} must be boolean.")
    if c["bucket_frames"] not in (0, 4, 8, 16):
        raise ValueError("bucket_frames must be 0, 4, 8, or 16.")
    for name in ("source_dir", "cache_dir", "checkpoint", "python"):
        value = c.get(name, "")
        if not isinstance(value, str) or len(value) > 4096 or "\x00" in value:
            raise ValueError(f"Invalid {name}.")
        c[name] = value.strip().strip('"')
    if c["checkpoint"] and Path(c["checkpoint"]).suffix.lower() != ".safetensors":
        raise ValueError("Local checkpoints must be .safetensors (not pickle/.pt).")
    ds = c.get("duration_scale", 0.85)
    if ds is None or ds == 0:
        ds = 0.85
    if isinstance(ds, bool) or not isinstance(ds, (int, float)) or not math.isfinite(ds) or not 0.5 <= float(ds) <= 1.5:
        raise ValueError("duration_scale must be between 0.5 and 1.5.")
    c["duration_scale"] = float(ds)
    return c


def validate_api_request(r: dict) -> dict:
    r = dict(r)
    for key, limit in (("text", 4096), ("caption", 500), ("reference", 4096), ("output_file", 4096)):
        value = r.get(key, "")
        if value is None:
            value = ""
        if not isinstance(value, str) or len(value) > limit or "\x00" in value:
            raise ValueError(f"Invalid {key}; maximum {limit} characters.")
        r[key] = value.strip()
    if not r["text"]:
        raise ValueError("Text is empty.")
    if not r["output_file"]:
        raise ValueError("output_file is required.")
    r["steps"] = bounded_int(r.get("steps", 0), "steps", 0, 80)
    seed = r.get("seed", None)
    if seed is not None:
        r["seed"] = bounded_int(seed, "seed", 0, 2**31 - 1)
    else:
        r["seed"] = None
    speed = r.get("speed", 1.0)
    if isinstance(speed, bool) or not isinstance(speed, (int, float)) or not math.isfinite(speed) or not 0.25 <= speed <= 4.0:
        raise ValueError("speed must be between 0.25 and 4.0.")
    r["speed"] = float(speed)
    ds = r.get("duration_scale", 0.85)
    if ds is None or ds == 0:
        ds = 0.85
    if isinstance(ds, bool) or not isinstance(ds, (int, float)) or not math.isfinite(ds) or not 0.5 <= float(ds) <= 1.5:
        raise ValueError("duration_scale must be between 0.5 and 1.5.")
    r["duration_scale"] = float(ds)
    seconds = r.get("seconds", 0)
    if isinstance(seconds, bool) or not isinstance(seconds, (int, float)) or not math.isfinite(seconds) or not 0 <= seconds <= 30:
        raise ValueError("seconds must be 0 (automatic) or between 0.5 and 30.")
    if 0 < seconds < 0.5:
        raise ValueError("Manual duration must be at least 0.5 seconds.")
    r["seconds"] = float(seconds)
    r["response_format"] = str(r.get("response_format", "wav") or "wav").strip().lower()
    if r["response_format"] not in ("wav", "mp3", "opus", "flac", "pcm"):
        raise ValueError("Unsupported response_format.")
    r["chunking_enabled"] = bool(r.get("chunking_enabled", True))
    r["chunk_min_chars"] = bounded_int(r.get("chunk_min_chars", 80), "chunk_min_chars", 1, 1000)
    if r["reference"] and not Path(r["reference"]).is_file():
        raise FileNotFoundError("Reference audio file was not found.")
    return r


def validate_request(r: dict) -> dict:
    r = dict(r)
    for key, limit in (("text", 1200), ("caption", 500), ("reference", 4096), ("label", 80)):
        value = r.get(key, "")
        if not isinstance(value, str) or len(value) > limit or "\x00" in value:
            raise ValueError(f"Invalid {key}; maximum {limit} characters.")
        r[key] = value.strip()
    if not r["text"]:
        raise ValueError("Text is empty.")
    r["steps"] = bounded_int(r.get("steps", 0), "steps", 0, 80)
    r["seed"] = bounded_int(r.get("seed", 42), "seed", 0, 2**31 - 1)
    r["repeats"] = bounded_int(r.get("repeats", 1), "repeats", 1, 5)
    seconds = r.get("seconds", 0)
    if isinstance(seconds, bool) or not isinstance(seconds, (int, float)) or not math.isfinite(seconds) or not 0 <= seconds <= 30:
        raise ValueError("seconds must be 0 (automatic) or between 0.5 and 30.")
    if 0 < seconds < 0.5:
        raise ValueError("Manual duration must be at least 0.5 seconds.")
    r["seconds"] = seconds
    ds = r.get("duration_scale", 0.0)
    if ds is None:
        ds = 0.0
    if isinstance(ds, bool) or not isinstance(ds, (int, float)) or not math.isfinite(ds) or ds < 0 or ds > 1.5 or (0 < ds < 0.5):
        raise ValueError("duration_scale must be 0 (default) or between 0.5 and 1.5.")
    r["duration_scale"] = float(ds)
    if r["reference"] and not Path(r["reference"]).is_file():
        raise FileNotFoundError("Reference audio file was not found.")
    return r


def next_bucket(length: int, multiple: int) -> int:
    if length <= 0 or multiple < 0:
        raise ValueError("Invalid bucket dimensions.")
    return length if multiple == 0 else ((length + multiple - 1) // multiple) * multiple
