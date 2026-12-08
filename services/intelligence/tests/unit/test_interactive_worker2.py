"""Interactive consultations, the worker's part 2 (design 2026-12-01 §7.3, §7.4, §7.7,
§7.8, §8): the answer profile's thread-v1 and clarify-v1 reach the prompt, the served
model's tokenizer counts the block, grounding stays this turn's (T27), and the
changed_from_earlier marker never changes the decision (T28). No model loads; every text
is synthetic."""

from __future__ import annotations

from types import SimpleNamespace
from typing import Any

import httpx

from intelligence.agents import answer_profile
from intelligence.agents.answer_profile import CLARIFY_V1, THREAD_V1, AnswerProfile
from intelligence.agents.hga_nli import NLILabel, NLIResult
from intelligence.boundary import models as models_mod
from intelligence.boundary import thread as th
from intelligence.boundary.models import Generation, OrchestratorModelClient, _verify_with
from intelligence.tools.llama_client import LlamaSidecar, LocalLLMSettings
from tests.unit.test_escalation_guard_wiring import RECITAL, build  # noqa: F401 - fixture
from tests.unit.test_nli_citation_tags import MALARIA, URTI, _shared

QUESTION = "Synthetic question: how is malaria confirmed?"


# ---------------------------------------------------------------- the profile gates


def test_no_current_profile_declares_thread_v1_or_clarify_v1() -> None:
    for pid in answer_profile.PROFILE_IDS:
        p = answer_profile.by_id(pid)
        assert p is not None and p.thread is None and p.clarify is None, pid


class _CCA:
    def __init__(self) -> None:
        self.calls: list[tuple[str, dict[str, Any]]] = []
        self.generator = SimpleNamespace(count_tokens=lambda text: 7)

    def generate_with_rag(self, question: str, **kw: Any) -> dict[str, Any]:
        self.calls.append((question, kw))
        return {
            "response": "Synthetic answer [KB#0001].",
            "citations": ["0001"],
            "retrieved_chunks": [],
        }


def _client(profile: AnswerProfile | None) -> tuple[OrchestratorModelClient, _CCA]:
    cca = _CCA()

    def built(chunks: Any, profile: Any = None) -> Any:
        return SimpleNamespace(rag_cca=cca)

    masker = SimpleNamespace(mask=lambda t: (t, []))
    return (
        OrchestratorModelClient(
            built, masker=masker, profile=None if profile is None else (lambda: profile)
        ),
        cca,
    )


PROMPT = th.ThreadPrompt(
    "Details added: Weight (kg): 12 kg",
    (th.ThreadEntry(0, "Root question?", ("A checked claim.",)),),
    "This turn's question?",
)


def test_a_thread_v1_clarify_v1_model_gets_the_block_and_the_instruction() -> None:
    client, cca = _client(AnswerProfile("synthetic", thread=THREAD_V1, clarify=CLARIFY_V1))
    g = client.generate(
        "Flattened question", {}, None, [], thread=PROMPT, clarify_codes=("weight_kg",)
    )
    ((asked, kw),) = cca.calls
    assert asked == "This turn's question?"
    assert kw["thread_block"].startswith(th.THREAD_HEADER)
    assert "A0 (checked statements): 1. A checked claim." in kw["thread_block"]
    assert "NEED INFO: <code>" in kw["system_extra"] and "weight_kg" in kw["system_extra"]
    assert g.clarify_v1 is True and g.thread_turns_dropped == 0


def test_a_model_without_them_is_asked_flattened_and_never_told_it_may_ask() -> None:
    for profile in (None, answer_profile.DEFAULT, answer_profile.GEMMA4_E4B_CCA_V1):
        client, cca = _client(profile)
        g = client.generate(
            "Flattened question", {}, None, [], thread=PROMPT, clarify_codes=("weight_kg",)
        )
        ((asked, kw),) = cca.calls
        assert asked == "Flattened question"
        assert "thread_block" not in kw and "system_extra" not in kw
        assert g.clarify_v1 is False and g.thread_turns_dropped is None


def test_the_sidecar_counts_tokens_with_tokenize() -> None:
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/tokenize"
        return httpx.Response(200, json={"tokens": [1, 2, 3]})

    s = LlamaSidecar(
        LocalLLMSettings(), client=httpx.Client(transport=httpx.MockTransport(handler))
    )
    assert s.tokenize("synthetic") == 3

    def down(request: httpx.Request) -> httpx.Response:
        return httpx.Response(500)

    s = LlamaSidecar(LocalLLMSettings(), client=httpx.Client(transport=httpx.MockTransport(down)))
    assert s.tokenize("synthetic") is None  # the caller counts 3 characters a token


# ---------------------------------------------------------------- grounding stays this turn's (T27)


def test_support_from_an_earlier_turns_chunk_cannot_pass(build: Any) -> None:  # noqa: F811
    """T27: the answer cites KB#0002, retrieved at an earlier turn and not at this one:
    the citation is redacted and the answer can't PASS."""
    chunks = [_shared("KB#0002", MALARIA), _shared("KB#0005", URTI)]
    orch = build(chunks, profile=answer_profile.DEFAULT)
    gen = Generation(
        question=QUESTION,
        response=RECITAL,
        available=True,
        retrieved_chunk_ids=("KB#0005",),  # this turn's retrieval
        chunk_texts=models_mod._chunk_texts(chunks),
        earlier_claims=("Malaria is confirmed by microscopy or RDT.",),
    )
    v = _verify_with(orch, gen)
    assert v.decision != "PASS"
    assert all(c["action"] != "PASS" for c in v.citation_checks if c["chunk_id"] == "KB#0002")


# ---------------------------------------------------------------- changed_from_earlier (T28)


class _NLI:
    _loaded = True

    def __init__(self) -> None:
        self.pairs: list[tuple[str, str]] = []

    def verify_pairs(self, pairs: list[tuple[str, str]]) -> list[NLIResult]:
        self.pairs.extend(pairs)
        return [
            NLIResult(
                p[:100],
                h[:100],
                NLILabel.CONTRADICTION if "not" in p and "twice" in h else NLILabel.NEUTRAL,
                0.9,
            )
            for p, h in pairs
        ]


def _check(i: int, text: str) -> dict[str, Any]:
    return {
        "chunk_id": "KB#0001",
        "claim_index": i,
        "claim_text": text,
        "nli_label": "ENTAILMENT",
        "nli_confidence": 0.95,
        "action": "PASS",
        "reason": "entailed",
    }


class _HGA:
    def __init__(self) -> None:
        self.nli_verifier = _NLI()

    def verify(self, **kw: Any) -> dict[str, Any]:
        return {
            "trust_score": 0.9,
            "decision": "pass",
            "support_gate": "passed",
            "nli_score": 0.95,
            "flags": [],
            "citations": [
                _check(0, "Give amoxicillin twice daily [KB#0001]."),
                _check(1, "Review the child in two days [KB#0001]."),
            ],
        }


def _orch() -> Any:
    t = SimpleNamespace(
        trust_pass=0.55, trust_escalate=0.3, critical_flag_penalty=0.2, warning_flag_penalty=0.05
    )
    return SimpleNamespace(
        hga=_HGA(),
        classifier=SimpleNamespace(classify=lambda q: "general"),
        threshold_manager=SimpleNamespace(get_thresholds=lambda c: t),
    )


def _gen(earlier: tuple[str, ...]) -> Generation:
    return Generation(
        question=QUESTION,
        response="Give amoxicillin twice daily [KB#0001]. Review the child in two days [KB#0001].",
        available=True,
        retrieved_chunk_ids=("KB#0001",),
        earlier_claims=earlier,
    )


def test_changed_from_earlier_marks_and_never_changes_the_decision() -> None:
    """T28: a claim contradicting an earlier checked claim is marked; the decision, the
    score and the checks are the same with the marker on and off."""
    off = _verify_with(_orch(), _gen(()))
    on_orch = _orch()
    on = _verify_with(on_orch, _gen(("Amoxicillin is not given twice daily [KB#0009].",)))
    assert on.changed_from_earlier == (0,)
    assert ("changed_from_earlier", "warning") in on.flags
    assert off.changed_from_earlier == () and ("changed_from_earlier", "warning") not in off.flags
    assert (on.decision, on.trust_score, on.citation_checks, on.guard_reasons) == (
        off.decision,
        off.trust_score,
        off.citation_checks,
        off.guard_reasons,
    )
    # The tags never reach the NLI model.
    assert all("[KB#" not in p and "[KB#" not in h for p, h in on_orch.hga.nli_verifier.pairs)


def test_no_marker_without_a_loaded_model_or_on_failure() -> None:
    orch = _orch()
    orch.hga.nli_verifier._loaded = False
    assert (
        _verify_with(orch, _gen(("Amoxicillin is not given twice daily.",))).changed_from_earlier
        == ()
    )

    def boom(pairs: Any) -> Any:
        raise RuntimeError("synthetic")

    orch = _orch()
    orch.hga.nli_verifier.verify_pairs = boom
    v = _verify_with(orch, _gen(("Amoxicillin is not given twice daily.",)))
    assert v.changed_from_earlier == () and v.decision == "PASS"
