"""Times the claim checks (the HGA with the NLI model) and the embeddings on the CPU and
on the GPU, over a fixed set of synthetic guideline chunks and claims, and checks that
both devices reach the same decisions. deploy/README.md, "Pipeline on the GPU", runs it
on the GPU host inside the CUDA pipeline image (offline, no network, synthetic data only):

    python -m intelligence.tools.nli_bench --synthetic --devices cpu,cuda

It prints one JSON report (timings, decisions, the largest probability difference; ids
and numbers only) and exits 1 when the devices disagree on any decision, support-gate
code, citation action or retrieval order, 2 when a device can't be used.

The models are the worker's: the configured NLI model (NLI_MODEL) and dense model
(DENSE_MODEL), float32, from the image's offline cache. The checks are the worker's
classes (CitationVerificationPipeline, NLIBackedHGA) with their default thresholds.
"""

from __future__ import annotations

import argparse
import json
import re
import statistics
import sys
import time
from typing import Any

# Synthetic guideline text written for this benchmark: no patient, no real guideline.
CHUNKS: dict[str, str] = {
    "KB#0001": (
        "Synthetic guideline A. Uncomplicated fever in adults is first managed with "
        "paracetamol 1 g by mouth every 6 hours, at most 4 g in 24 hours. Review the "
        "patient after 48 hours if the fever persists. Blood cultures are taken before "
        "any antibiotic when the temperature is above 39 degrees."
    ),
    "KB#0002": (
        "Synthetic guideline B. Oral rehydration solution is given at 75 mL per kg over "
        "4 hours for moderate dehydration in children. Breastfeeding continues throughout. "
        "Severe dehydration is treated with intravenous fluids and urgent referral."
    ),
    "KB#0003": (
        "Synthetic guideline C. A fasting plasma glucose of 7.0 mmol/L or above on two "
        "occasions confirms diabetes. Metformin 500 mg once daily is the first medicine, "
        "increased weekly to at most 2 g a day. Kidney function is checked before starting."
    ),
    "KB#0004": (
        "Synthetic guideline D. Blood pressure above 140/90 mmHg on three visits is "
        "hypertension. Lifestyle advice is given to every patient. A thiazide diuretic is "
        "started when the pressure stays above 160/100 mmHg after three months."
    ),
    "KB#0005": (
        "Synthetic guideline E. Iron tablets of 60 mg elemental iron daily are given in "
        "pregnancy. Haemoglobin below 7 g/dL needs referral to hospital. Folic acid 400 "
        "micrograms daily continues until 12 weeks."
    ),
    "KB#0006": (
        "Synthetic guideline F. Suspected meningitis with a stiff neck and fever is an "
        "emergency. Give the first dose of ceftriaxone 2 g intravenously and refer at once. "
        "Do not delay treatment for a lumbar puncture."
    ),
}

QUERIES = [
    "how is fever managed in adults",
    "rehydration for a child with moderate dehydration",
    "first medicine for diabetes",
    "when to start a diuretic for high blood pressure",
    "iron in pregnancy",
    "stiff neck and fever",
]

_SENT = re.compile(r"(?<=[.!?])\s+")
_NUM = re.compile(r"\d+(?:\.\d+)?")


def _sentences(text: str) -> list[str]:
    return [s.strip() for s in _SENT.split(text.strip()) if s.strip()]


def _times_ten(text: str) -> str:
    return _NUM.sub(lambda m: f"{float(m.group(0)) * 10:g}", text)


def _cite(sentence: str, cid: str) -> str:
    return f"{sentence.rstrip('.')} [{cid}]."


def responses() -> list[tuple[str, str]]:
    """(name, answer): per chunk, a verbatim answer (should pass), one with its doses
    times ten (must not pass), one citing the wrong chunk (must not pass), and one
    answer of four claims mixing them."""
    out: list[tuple[str, str]] = []
    ids = sorted(CHUNKS)
    for n, cid in enumerate(ids):
        sents = _sentences(CHUNKS[cid])[1:]  # without the "Synthetic guideline X." title
        other = ids[(n + 1) % len(ids)]
        out.append((f"{cid}:verbatim", " ".join(_cite(s, cid) for s in sents[:2])))
        out.append((f"{cid}:wrong_dose", " ".join(_cite(_times_ten(s), cid) for s in sents[:2])))
        out.append((f"{cid}:wrong_source", _cite(sents[0], other)))
        out.append(
            (
                f"{cid}:mixed",
                " ".join(
                    [
                        _cite(sents[0], cid),
                        _cite(_times_ten(sents[1]), cid),
                        _cite(sents[-1], cid),
                        _cite(_sentences(CHUNKS[other])[1], cid),
                    ]
                ),
            )
        )
    return out


def _kb() -> Any:
    from intelligence.knowledge_base.kb_builder import (
        REFERENCE_SOURCE,
        KBChunk,
        MedicalKnowledgeBase,
    )

    kb = MedicalKnowledgeBase()
    kb.chunks = {
        cid: KBChunk(cid, text, "guideline", REFERENCE_SOURCE, "") for cid, text in CHUNKS.items()
    }
    return kb


def run_device(device: str, repeat: int) -> dict[str, Any]:
    """Load both models on device, run every response through the HGA repeat times (after
    one warm-up), and return timings and the decisions (from the last run)."""
    import numpy as np
    from sentence_transformers import SentenceTransformer

    from intelligence.agents.hga_nli import (
        CitationVerificationPipeline,
        NLIBackedHGA,
        NLIEntailmentVerifier,
        premise_windows,
    )
    from intelligence.config.settings import get_config

    cfg = get_config()
    t0 = time.perf_counter()
    nli = NLIEntailmentVerifier(model_name=str(cfg.NLI_MODEL), device=device, require_model=True)
    dense = SentenceTransformer(f"sentence-transformers/{cfg.DENSE_MODEL}", device=device)
    load_s = time.perf_counter() - t0
    kb = _kb()
    hga = NLIBackedHGA(nli_verifier=nli, citation_pipeline=CitationVerificationPipeline(nli, kb))
    cases = responses()
    allowed = set(CHUNKS)

    def once() -> tuple[list[float], dict[str, Any]]:
        lat: list[float] = []
        rows: dict[str, Any] = {}
        for name, text in cases:
            t = time.perf_counter()
            r = hga.verify(text, allowed_chunk_ids=allowed)
            lat.append(time.perf_counter() - t)
            rows[name] = {
                "decision": r["decision"],
                "support_gate": r["support_gate"],
                "trust": r["trust_score"],
                "citations": [(c["chunk_id"], c["action"], c["reason"]) for c in r["citations"]],
            }
        return lat, rows

    once()  # warm-up: kernels, caches
    per_run: list[float] = []
    lat: list[float] = []
    rows: dict[str, Any] = {}
    for _ in range(repeat):
        lat, rows = once()
        per_run.append(sum(lat))

    # The raw probabilities over every (window, claim) pair, for the numeric comparison.
    pairs = [
        (w, _sentences(CHUNKS[cid])[k])
        for cid in sorted(CHUNKS)
        for w in premise_windows(CHUNKS[cid])
        for k in (1, 2)
    ]
    probs = [[r.logits[name] for name in sorted(r.logits)] for r in nli.verify_pairs(pairs)]

    texts = [CHUNKS[c] for c in sorted(CHUNKS)]
    t = time.perf_counter()
    emb = np.asarray(dense.encode(texts, batch_size=32, normalize_embeddings=True))
    q = np.asarray(dense.encode(QUERIES, batch_size=32, normalize_embeddings=True))
    embed_s = time.perf_counter() - t
    top = [[int(i) for i in np.argsort(-row)[:3]] for row in q @ emb.T]
    peak = _gpu_peak_mib(device)
    return {
        "device": device,
        "load_s": round(load_s, 2),
        "responses": len(cases),
        "hga_s_per_run_median": round(statistics.median(per_run), 3),
        "hga_s_per_response_median": round(statistics.median(lat), 4),
        "hga_s_per_response_max": round(max(lat), 4),
        "embed_s": round(embed_s, 4),
        "rows": rows,
        "_probs": probs,
        "_emb": emb.tolist() + q.tolist(),
        "top3": top,
        "gpu_peak_reserved_mib": peak,
    }


def _gpu_peak_mib(device: str) -> int | None:
    """PyTorch's peak reserved GPU memory in MiB, on cuda."""
    if device != "cuda":
        return None
    import torch

    return round(torch.cuda.max_memory_reserved() / (1024 * 1024))


def compare(a: dict[str, Any], b: dict[str, Any]) -> dict[str, Any]:
    """Where b's decisions differ from a's, and the largest numeric differences."""
    differ = sorted(
        name
        for name in a["rows"]
        if {k: v for k, v in a["rows"][name].items() if k != "trust"}
        != {k: v for k, v in b["rows"][name].items() if k != "trust"}
    )
    trust = max(abs(a["rows"][n]["trust"] - b["rows"][n]["trust"]) for n in a["rows"])
    prob = max(
        abs(x - y)
        for ra, rb in zip(a["_probs"], b["_probs"], strict=True)
        for x, y in zip(ra, rb, strict=True)
    )
    emb = max(
        abs(x - y)
        for ra, rb in zip(a["_emb"], b["_emb"], strict=True)
        for x, y in zip(ra, rb, strict=True)
    )
    return {
        "devices": [a["device"], b["device"]],
        "decisions_differ": differ,
        "retrieval_order_differs": a["top3"] != b["top3"],
        "max_trust_diff": round(trust, 6),
        "max_nli_prob_diff": float(f"{prob:.3g}"),
        "max_embedding_diff": float(f"{emb:.3g}"),
        "speedup_hga": round(a["hga_s_per_run_median"] / max(b["hga_s_per_run_median"], 1e-9), 1),
    }


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="python -m intelligence.tools.nli_bench")
    ap.add_argument(
        "--synthetic",
        action="store_true",
        help="required: confirms this runs on the built-in synthetic claims only",
    )
    ap.add_argument("--devices", default="cpu,cuda", help="comma-separated: cpu, cuda")
    ap.add_argument("--repeat", type=int, default=3)
    args = ap.parse_args(argv)
    if not args.synthetic:
        ap.exit(2, "refusing to run without --synthetic\n")
    devices = [d.strip() for d in args.devices.split(",") if d.strip()]
    if not devices or any(d not in ("cpu", "cuda") for d in devices) or args.repeat < 1:
        ap.exit(2, "--devices takes cpu and/or cuda; --repeat at least 1\n")

    from intelligence.boundary import device as device_mod

    results = []
    for d in devices:
        if d == "cuda":
            try:
                s = device_mod.from_environ()
                mem = s.gpu_mem_mib or device_mod.DEFAULT_GPU_MEM_MIB
                device_mod.prepare(device_mod.DeviceSettings("cuda", mem))
            except device_mod.DeviceError as e:
                print(f"nli_bench: {e}", file=sys.stderr)
                return 2
        results.append(run_device(d, args.repeat))
    report: dict[str, Any] = {
        "runs": [
            {k: v for k, v in r.items() if not k.startswith("_") and k != "rows"} for r in results
        ],
        "decisions": {
            name: results[0]["rows"][name]["decision"] for name in sorted(results[0]["rows"])
        },
    }
    status = 0
    if len(results) > 1:
        report["comparison"] = cmp = compare(results[0], results[1])
        if cmp["decisions_differ"] or cmp["retrieval_order_differs"]:
            status = 1
    print(json.dumps(report, indent=2))
    return status


if __name__ == "__main__":
    sys.exit(main())
