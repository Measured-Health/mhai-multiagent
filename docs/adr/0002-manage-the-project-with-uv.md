# 0002. Manage the project with uv, CPU PyTorch by default

- **Status:** Accepted
- **Date:** 2026-10-07

## Context

Dependencies lived in `pyproject.toml` and two requirements files, with
nothing locked. A plain install of `torch` on Linux pulls the CUDA build
(about 3 GB of `nvidia-*` wheels), even on CPU-only machines and in CI.

## Decision

Use uv with a committed `uv.lock`. Dev tools are in the `dev` dependency
group. PyTorch comes from the PyTorch CPU index through a default `cpu`
group. CUDA machines opt in with `--no-group cpu --group cuda`. CI, the
Makefile and the Dockerfile all install with `uv sync --locked`.

## Consequences

Reproducible installs, and fast CPU installs everywhere by default. GPU
deployments must pass the group flags; the Dockerfile and compose GPU
override do this through `TORCH=cuda`. Contributors need uv installed.

Update (1 Dec 2026): the CUDA group was `cu128`; it is now `cuda`, from the
CUDA 12.6 index, so the CUDA build runs the same torch release as the CPU
one (the cu128 index stopped at an older torch). The pilot pipeline has a
CUDA image (deploy/README.md, "Pipeline on the GPU").

## Alternatives considered

pip-tools or Poetry: slower and no first-class per-group index pinning.
Leaving PyTorch's source unpinned: wastes gigabytes per install.
