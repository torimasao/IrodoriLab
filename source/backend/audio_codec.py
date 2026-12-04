"""OpenAI-compatible audio encoding and punctuation-aware text chunking.

Portions adapted from Irodori-TTS-Server (Copyright (c) 2026 Aratako, MIT License).
"""
from __future__ import annotations

from io import BytesIO
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory
from typing import Any

CONTENT_TYPES = {
    "mp3": "audio/mpeg",
    "opus": "audio/opus",
    "flac": "audio/flac",
    "wav": "audio/wav",
    "pcm": "audio/pcm",
}

STRONG_BOUNDARIES = frozenset("。．.!！?？\n\r")
WEAK_BOUNDARIES = frozenset("、，,")
CHUNK_BOUNDARIES = STRONG_BOUNDARIES | WEAK_BOUNDARIES


def normalize_response_format(value: str | None, *, default: str = "wav") -> str:
    fmt = (default if value is None or str(value).strip() == "" else str(value)).strip().lower()
    if fmt not in CONTENT_TYPES:
        allowed = ", ".join(sorted(CONTENT_TYPES))
        raise ValueError(f"Unsupported response_format={value!r}. Expected one of: {allowed}.")
    return fmt


def split_text_for_speech(
    text: str,
    *,
    min_chars: int = 40,
    sentence_min_chars: int = 12,
) -> list[str]:
    """Split text into natural utterances to preserve long-tail stability.

    Strong sentence endings (。！？!?) split once at least ``sentence_min_chars``
    non-space characters have accumulated (capped by ``min_chars``). Weak pauses
    (、，,) split only when a long clause exceeds ``min_chars``.
    """
    weak_min = max(1, int(min_chars))
    strong_min = max(1, min(int(sentence_min_chars), weak_min))
    chunks: list[str] = []
    current: list[str] = []
    current_chars = 0

    for char in text:
        current.append(char)
        if not char.isspace():
            current_chars += 1
        if char in STRONG_BOUNDARIES:
            if current_chars >= strong_min:
                chunk = "".join(current).strip()
                if chunk:
                    chunks.append(chunk)
                current = []
                current_chars = 0
        elif char in WEAK_BOUNDARIES:
            if current_chars >= weak_min:
                chunk = "".join(current).strip()
                if chunk:
                    chunks.append(chunk)
                current = []
                current_chars = 0

    tail = "".join(current).strip()
    if tail:
        chunks.append(tail)
    return chunks or [text]


def concat_audio_chunks(
    audios: list[Any],
    chunk_texts: list[str],
    sample_rate: int,
    *,
    fade_ms: float = 5.0,
    sentence_pause_ms: float = 140.0,
    clause_pause_ms: float = 70.0,
) -> Any:
    """Concatenate synthesized chunk tensors with tiny edge fades and natural pauses."""
    import torch

    if not audios:
        raise ValueError("No audio chunks to concatenate.")
    normalized = []
    for a in audios:
        t = a.detach().cpu().float()
        if t.ndim == 1:
            t = t.unsqueeze(0)
        normalized.append(t)
    if len(normalized) == 1:
        return normalized[0]

    channels = normalized[0].shape[0]
    fade_samples = max(1, int(round(sample_rate * fade_ms / 1000.0)))
    sentence_gap = max(0, int(round(sample_rate * sentence_pause_ms / 1000.0)))
    clause_gap = max(0, int(round(sample_rate * clause_pause_ms / 1000.0)))

    pieces = []
    last_idx = len(normalized) - 1
    for i, chunk in enumerate(normalized):
        seg = chunk.clone()
        n = seg.shape[-1]
        f = min(fade_samples, n // 4)
        if f > 1:
            ramp = torch.linspace(0.0, 1.0, f, dtype=seg.dtype)
            if i > 0:
                seg[:, :f] *= ramp
            if i < last_idx:
                seg[:, -f:] *= torch.flip(ramp, dims=[0])
        pieces.append(seg)
        if i < last_idx:
            text_i = chunk_texts[i].strip() if i < len(chunk_texts) else ""
            ends_strong = bool(text_i) and text_i[-1] in STRONG_BOUNDARIES
            gap = sentence_gap if ends_strong else clause_gap
            if gap > 0:
                pieces.append(torch.zeros((channels, gap), dtype=seg.dtype))
    return torch.cat(pieces, dim=-1)


def supported_formats() -> dict[str, bool]:
    """Probe which response formats can be encoded in the current Python environment."""
    result = {"wav": True, "pcm": True, "flac": False, "mp3": False, "opus": False}
    try:
        import soundfile as sf

        result["wav"] = bool(sf.check_format("WAV"))
        result["flac"] = bool(sf.check_format("FLAC"))
        result["mp3"] = bool(sf.check_format("MP3", "MPEG_LAYER_III"))
        result["opus"] = bool(sf.check_format("OGG", "OPUS"))
    except Exception:
        pass
    if shutil.which("ffmpeg"):
        result["mp3"] = True
        result["opus"] = True
        result["flac"] = True
    return result


def encode_audio(audio: Any, sample_rate: int, response_format: str) -> bytes:
    """Encode a (channels, samples) or (samples,) float tensor to target format bytes."""
    import torch

    fmt = normalize_response_format(response_format, default="wav")
    wav = audio.detach().cpu().float()
    if wav.ndim == 1:
        wav = wav.unsqueeze(0)
    if wav.ndim != 2:
        raise ValueError(f"Expected audio shape (channels, samples), got {tuple(wav.shape)}")
    wav = wav.clamp(-1.0, 1.0).contiguous()

    if fmt == "pcm":
        pcm = (wav.squeeze(0).numpy() * 32767.0).astype("<i2", copy=False)
        return pcm.tobytes()

    soundfile_exc = None
    if fmt in {"wav", "flac", "mp3", "opus"}:
        try:
            return _encode_with_soundfile(wav, int(sample_rate), fmt)
        except Exception as exc:
            if fmt in {"wav", "flac"}:
                raise
            soundfile_exc = exc

    try:
        return _encode_with_torchaudio(wav, int(sample_rate), fmt)
    except Exception as torchaudio_exc:
        try:
            return _encode_with_ffmpeg(wav, int(sample_rate), fmt)
        except Exception as ffmpeg_exc:
            details = [f"torchaudio: {torchaudio_exc}"]
            if soundfile_exc is not None:
                details.insert(0, f"soundfile: {soundfile_exc}")
            details.append(f"ffmpeg: {ffmpeg_exc}")
            raise RuntimeError(
                f"Failed to encode audio as {fmt}. Install soundfile with MP3/Opus support "
                "or ffmpeg in PATH, or request response_format='wav'/'flac'/'pcm'. "
                f"Encoder errors: {'; '.join(details)}"
            ) from ffmpeg_exc


def _soundfile_format(fmt: str) -> tuple[str, str | None]:
    if fmt == "mp3":
        return "MP3", "MPEG_LAYER_III"
    if fmt == "opus":
        return "OGG", "OPUS"
    return fmt.upper(), None


def _encode_with_soundfile(wav: Any, sample_rate: int, fmt: str) -> bytes:
    import soundfile as sf

    audio = wav.transpose(0, 1).numpy()
    sf_format, subtype = _soundfile_format(fmt)
    buffer = BytesIO()
    sf.write(buffer, audio, sample_rate, format=sf_format, subtype=subtype)
    return buffer.getvalue()


def _torchaudio_format(fmt: str) -> str:
    if fmt == "opus":
        return "ogg"
    return fmt


def _torchaudio_suffix(fmt: str) -> str:
    if fmt == "opus":
        return ".opus"
    return f".{fmt}"


def _encode_with_torchaudio(wav: Any, sample_rate: int, fmt: str) -> bytes:
    import torchaudio

    with TemporaryDirectory() as directory:
        path = Path(directory) / f"speech{_torchaudio_suffix(fmt)}"
        torchaudio.save(str(path), wav, sample_rate, format=_torchaudio_format(fmt))
        return path.read_bytes()


def _ffmpeg_format(fmt: str) -> str:
    if fmt == "opus":
        return "ogg"
    return fmt


def _ffmpeg_codec(fmt: str) -> str:
    if fmt == "mp3":
        return "libmp3lame"
    if fmt == "opus":
        return "libopus"
    return fmt


def _encode_with_ffmpeg(wav: Any, sample_rate: int, fmt: str) -> bytes:
    import soundfile as sf

    ffmpeg = shutil.which("ffmpeg")
    if ffmpeg is None:
        raise RuntimeError("ffmpeg executable was not found in PATH")

    with TemporaryDirectory() as directory:
        source = Path(directory) / "speech.wav"
        target = Path(directory) / f"speech{_torchaudio_suffix(fmt)}"
        sf.write(source, wav.transpose(0, 1).numpy(), sample_rate, format="WAV")
        command = [
            ffmpeg,
            "-hide_banner",
            "-loglevel",
            "error",
            "-y",
            "-i",
            str(source),
            "-codec:a",
            _ffmpeg_codec(fmt),
            "-f",
            _ffmpeg_format(fmt),
            str(target),
        ]
        subprocess.run(command, check=True, capture_output=True)
        return target.read_bytes()
