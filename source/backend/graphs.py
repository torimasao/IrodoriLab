"""Bounded direct CUDA Graph adapter for Irodori's diffusion forward.

No torch.compile, no Triton dependency, no on-disk model modifications.
A capture is accepted only after an eager/replay numerical comparison.
The budget limits retained, estimated extra reserved memory, NOT transient peak
memory and NOT the memory usage of other applications. See README.
"""
from __future__ import annotations
from collections import OrderedDict
from dataclasses import dataclass
import gc
import inspect
import math
import sys
import time
from typing import Any, Callable
import torch
from policy import next_bucket, Cancelled

MIB = 1024 * 1024


def _graph_safe_get_timestep_embedding(timestep: torch.Tensor, dim: int) -> torch.Tensor:
    """Drop-in CUDA-graph-safe equivalent of irodori_tts.model.get_timestep_embedding.

    Avoids ``torch.tensor(10000.0, device=timestep.device, ...)`` inside stream
    capture, which performs a host-to-device copy rejected by CUDA Graph capture.
    """
    assert dim % 2 == 0
    half = dim // 2
    freqs = 1000.0 * torch.exp(
        (-math.log(10000.0) / half)
        * torch.arange(half, device=timestep.device, dtype=torch.float32)
    )
    args = timestep[:, None].float() * freqs[None, :]
    return torch.cat([torch.cos(args), torch.sin(args)], dim=-1).to(timestep.dtype)


def _needs_timestep_embedding_patch(fn: Any) -> bool:
    if not callable(fn) or fn is _graph_safe_get_timestep_embedding:
        return False
    try:
        sig = inspect.signature(fn)
        params = list(sig.parameters.values())
        if len(params) != 2 or [p.name for p in params] != ["timestep", "dim"]:
            return False
        src = inspect.getsource(fn)
    except (OSError, TypeError, ValueError):
        return False
    return "torch.tensor(10000.0" in src


def signature(value: Any):
    if isinstance(value, torch.Tensor):
        if type(value) is not torch.Tensor or value.layout != torch.strided:
            raise TypeError("Only ordinary strided input tensors can be graphed.")
        return ("tensor", tuple(value.shape), str(value.dtype), str(value.device))
    if isinstance(value, dict):
        return ("dict", tuple((k, signature(v)) for k, v in sorted(value.items())))
    if isinstance(value, (list, tuple)):
        return (type(value).__name__, tuple(signature(v) for v in value))
    if value is None or type(value) in (bool, int, float, str):
        return (type(value).__name__, value)
    raise TypeError(f"Unsupported graph argument: {type(value).__name__}")


def map_tensors(value: Any, fn: Callable):
    if isinstance(value, torch.Tensor):
        return fn(value)
    if isinstance(value, dict):
        return {k: map_tensors(v, fn) for k, v in value.items()}
    if isinstance(value, list):
        return [map_tensors(v, fn) for v in value]
    if isinstance(value, tuple):
        return tuple(map_tensors(v, fn) for v in value)
    return value


def copy_tree(dst, src):
    if isinstance(dst, torch.Tensor):
        dst.copy_(src)
    elif isinstance(dst, dict):
        for k in dst:
            copy_tree(dst[k], src[k])
    elif isinstance(dst, (list, tuple)):
        for d, s in zip(dst, src, strict=True):
            copy_tree(d, s)


def all_cuda(value: Any) -> bool:
    devices = []
    map_tensors(value, lambda t: devices.append(t.device.type) or t)
    return bool(devices) and all(d == "cuda" for d in devices)


def pad_forward(kw: dict, multiple: int) -> tuple[dict, int]:
    """Experimental masked padding: do NOT lengthen duration or cut real samples."""
    x = kw["x_t"]
    n = int(x.shape[1])
    if multiple == 0:
        return kw, n
    target = next_bucket(n, multiple)
    kw = dict(kw)
    mask = kw.get("latent_mask")
    if mask is None:
        mask = torch.ones(x.shape[:2], dtype=torch.bool, device=x.device)
    if target > n:
        x = torch.cat([x, x.new_zeros((x.shape[0], target - n, x.shape[2]))], dim=1)
        mask = torch.cat([mask, mask.new_zeros((mask.shape[0], target - n))], dim=1)
    kw["x_t"] = x
    kw["latent_mask"] = mask
    return kw, n


@dataclass
class Entry:
    graph: Any
    inputs: dict
    output: Any
    estimated_bytes: int


class GraphAdapter:
    def __init__(self, model, *, enabled: bool, max_graphs: int = 2,
                 budget_mib: int = 512, free_guard_mib: int = 2048,
                 bucket_frames: int = 0, emit: Callable = lambda *a, **k: None,
                 check_cancel: Callable = lambda: None):
        self.original = model.forward_with_encoded_conditions
        self.call_signature = inspect.signature(self.original)
        self.enabled = bool(enabled)
        self.max_graphs = max_graphs
        self.budget = budget_mib * MIB
        self.guard = free_guard_mib * MIB
        self.bucket = bucket_frames
        self.emit = emit
        self.check_cancel = check_cancel
        self.cache: OrderedDict = OrderedDict()
        self.seen: OrderedDict = OrderedDict()
        self.blocked: set = set()
        self.capture_count = 0
        self.replays = 0
        self.eager_calls = 0
        self.fallbacks = 0
        self.capturing_seconds = 0.0
        self.last_reason = "disabled" if not enabled else "waiting_for_shape"
        self._model = model
        self._installed = False
        self._patched_timestep_embed = None
        self._warned = set()
        self._generation = 0

    def install(self):
        if self._installed:
            return
        if self.enabled:
            module = sys.modules.get(type(self._model).__module__)
            orig_embed = getattr(module, "get_timestep_embedding", None) if module is not None else None
            if _needs_timestep_embedding_patch(orig_embed):
                setattr(module, "get_timestep_embedding", _graph_safe_get_timestep_embedding)
                self._patched_timestep_embed = (module, orig_embed)
        self._model.forward_with_encoded_conditions = self.forward
        self._installed = True

    def detach(self):
        if self._patched_timestep_embed is not None:
            module, orig_embed = self._patched_timestep_embed
            if getattr(module, "get_timestep_embedding", None) is _graph_safe_get_timestep_embedding:
                setattr(module, "get_timestep_embedding", orig_embed)
            self._patched_timestep_embed = None
        if self._installed:
            self._model.forward_with_encoded_conditions = self.original
            self._installed = False
        self.clear()

    @property
    def retained_bytes(self):
        return sum(e.estimated_bytes for e in self.cache.values())

    def stats(self):
        return dict(enabled=self.enabled, active=len(self.cache), captures=self.capture_count,
                    replays=self.replays, eager=self.eager_calls, fallbacks=self.fallbacks,
                    estimated_graph_mib=round(self.retained_bytes / MIB, 1),
                    capture_seconds=round(self.capturing_seconds, 3), reason=self.last_reason,
                    bucket_frames=self.bucket)

    def notify(self, reason, **extra):
        self.last_reason = reason
        if reason not in self._warned:
            self._warned.add(reason)
            self.emit("graph_notice", reason=reason, **extra)

    def clear(self):
        if self.cache:
            torch.cuda.synchronize()
            self.cache.clear()
            gc.collect()
            torch.cuda.empty_cache()
        self._generation += 1

    def _evict(self):
        if self.cache:
            torch.cuda.synchronize()
            _, entry = self.cache.popitem(last=False)
            del entry
            gc.collect()
            torch.cuda.empty_cache()

    def before_request(self):
        if self.enabled and torch.cuda.is_available():
            free, _ = torch.cuda.mem_get_info()
            if free < self.guard:
                self.clear()
                self.notify("low_free_memory")

    def _eager(self, args, kwargs):
        self.eager_calls += 1
        return self.original(*args, **kwargs)

    def forward(self, *args, **kwargs):
        self.check_cancel()
        if not self.enabled:
            return self._eager(args, kwargs)
        bound = self.call_signature.bind(*args, **kwargs)
        bound.apply_defaults()
        original_kw = dict(bound.arguments)
        if "x_t" not in original_kw or not all_cuda(original_kw):
            self.notify("not_cuda")
            return self._eager(args, kwargs)
        kw, original_length = pad_forward(original_kw, self.bucket)
        try:
            # Autocast is part of the graph's executable contract.
            amp = (torch.is_autocast_enabled("cuda"), str(torch.get_autocast_dtype("cuda")))
            key = (signature(kw), amp)
        except TypeError:
            self.notify("unsupported_argument")
            return self._eager(args, kwargs)
        if key in self.blocked:
            return self._eager(args, kwargs)
        if key not in self.cache:
            count = self.seen.pop(key, 0) + 1
            self.seen[key] = count
            while len(self.seen) > 128:
                self.seen.popitem(last=False)
            if count < 2:
                return self._eager(args, kwargs)
            free, _ = torch.cuda.mem_get_info()
            if free < self.guard + 256 * MIB:
                self.notify("low_free_memory")
                return self._eager(args, kwargs)
            while len(self.cache) >= self.max_graphs:
                self._evict()
            if self.retained_bytes >= self.budget:
                self._evict()
            started = time.perf_counter()
            try:
                self._capture(key, kw, original_kw, original_length)
            except Cancelled:
                raise
            except Exception as exc:
                self.fallbacks += 1
                # A failed capture can leave a non-sticky cudaErrorStreamCaptureInvalidated
                # in CUDA's thread-local last-error slot even after restoring the stream.
                # Drain any pending non-sticky error and confirm a real CUDA op + sync
                # succeeds before falling back to eager execution.
                try:
                    if kw["x_t"].device.type == "cuda" and torch.cuda.is_available():
                        dev = kw["x_t"].device
                        cudart = getattr(torch.cuda, "cudart", None)
                        if callable(cudart):
                            try:
                                cudart().cudaGetLastError()
                            except Exception:
                                pass
                        try:
                            _ = torch.zeros(1, device=dev) + 1
                        except Exception:
                            pass
                        _ = torch.zeros(1, device=dev) + 1
                    torch.cuda.synchronize()
                    torch.cuda.empty_cache()
                except Exception as sync_exc:
                    raise RuntimeError("CUDA context unhealthy; stop/restart the engine.") from sync_exc
                self.blocked.add(key)
                self.notify("capture_failed", detail=f"{type(exc).__name__}: {str(exc)[:600]}")
                if len(self.blocked) >= 3:
                    self.enabled = False
                    self.notify("disabled_after_failures")
            finally:
                self.capturing_seconds += time.perf_counter() - started
            if key not in self.cache:
                return self._eager(args, kwargs)
        entry = self.cache[key]
        self.cache.move_to_end(key)
        self.check_cancel()
        copy_tree(entry.inputs, kw)  # Never reuse stale text/speaker/KV values.
        entry.graph.replay()
        # Ownership must not escape to a later replay's static output buffer.
        output = entry.output[:, :original_length].clone()
        self.replays += 1
        self.last_reason = "replay"
        return output

    def _capture(self, key, kw, original_kw, n):
        self.emit("phase", phase="graph_prepare")
        self.check_cancel()
        device = kw["x_t"].device
        torch.cuda.synchronize(device)
        before = torch.cuda.memory_reserved(device)
        static = map_tensors(kw, lambda t: t.detach().clone(memory_format=torch.contiguous_format))
        stream = torch.cuda.Stream(device=device)
        stream.wait_stream(torch.cuda.current_stream(device))
        with torch.cuda.stream(stream):
            for _ in range(3):
                self.original(**static)
        torch.cuda.current_stream(device).wait_stream(stream)
        torch.cuda.synchronize(device)
        self.check_cancel()
        graph = torch.cuda.CUDAGraph()
        # No CPU progress callbacks or cancellation checks INSIDE capture.
        # PyTorch's torch.cuda.graph.__exit__ calls capture_end() before restoring
        # stream_ctx; if capture_end() raises cudaErrorStreamCaptureInvalidated,
        # the current stream would remain stuck on the failed capture stream.
        # Always restore prev_stream in finally so eager fallback runs cleanly.
        prev_stream = torch.cuda.current_stream(device)
        capture_exc = None
        try:
            with torch.cuda.graph(graph, stream=stream):
                try:
                    output = self.original(**static)
                except Exception as exc:
                    capture_exc = exc
                    raise
        except Exception as exc:
            if capture_exc is not None and capture_exc is not exc:
                raise RuntimeError(
                    f"CUDA Graph capture failed ({type(capture_exc).__name__}: {capture_exc})"
                ) from capture_exc
            raise
        finally:
            torch.cuda.set_stream(prev_stream)
        graph.replay()
        torch.cuda.synchronize(device)
        self.emit("phase", phase="graph_verify")
        eager = self.original(**original_kw)
        ok = torch.allclose(output[:, :n], eager, atol=0.005, rtol=0.005, equal_nan=False)
        del eager
        if not ok:
            del output, graph, static
            gc.collect()
            torch.cuda.empty_cache()
            raise RuntimeError("Eager/replay numerical check failed (atol=rtol=0.005).")
        torch.cuda.synchronize(device)
        # Include all allocators that PyTorch reports as extra reserved memory.
        estimated = max(0, torch.cuda.memory_reserved(device) - before)
        free, _ = torch.cuda.mem_get_info(device)
        if estimated + self.retained_bytes > self.budget or free < self.guard:
            del output, graph, static
            gc.collect()
            torch.cuda.empty_cache()
            self.blocked.add(key)
            self.notify("retention_budget_exceeded")
            return
        self.cache[key] = Entry(graph, static, output, estimated)
        self.capture_count += 1
        self.emit("graph_ready", graphs=len(self.cache), estimated_mib=round(estimated/MIB, 1))
        self.emit("phase", phase="synthesizing")
