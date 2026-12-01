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
