"""intelligence.tools.nli_bench without models: the synthetic cases, the comparison, and
the --synthetic guard."""

from __future__ import annotations

import pytest

from intelligence.tools import nli_bench


def test_cases_are_fixed_and_synthetic() -> None:
    cases = nli_bench.responses()
    assert cases == nli_bench.responses()  # the same every run
    assert len(cases) == 4 * len(nli_bench.CHUNKS)
    kinds = {name.split(":")[1] for name, _ in cases}
    assert kinds == {"verbatim", "wrong_dose", "wrong_source", "mixed"}
    for _, text in cases:
        assert "[KB#" in text
    assert all(t.startswith("Synthetic guideline") for t in nli_bench.CHUNKS.values())
    verbatim = dict(cases)["KB#0003:wrong_dose"]
    assert "5000 mg" in verbatim  # the dose times ten


def _run(device: str, decision: str, prob: float, top: list[list[int]]) -> dict:
    return {
        "device": device,
        "hga_s_per_run_median": 10.0 if device == "cpu" else 0.5,
        "rows": {
            "a": {"decision": decision, "support_gate": "passed", "trust": 0.7, "citations": []}
        },
        "_probs": [[0.1, 0.2, prob]],
        "_emb": [[0.5, 0.5]],
        "top3": top,
    }


def test_compare_reports_differences() -> None:
    same = nli_bench.compare(
        _run("cpu", "pass", 0.7, [[0]]), _run("cuda", "pass", 0.7000001, [[0]])
    )
    assert same["decisions_differ"] == [] and not same["retrieval_order_differs"]
    assert same["max_nli_prob_diff"] == pytest.approx(1e-7, rel=0.1)
    assert same["speedup_hga"] == 20.0
    differ = nli_bench.compare(
        _run("cpu", "pass", 0.7, [[0]]), _run("cuda", "regenerate", 0.6, [[1]])
    )
    assert differ["decisions_differ"] == ["a"] and differ["retrieval_order_differs"]


def test_refuses_without_synthetic() -> None:
    with pytest.raises(SystemExit) as e:
        nli_bench.main(["--devices", "cpu"])
    assert e.value.code == 2
    with pytest.raises(SystemExit) as e:
        nli_bench.main(["--synthetic", "--devices", "tpu"])
    assert e.value.code == 2


class _FakeNLI:
    """Entails a claim whose words are all in the premise; contradicts nothing."""

    def __init__(self, **kw: object) -> None:
        self.kw = kw

    def windows_for(self, passage: str) -> list[str]:
        from intelligence.agents.hga_nli import premise_windows

        return premise_windows(passage)

    def verify_pairs(self, pairs: list[tuple[str, str]]) -> list[object]:
        from intelligence.agents.hga_nli import NLILabel, NLIResult

        out = []
        for p, h in pairs:
            hit = set(h.lower().split()) <= set(p.lower().split())
            e = 0.9 if hit else 0.1
            out.append(
                NLIResult(
                    p[:100],
                    h[:100],
                    NLILabel.ENTAILMENT if hit else NLILabel.NEUTRAL,
                    e,
                    logits={"contradiction": 0.0, "entailment": e, "neutral": 1 - e},
                )
            )
        return out

    def verify(self, premise: str, hypothesis: str) -> object:
        return self.verify_pairs([(premise, hypothesis)])[0]


class _FakeDense:
    def __init__(self, name: str, device: str) -> None:
        self.device = device

    def encode(self, texts: list[str], **kw: object) -> object:
        import numpy as np

        rows = np.array([[len(t) % 7 + 1.0, len(t.split()) + 1.0] for t in texts])
        return rows / np.linalg.norm(rows, axis=1, keepdims=True)


def test_main_runs_both_devices_and_compares(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    import json
    import sys
    import types

    from intelligence.agents import hga_nli
    from intelligence.boundary import device as device_mod

    fake_st = types.ModuleType("sentence_transformers")
    fake_st.SentenceTransformer = _FakeDense  # type: ignore[attr-defined]
    monkeypatch.setitem(sys.modules, "sentence_transformers", fake_st)
    monkeypatch.setattr(hga_nli, "NLIEntailmentVerifier", _FakeNLI)
    prepared: list[object] = []
    monkeypatch.setattr(device_mod, "prepare", lambda s: prepared.append(s) or "cuda")
    monkeypatch.setattr(nli_bench, "_gpu_peak_mib", lambda device: 1 if device == "cuda" else None)
    assert nli_bench.main(["--synthetic", "--devices", "cpu,cuda", "--repeat", "1"]) == 0
    report = json.loads(capsys.readouterr().out)
    assert [r["device"] for r in report["runs"]] == ["cpu", "cuda"]
    assert report["comparison"]["decisions_differ"] == []
    assert prepared == [device_mod.DeviceSettings("cuda", 4096)]
    assert set(report["decisions"].values()) <= {"pass", "regenerate", "escalate"}
    # A verbatim answer passes and a dose times ten never does.
    assert report["decisions"]["KB#0003:verbatim"] == "pass"
    assert report["decisions"]["KB#0003:wrong_dose"] != "pass"


def test_main_stops_when_the_gpu_is_refused(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    from intelligence.boundary import device as device_mod

    def refuse(s: object) -> str:
        raise device_mod.DeviceError("synthetic: no GPU")

    monkeypatch.setattr(device_mod, "prepare", refuse)
    assert nli_bench.main(["--synthetic", "--devices", "cuda"]) == 2
    assert "no GPU" in capsys.readouterr().err
