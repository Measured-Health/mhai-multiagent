"""The CPU and CUDA images run the same torch release (pyproject.toml, the cpu and cuda
groups): the NLI thresholds were tuned on the CPU build, and the GPU's numbers are
compared against it (deploy/README.md, "Pipeline on the GPU"). A lock where the two
drift apart (an index that stopped publishing) fails here, not on the GPU host."""

from __future__ import annotations

import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def _torch_versions() -> dict[str, set[str]]:
    lock = tomllib.loads((ROOT / "uv.lock").read_text())
    pkg = next(p for p in lock["package"] if p["name"] == "intelligence")
    groups = pkg["dev-dependencies"]
    return {g: {d["version"] for d in groups[g] if d["name"] == "torch"} for g in ("cpu", "cuda")}


def test_cpu_and_cuda_lock_the_same_torch_release() -> None:
    v = _torch_versions()
    assert "+cpu" in "".join(v["cpu"]), v  # Linux takes the +cpu wheel
    assert v["cuda"] and all("+cu" in x for x in v["cuda"]), v
    releases = {x.split("+")[0] for x in v["cpu"] | v["cuda"]}
    assert len(releases) == 1, v


def test_the_cuda_group_is_the_one_the_image_builds() -> None:
    py = tomllib.loads((ROOT / "pyproject.toml").read_text())
    assert set(py["dependency-groups"]) >= {"cpu", "cuda"}
    assert py["tool"]["uv"]["conflicts"] == [[{"group": "cpu"}, {"group": "cuda"}]]
    dockerfile = (ROOT / "Dockerfile").read_text()
    assert "--group ${TORCH}" in dockerfile
