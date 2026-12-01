"""The pipeline's device (boundary.device): INTELLIGENCE_DEVICE and INTELLIGENCE_GPU_MEM_MIB,
the fail-closed GPU check before the worker starts, and the device reaching the NLI and
dense models. No GPU and no model here: torch is a fake module."""

from __future__ import annotations

import asyncio
from types import SimpleNamespace
from typing import Any

import pytest

from intelligence.boundary import device, models, worker
from intelligence.boundary.config import ConfigError, WorkerSettings
from intelligence.boundary.device import DeviceError, DeviceSettings

MIB = 1024 * 1024
BASE = {
    "INTELLIGENCE_SERVICE": "pipeline",
    "NATS_URL": "nats://127.0.0.1:4222",
    "INTELLIGENCE_TRUSTED_KEYS_PATH": "/run/trusted/keys.json",
    "APP_ENV": "development",
}


# --- settings ---------------------------------------------------------------------------


def settings(env: dict[str, str]) -> tuple[DeviceSettings, list[str]]:
    errs: list[str] = []
    return device.settings_from_env(env, errs), errs


def test_default_is_cpu() -> None:
    assert settings({}) == (DeviceSettings("cpu", None), [])
    assert settings({"INTELLIGENCE_DEVICE": " "}) == (DeviceSettings("cpu", None), [])
    assert settings({"INTELLIGENCE_DEVICE": "CPU"}) == (DeviceSettings("cpu", None), [])
    assert WorkerSettings.from_env(BASE).device == DeviceSettings()
    assert not WorkerSettings.from_env(BASE).device.cuda


def test_cuda_with_the_default_cap_and_a_set_one() -> None:
    assert settings({"INTELLIGENCE_DEVICE": "cuda"}) == (DeviceSettings("cuda", 4096), [])
    s, errs = settings({"INTELLIGENCE_DEVICE": "cuda", "INTELLIGENCE_GPU_MEM_MIB": "3072"})
    assert (s, errs) == (DeviceSettings("cuda", 3072), [])
    w = WorkerSettings.from_env({**BASE, "INTELLIGENCE_DEVICE": "cuda"})
    assert w.device.cuda and w.device.gpu_mem_mib == 4096


@pytest.mark.parametrize(
    "env, name",
    [
        ({"INTELLIGENCE_DEVICE": "gpu"}, "INTELLIGENCE_DEVICE"),
        ({"INTELLIGENCE_DEVICE": "cuda:1"}, "INTELLIGENCE_DEVICE"),
        ({"INTELLIGENCE_DEVICE": "mps"}, "INTELLIGENCE_DEVICE"),
        ({"INTELLIGENCE_DEVICE": "auto"}, "INTELLIGENCE_DEVICE"),
        ({"INTELLIGENCE_DEVICE": "cuda", "INTELLIGENCE_GPU_MEM_MIB": "4g"}, "GPU_MEM"),
        ({"INTELLIGENCE_DEVICE": "cuda", "INTELLIGENCE_GPU_MEM_MIB": "100"}, "GPU_MEM"),
        ({"INTELLIGENCE_DEVICE": "cuda", "INTELLIGENCE_GPU_MEM_MIB": "999999"}, "GPU_MEM"),
        ({"INTELLIGENCE_DEVICE": "cuda", "INTELLIGENCE_GPU_MEM_MIB": "-1"}, "GPU_MEM"),
        ({"INTELLIGENCE_GPU_MEM_MIB": "4096"}, "GPU_MEM"),  # a cap without cuda
    ],
)
def test_malformed_settings_are_refused_by_name(env: dict[str, str], name: str) -> None:
    with pytest.raises(ConfigError) as e:
        WorkerSettings.from_env({**BASE, **env})
    assert name in str(e.value)


def test_cuda_is_for_the_pipeline_only() -> None:
    env = {**BASE, "INTELLIGENCE_SERVICE": "echo", "INTELLIGENCE_DEVICE": "cuda"}
    with pytest.raises(ConfigError, match="pipeline service only"):
        WorkerSettings.from_env(env)


def test_from_environ_raises_device_error(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("INTELLIGENCE_DEVICE", "gpu")
    with pytest.raises(DeviceError, match="INTELLIGENCE_DEVICE"):
        device.from_environ()
    monkeypatch.setenv("INTELLIGENCE_DEVICE", "cuda")
    assert device.from_environ() == DeviceSettings("cuda", 4096)


# --- prepare: fail closed ------------------------------------------------------------------


class FakeTensor:
    def __init__(self, value: float, device: str = "cpu") -> None:
        self.value = value
        self.device = device

    def to(self, where: str) -> FakeTensor:
        return FakeTensor(self.value, where)

    def __matmul__(self, other: FakeTensor) -> FakeTensor:
        return FakeTensor(self.value * other.value, self.device)


def fake_torch(
    *,
    cuda_version: str | None = "12.6",
    available: bool = True,
    count: int = 1,
    free_mib: int = 19000,
    total_mib: int = 23000,
    probe_equal: bool = True,
    raises: type[Exception] | None = None,
    kernel_missing: bool = False,
) -> Any:
    calls: dict[str, Any] = {}

    def is_available() -> bool:
        if raises is not None:
            raise raises("driver")
        return available

    def mem_get_info(index: int) -> tuple[int, int]:
        return free_mib * MIB, total_mib * MIB

    def set_fraction(fraction: float, index: int) -> None:
        calls["fraction"] = (fraction, index)

    def precision(p: str) -> None:
        calls["precision"] = p

    def softmax(x: FakeTensor, dim: int) -> FakeTensor:
        if kernel_missing and x.device == "cuda":
            raise RuntimeError("CUDA error: no kernel image is available for execution")
        return x

    class Gen:
        def manual_seed(self, n: int) -> Gen:
            return self

    return SimpleNamespace(
        calls=calls,
        version=SimpleNamespace(cuda=cuda_version),
        cuda=SimpleNamespace(
            is_available=is_available,
            device_count=lambda: count,
            mem_get_info=mem_get_info,
            set_per_process_memory_fraction=set_fraction,
            get_device_name=lambda i: "Synthetic GPU",
            synchronize=lambda: None,
        ),
        backends=SimpleNamespace(
            cuda=SimpleNamespace(matmul=SimpleNamespace(allow_tf32=True)),
            cudnn=SimpleNamespace(allow_tf32=True),
        ),
        set_float32_matmul_precision=precision,
        Generator=Gen,
        float32="float32",
        randn=lambda *a, **k: FakeTensor(2.0),
        softmax=softmax,
        allclose=lambda a, b, **k: probe_equal,
    )


def test_cpu_touches_nothing() -> None:
    class Boom:
        def __getattr__(self, name: str) -> Any:
            raise AssertionError("torch was used for cpu")

    assert device.prepare(DeviceSettings(), torch=Boom()) == "cpu"


def test_cuda_ready_sets_full_float32_and_the_cap() -> None:
    t = fake_torch()
    assert device.prepare(DeviceSettings("cuda", 4600), torch=t) == "cuda"
    assert t.calls["precision"] == "highest"
    assert t.backends.cuda.matmul.allow_tf32 is False
    assert t.backends.cudnn.allow_tf32 is False
    fraction, index = t.calls["fraction"]
    assert index == 0 and fraction == pytest.approx(0.2)


@pytest.mark.parametrize(
    "torch, why",
    [
        (fake_torch(cuda_version=None), "CPU build of PyTorch"),
        (fake_torch(available=False), "no GPU is visible"),
        (fake_torch(count=0), "no GPU is visible"),
        (fake_torch(raises=RuntimeError), "no GPU is visible"),
        (fake_torch(free_mib=2000), "more than the GPU's free memory"),
        (fake_torch(probe_equal=False), "float32 differs"),
        # A GPU newer than the build's kernels: cuBLAS can still multiply, PyTorch's own
        # kernels can't (seen on a Blackwell card with the CUDA 12.6 build).
        (fake_torch(kernel_missing=True), "failed a test"),
    ],
)
def test_cuda_unusable_refuses_with_the_way_back(torch: Any, why: str) -> None:
    with pytest.raises(DeviceError) as e:
        device.prepare(DeviceSettings("cuda", 4096), torch=torch)
    assert why in str(e.value)
    assert "PIPELINE_DEVICE=cpu" in str(e.value)
    assert "fraction" not in torch.calls  # never half set up


def test_a_failing_gpu_call_is_a_device_error() -> None:
    t = fake_torch()

    def broken(index: int) -> tuple[int, int]:
        raise RuntimeError("CUDA error: synthetic")

    t.cuda.mem_get_info = broken
    with pytest.raises(DeviceError, match="failed a test"):
        device.prepare(DeviceSettings("cuda", 4096), torch=t)


def test_the_worker_checks_the_gpu_before_anything_connects(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    seen: list[DeviceSettings] = []

    def refuse(s: DeviceSettings) -> str:
        seen.append(s)
        raise DeviceError("synthetic: no GPU")

    def never(*a: Any, **k: Any) -> Any:
        raise AssertionError("reached past the device check")

    monkeypatch.setattr(device, "prepare", refuse)
    monkeypatch.setattr(worker, "build_verifier", never)
    s = WorkerSettings.from_env({**BASE, "INTELLIGENCE_DEVICE": "cuda"})
    with pytest.raises(DeviceError):
        asyncio.run(worker.run_service(s))
    assert seen == [DeviceSettings("cuda", 4096)]


def test_the_cli_exits_2_on_a_device_error(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    from intelligence import cli

    async def refuse(settings: WorkerSettings) -> None:
        raise DeviceError("INTELLIGENCE_DEVICE=cuda but no GPU is visible")

    for k, v in {**BASE, "INTELLIGENCE_DEVICE": "cuda"}.items():
        monkeypatch.setenv(k, v)
    monkeypatch.setattr(worker, "run_service", refuse)
    assert cli.main(["worker", "--service", "pipeline"]) == 2
    assert "device refused" in capsys.readouterr().err


# --- the device reaches the models ---------------------------------------------------------


def test_nli_factory_on_cuda_requires_the_model(monkeypatch: pytest.MonkeyPatch) -> None:
    from intelligence.agents import hga_nli

    seen: list[dict[str, Any]] = []

    class Recorder:
        def __init__(self, **kw: Any) -> None:
            seen.append(kw)

    monkeypatch.setattr(hga_nli, "NLIEntailmentVerifier", Recorder)
    models.nli_factory("cross-encoder/x", lambda: None, pinned_nli=False, device="cuda")()
    # On cuda a model that fails to load raises (the job escalates): never the rule-based
    # checks, which would pass as "working" while checking nothing like the model does.
    assert seen == [{"model_name": "cross-encoder/x", "device": "cuda", "require_model": True}]
    seen.clear()
    models.nli_factory("cross-encoder/x", lambda: None, pinned_nli=False)()
    assert seen == [{"model_name": "cross-encoder/x", "device": "cpu"}]  # as before


def test_local_parts_puts_both_models_on_the_device(monkeypatch: pytest.MonkeyPatch) -> None:
    from intelligence.knowledge_base import kb_builder

    nli_devices: list[str] = []
    dense_devices: list[str] = []
    retriever_devices: list[str] = []

    def nli_factory(*a: Any, device: str = "cpu", **k: Any) -> Any:
        nli_devices.append(device)
        return lambda: object()

    def dense_factory(name: str, device: str = "cpu") -> Any:
        dense_devices.append(device)
        return lambda: None

    class Retriever:
        def __init__(self, *, dense_model: str, device: str, encoder: Any) -> None:
            retriever_devices.append(device)

        def index_kb(self, kb: Any) -> None:
            pass

    class Generator:
        name = "synthetic"

    monkeypatch.setattr(models, "nli_factory", nli_factory)
    monkeypatch.setattr(models, "dense_factory", dense_factory)
    monkeypatch.setattr(kb_builder, "HybridRetriever", Retriever)
    for want in ("cuda", "cpu"):
        nli_devices.clear(), dense_devices.clear(), retriever_devices.clear()
        build, _ = models.local_parts(generator=Generator(), device=want)
        build([])
        assert nli_devices == dense_devices == retriever_devices == [want]


def test_local_parts_puts_verified_folders_on_the_device(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Any
) -> None:
    seen: list[str] = []

    def local_nli(folder: Any, device: str = "cpu") -> Any:
        seen.append(device)
        return lambda: object()

    monkeypatch.setattr(models, "_local_nli", local_nli)
    monkeypatch.setattr(models, "set_hub_offline", lambda: None)
    models.local_parts(
        generator=SimpleNamespace(name="synthetic"),
        local_models={"dense": tmp_path, "nli": tmp_path},
        device="cuda",
    )
    assert seen == ["cuda"]


def test_real_torch_without_cuda_is_refused() -> None:
    torch = pytest.importorskip("torch")
    if torch.version.cuda and torch.cuda.is_available():
        pytest.skip("a usable GPU is present")
    with pytest.raises(DeviceError, match="PIPELINE_DEVICE=cpu"):
        device.prepare(DeviceSettings("cuda", 4096))


def test_missing_torch_is_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    import sys

    monkeypatch.setitem(sys.modules, "torch", None)  # import torch raises ImportError
    with pytest.raises(DeviceError, match="not installed"):
        device.prepare(DeviceSettings("cuda", 4096))


def test_local_parts_refuses_any_other_device() -> None:
    with pytest.raises(ConfigError):
        models.local_parts(generator=object(), device="cuda:1")


def test_the_router_builds_on_the_settings_device(monkeypatch: pytest.MonkeyPatch) -> None:
    seen: list[Any] = []

    def fake_parts(*a: Any, **k: Any) -> Any:
        seen.append(k.get("device", "cpu"))
        return (lambda chunks, profile=None, generator_override=None: None), {"dense": "d"}

    monkeypatch.setattr(models, "local_parts", fake_parts)
    models.build_model_router(WorkerSettings.from_env({**BASE, "INTELLIGENCE_DEVICE": "cuda"}))
    models.build_model_router(WorkerSettings.from_env(BASE))
    assert seen == ["cuda", "cpu"]
