"""boundary.models.rerank_factory: the shared cross-encoder for the steps-v1 evidence order."""

from __future__ import annotations

import sys
import types
from typing import Any

import pytest

from intelligence.agents import prompt_formats as pf
from intelligence.boundary import models as bm


class FakeCrossEncoder:
    made: list[tuple[str, str]] = []
    fail = False

    def __init__(self, name: str, device: str = "cpu") -> None:
        if FakeCrossEncoder.fail:
            raise OSError("no weights")
        FakeCrossEncoder.made.append((name, device))
        self.calls: list[dict[str, Any]] = []

    def predict(self, pairs: Any, **kwargs: Any) -> list[float]:
        self.calls.append(kwargs)
        return [float(len(p)) for _q, p in pairs]


@pytest.fixture
def fake_st(monkeypatch: pytest.MonkeyPatch) -> type[FakeCrossEncoder]:
    mod = types.ModuleType("sentence_transformers")
    mod.CrossEncoder = FakeCrossEncoder  # type: ignore[attr-defined]
    monkeypatch.setitem(sys.modules, "sentence_transformers", mod)
    FakeCrossEncoder.made = []
    FakeCrossEncoder.fail = False
    return FakeCrossEncoder


def test_the_model_loads_once_on_the_device_and_predicts_quietly(fake_st: Any) -> None:
    rerank = bm.rerank_factory("synthetic/cross-encoder", "cuda")
    a, b = rerank(), rerank()
    assert a is b and fake_st.made == [("synthetic/cross-encoder", "cuda")]
    assert a.predict([("q", "ab"), ("q", "abcd")]) == [2.0, 4.0]
    assert a._model.calls == [{"show_progress_bar": False}]


def test_a_load_that_fails_fails_again_on_the_next_job(fake_st: Any) -> None:
    rerank = bm.rerank_factory("synthetic/cross-encoder")
    fake_st.fail = True
    with pytest.raises(OSError):
        rerank()
    with pytest.raises(OSError):
        rerank()
    fake_st.fail = False
    assert rerank().predict([("q", "x")]) == [1.0]


def test_a_reply_that_is_not_text_is_returned_as_is() -> None:
    assert pf.drop_cut_off_line(None) is None  # type: ignore[arg-type]
