"""The device the pipeline's own models run on: the claim checks (the NLI model of the
HGA, agents.hga_nli) and the embeddings (the dense retriever's sentence-transformers
model). deploy/README.md, "Pipeline on the GPU", is the runbook.

  INTELLIGENCE_DEVICE        ``cpu`` (the default) or ``cuda``
  INTELLIGENCE_GPU_MEM_MIB   with cuda only: the most GPU memory PyTorch's allocator may
                             hold, in MiB (default 4096; 512 to 65536). It shares the GPU
                             with the answer model (gpu-model), so it is a hard cap: a
                             job past it fails and escalates, it never takes the answer
                             model's memory

cuda fails closed. Before the worker starts, prepare() checks that this is a CUDA build
of PyTorch, that a GPU is visible, that the cap fits the GPU's free memory, and that a
fixed float32 product and softmax on the GPU equal the CPU's (the softmax runs one of
PyTorch's own kernels: a GPU this build has no kernels for, such as a newer
architecture than CUDA 12.6 knows, fails here and not on the first question, while the
product alone, through cuBLAS, can still pass); any failure stops the worker with a
message naming what to change (the deploy's pipeline step then fails with it). There is
no fallback to the CPU: a silent one would hide a tenfold slowdown behind a "working"
service. Going back to the CPU is one line in the host's .env (PIPELINE_DEVICE=cpu).

Numerics: the thresholds of the checks (entailment 0.7, contradiction 0.5, the support
gate) were tuned on the CPU in float32. On the GPU the models stay float32 (never
float16) and TF32 is off for matrix products and cuDNN, so the GPU computes in full
float32 too; the differences left (summation order) are around 1e-6 in a probability.
intelligence.tools.nli_bench measures them, and the decisions, on synthetic claims.
"""

from __future__ import annotations

import logging
import os
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any

log = logging.getLogger("intelligence.boundary.device")

DEVICE_VAR = "INTELLIGENCE_DEVICE"
GPU_MEM_VAR = "INTELLIGENCE_GPU_MEM_MIB"
DEVICES = ("cpu", "cuda")
DEFAULT_GPU_MEM_MIB = 4096
MIN_GPU_MEM_MIB = 512
MAX_GPU_MEM_MIB = 65536
_MIB = 1024 * 1024
# How far the GPU's float32 product may be from the CPU's (summation order only; TF32 is
# off). TF32 would miss it by about 1e-3.
_PROBE_TOLERANCE = 1e-4

_BACK_TO_CPU = 'set PIPELINE_DEVICE=cpu (deploy/README.md, "Pipeline on the GPU")'


class DeviceError(RuntimeError):
    """The requested device can't be used. The message names settings, never values
    from the environment beyond the device itself."""


@dataclass(frozen=True)
class DeviceSettings:
    """INTELLIGENCE_DEVICE and, with cuda, the allocator's cap in MiB."""

    device: str = "cpu"
    gpu_mem_mib: int | None = None

    @property
    def cuda(self) -> bool:
        return self.device == "cuda"


def settings_from_env(env: Mapping[str, str], errs: list[str]) -> DeviceSettings:
    """The device settings, appending to errs (names only) for anything malformed."""
    raw = env.get(DEVICE_VAR, "").strip().lower() or "cpu"
    mem_raw = env.get(GPU_MEM_VAR, "").strip()
    if raw not in DEVICES:
        errs.append(f"{DEVICE_VAR} must be cpu or cuda")
        return DeviceSettings()
    if raw == "cpu":
        if mem_raw:
            errs.append(f"{GPU_MEM_VAR} is for {DEVICE_VAR}=cuda only")
        return DeviceSettings()
    mem = DEFAULT_GPU_MEM_MIB
    if mem_raw:
        if not mem_raw.isdigit() or not MIN_GPU_MEM_MIB <= int(mem_raw) <= MAX_GPU_MEM_MIB:
            errs.append(f"{GPU_MEM_VAR} must be {MIN_GPU_MEM_MIB} to {MAX_GPU_MEM_MIB} (MiB)")
            return DeviceSettings()
        mem = int(mem_raw)
    return DeviceSettings(device="cuda", gpu_mem_mib=mem)


def from_environ() -> DeviceSettings:
    """The settings from this process's environment; ConfigError-free: a malformed
    value raises DeviceError (for tools outside the worker, intelligence.tools.nli_bench)."""
    errs: list[str] = []
    s = settings_from_env(os.environ, errs)
    if errs:
        raise DeviceError("; ".join(errs))
    return s


def prepare(settings: DeviceSettings, torch: Any = None) -> str:
    """Make the device ready before any model loads, and return its name for the models
    (``cpu`` or ``cuda``). On cpu nothing is touched (not even an import of torch). On
    cuda: the checks in the module docstring, float32 without TF32, and the allocator's
    cap. Raises DeviceError. torch is for tests (a fake module); None imports it."""
    if not settings.cuda:
        return "cpu"
    if torch is None:
        try:
            import torch as torch_module
        except ImportError:
            raise DeviceError(
                f"{DEVICE_VAR}=cuda but PyTorch is not installed; {_BACK_TO_CPU}"
            ) from None
        torch = torch_module
    if not getattr(torch.version, "cuda", None):
        raise DeviceError(
            f"{DEVICE_VAR}=cuda but this image has the CPU build of PyTorch: use the CUDA "
            f"pipeline image (PIPELINE_GPU_IMAGE), or {_BACK_TO_CPU}"
        )
    try:
        available = bool(torch.cuda.is_available()) and int(torch.cuda.device_count()) > 0
    except Exception as e:  # a driver that can't be loaded raises here
        log.error("device.cuda_probe_failed error=%s", type(e).__name__)
        available = False
    if not available:
        raise DeviceError(
            f"{DEVICE_VAR}=cuda but no GPU is visible to the worker (the container needs "
            f"compose.pipeline-gpu.yml in COMPOSE_FILE, and the host the NVIDIA driver and "
            f"its CDI spec); {_BACK_TO_CPU}"
        )
    mem_mib = settings.gpu_mem_mib or DEFAULT_GPU_MEM_MIB
    try:
        free, total = (int(v) for v in torch.cuda.mem_get_info(0))
        # Full float32, as the thresholds were tuned with (module docstring).
        torch.set_float32_matmul_precision("highest")
        torch.backends.cuda.matmul.allow_tf32 = False
        torch.backends.cudnn.allow_tf32 = False
        if mem_mib * _MIB > free:
            raise DeviceError(
                f"{GPU_MEM_VAR}={mem_mib} is more than the GPU's free memory "
                f"({free // _MIB} MiB of {total // _MIB} MiB); lower it, or {_BACK_TO_CPU}"
            )
        _probe(torch)
        torch.cuda.set_per_process_memory_fraction(mem_mib * _MIB / total, 0)
    except DeviceError:
        raise
    except Exception as e:
        log.error("device.cuda_probe_failed error=%s", type(e).__name__)
        raise DeviceError(f"{DEVICE_VAR}=cuda but the GPU failed a test; {_BACK_TO_CPU}") from None
    name = str(torch.cuda.get_device_name(0))
    log.info(
        "device: cuda (%s), float32 without TF32, allocator capped at %d MiB of %d MiB",
        name,
        mem_mib,
        total // _MIB,
    )
    return "cuda"


def _probe(torch: Any) -> None:
    """A fixed float32 product and softmax on the GPU equal the CPU's within
    _PROBE_TOLERANCE (module docstring)."""
    g = torch.Generator().manual_seed(0)
    a = torch.randn(64, 64, generator=g, dtype=torch.float32)
    b = torch.randn(64, 64, generator=g, dtype=torch.float32)
    want = torch.softmax(a @ b, dim=-1)
    got = torch.softmax(a.to("cuda") @ b.to("cuda"), dim=-1).to("cpu")
    torch.cuda.synchronize()
    if not torch.allclose(got, want, rtol=0.0, atol=_PROBE_TOLERANCE):
        raise DeviceError(
            f"{DEVICE_VAR}=cuda but the GPU's float32 differs from the CPU's; {_BACK_TO_CPU}"
        )
