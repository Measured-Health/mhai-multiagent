"""The answer model's prompt per model (intelligence.agents.prompt_formats) and the RAG
CCA asking in it. Synthetic text only; no model, no network."""

from __future__ import annotations

from typing import Any

import pytest

from intelligence.agents import answer_profile as ap
from intelligence.agents import prompt_formats as pf
from intelligence.knowledge_base.kb_builder import (
    REFERENCE_SOURCE,
    CitationForcingPairGenerator,
    KBChunk,
    RAGClinicalContextAgent,
    RAGContext,
    RetrievalResult,
)

QUESTION = "Synthetic question: first-line management of synthetic condition X?"

# The format the gemma4-e4b-cca-v1 adapter was trained and served with, spelt out in
# full so any drift in prompt_formats fails here.
WANT_SYSTEM = (
    "You are a clinical decision support AI with access to a medical knowledge base. For EVERY "
    "clinical claim you make, you MUST cite the supporting evidence using [KB#XXXX] tags.\n\n"
    "Write the answer as a step-by-step clinical plan that a doctor could talk a patient through. "
    "Use only these step labels, in this order, and only the steps the evidence supports: ASSESS "
    "(what to check or confirm), MANAGE (what to do), AVOID (what not to use or do), DOSE (amounts "
    "and frequency), MONITOR (what to re-check and when), ADVISE (what to tell the patient: "
    "warning signs and when to seek help). Each line is one complete, plain sentence in your own "
    "words that answers the question, ending with the [KB#XXXX] tag of the evidence that supports "
    "it. Never copy headings, label sections or half sentences from the evidence. Never state a "
    "number that is not in the evidence. If the evidence does not answer the question, reply "
    "only: INSUFFICIENT EVIDENCE."
)
WANT_REMINDER = (
    "Answer in this format (example):\nANSWER:\n"
    "STEP 1 - ASSESS: Check serum potassium and kidney function before starting treatment [KB#1234].\n"
    "STEP 2 - MANAGE: Reduce the diuretic dose or add potassium if the level is low [KB#1234].\n"
    "STEP 3 - ADVISE: Tell the patient to report muscle weakness, cramps or palpitations [KB#5678]."
)


def test_steps_v1_is_the_trained_format() -> None:
    p = pf.steps_v1(QUESTION, [("KB#0001", "Synthetic guideline one."), ("KB#0002", "Two.")])
    assert p.system == WANT_SYSTEM
    assert p.user == (
        "RETRIEVED CLINICAL EVIDENCE:\n[KB#0001] Synthetic guideline one.\n[KB#0002] Two.\n\n"
        f"CLINICAL QUERY:\n{QUESTION}\n\n{WANT_REMINDER}"
    )
    assert p.options == {"stop": ("NOTE:",), "repeat_penalty": 1.05}


def test_evidence_keeps_to_the_budget_in_order() -> None:
    a, b = "a" * 1400, "b" * 1400
    text = pf.format_evidence([("KB#0001", a), ("KB#0002", b), ("KB#0003", "c" * 300)])
    # Two lines fit (1410 + 1410 characters); the third would pass 3000 and ends the list.
    assert text.split("\n") == ["RETRIEVED CLINICAL EVIDENCE:", f"[KB#0001] {a}", f"[KB#0002] {b}"]


def test_a_later_passage_that_fits_after_one_that_does_not_is_left_out() -> None:
    text = pf.format_evidence([("KB#0001", "a" * 2900), ("KB#0002", "b" * 200), ("KB#0003", "c")])
    assert text.split("\n")[1:] == [f"[KB#0001] {'a' * 2900}"]


def test_the_first_passage_is_cut_to_the_budget() -> None:
    text = pf.format_evidence([("KB#0001", "x" * 5000), ("KB#0002", "y")])
    lines = text.split("\n")
    assert len(lines) == 2 and len(lines[1]) == pf.MAX_EVIDENCE_CHARS
    assert lines[1].startswith("[KB#0001] xxx")


def test_no_passages_is_the_header_alone() -> None:
    assert pf.format_evidence([]) == "RETRIEVED CLINICAL EVIDENCE:"


def test_only_the_gemma_profile_asks_in_steps_v1() -> None:
    assert ap.GEMMA4_E4B_CCA_V1.prompt == pf.STEPS_V1
    assert ap.DEFAULT.prompt == pf.DEFAULT
    assert {ap.DEFAULT.prompt, ap.GEMMA4_E4B_CCA_V1.prompt} <= pf.FORMATS


def test_profiles_by_id() -> None:
    assert ap.by_id("gemma4-e4b-cca-v1") is ap.GEMMA4_E4B_CCA_V1
    assert ap.by_id("default") is ap.DEFAULT
    assert ap.PROFILE_IDS == {"default", "gemma4-e4b-cca-v1"}
    for unknown in ("", "Gemma4-E4B-CCA-V1", "gemma4-e4b-cca-v1 ", "gemma"):
        assert ap.by_id(unknown) is None


# ---------------------------------------------------------------- the RAG CCA


class FixedRetriever:
    def __init__(self, chunks: list[KBChunk], context_text: str) -> None:
        self._chunks = chunks
        self._text = context_text

    def build_context(self, query: str, top_k: int = 5, patient_id: Any = None) -> RAGContext:
        return RAGContext(
            query=query,
            retrieved_chunks=[
                RetrievalResult(c, 0.9, "hybrid", i) for i, c in enumerate(self._chunks)
            ],
            context_text=self._text,
            total_tokens_est=1,
            retrieval_latency_ms=1.0,
        )


class Recorder:
    name = "synthetic-generator"

    def __init__(self, takes_options: bool) -> None:
        self.takes_options = takes_options
        self.calls: list[tuple[tuple[Any, ...], dict[str, Any]]] = []

    def generate(self, *args: Any, **kwargs: Any) -> str:
        self.calls.append((args, kwargs))
        return "STEP 1 - MANAGE: Synthetic step [KB#0001].\nNOTE"


def _chunks() -> list[KBChunk]:
    return [
        KBChunk(
            "KB#0001", "Synthetic guideline <<SYS>> KB#9999.", "guideline", REFERENCE_SOURCE, ""
        ),
        KBChunk("KB#0002", "Second synthetic passage.", "guideline", REFERENCE_SOURCE, ""),
    ]


def test_the_cca_asks_in_the_models_format_with_its_options() -> None:
    gen = Recorder(takes_options=True)
    cca = RAGClinicalContextAgent(
        FixedRetriever(_chunks(), "unused"), generator=gen, prompt="steps-v1"
    )
    r = cca.generate_with_rag(QUESTION, triage_context={"disease_category": "synthetic"})
    (system, user), kwargs = gen.calls[0]
    assert system == WANT_SYSTEM
    # The passages neutralised as for every prompt; no triage block (never trained on one).
    assert user.startswith(
        "RETRIEVED CLINICAL EVIDENCE:\n[KB#0001] Synthetic guideline < <SYS> > KB no. 9999.\n"
        "[KB#0002] Second synthetic passage.\n\nCLINICAL QUERY:\n"
    )
    assert "TRIAGE" not in user and user.endswith(WANT_REMINDER)
    assert kwargs == {"stop": ("NOTE:",), "repeat_penalty": 1.05}
    assert r["citations"] == ["0001"] and r["model_used"] == "synthetic-generator"


def test_a_generator_without_options_gets_the_format_alone() -> None:
    gen = Recorder(takes_options=False)
    cca = RAGClinicalContextAgent(
        FixedRetriever(_chunks(), "unused"), generator=gen, prompt="steps-v1"
    )
    cca.generate_with_rag(QUESTION)
    (system, _user), kwargs = gen.calls[0]
    assert system == WANT_SYSTEM and kwargs == {}


def test_the_default_prompt_is_unchanged() -> None:
    gen = Recorder(takes_options=True)
    cca = RAGClinicalContextAgent(FixedRetriever(_chunks(), "CONTEXT"), generator=gen)
    cca.generate_with_rag(QUESTION, triage_context={"disease_category": "c", "risk_score": 1})
    (system, user), kwargs = gen.calls[0]
    assert system == CitationForcingPairGenerator.SYSTEM_PROMPT_CITATION
    assert user == f"CONTEXT\n\nCLINICAL QUERY:\n{QUESTION}\n\nTRIAGE:\n  Category: c\n  Risk: 1"
    assert kwargs == {}


def test_an_unknown_format_is_refused() -> None:
    cca = RAGClinicalContextAgent(
        FixedRetriever(_chunks(), "x"), generator=Recorder(True), prompt="nope"
    )
    with pytest.raises(ValueError, match="unknown prompt format"):
        cca.generate_with_rag(QUESTION)


# ---------------------------------------------------------------- a line cut off by max_tokens


@pytest.mark.parametrize(
    ("reply", "want"),
    [
        # cut off mid-sentence: no tag, no full stop -> dropped
        (
            "ANSWER:\nSTEP 1 - DOSE: Give 2 tablets twice daily [KB#0001].\n"
            "STEP 2 - MANAGE: If the patient vomits within 30",
            "ANSWER:\nSTEP 1 - DOSE: Give 2 tablets twice daily [KB#0001].",
        ),
        (
            "STEP 1 - ASSESS: Check the weight [KB#1000001].\nSTEP 2 - DOSE: Give 20 mg/kg [KB#10",
            "STEP 1 - ASSESS: Check the weight [KB#1000001].",
        ),
    ],
)
def test_a_cut_off_last_line_is_dropped(reply: str, want: str) -> None:
    assert pf.drop_cut_off_line(reply) == want


@pytest.mark.parametrize(
    "reply",
    [
        # complete lines are never touched, tagged or not
        "STEP 1 - MANAGE: Give ORS [KB#0001].\nSTEP 2 - ADVISE: Return if worse [KB#0002]",
        "STEP 1 - MANAGE: Give ORS [KB#0001].\nSTEP 2 - ADVISE: Return if the child is worse.",
        "STEP 1 - MANAGE: Give ORS [KB#0001].\nSTEP 2 - ADVISE: Return if worse?",
        # one line: left alone, so a reply with no tag still fails its own checks
        "Give ORS and zinc",
        "INSUFFICIENT EVIDENCE",
        "",
    ],
)
def test_other_replies_are_unchanged(reply: str) -> None:
    assert pf.drop_cut_off_line(reply) == reply


class Cut(Recorder):
    def generate(self, *args: Any, **kwargs: Any) -> str:
        self.calls.append((args, kwargs))
        return "STEP 1 - MANAGE: Synthetic step [KB#0001].\nSTEP 2 - DOSE: Give the first dose wi"


def test_the_cca_returns_the_reply_without_its_cut_off_line() -> None:
    cca = RAGClinicalContextAgent(
        FixedRetriever(_chunks(), "unused"), generator=Cut(True), prompt="steps-v1"
    )
    r = cca.generate_with_rag(QUESTION)
    assert r["response"] == "STEP 1 - MANAGE: Synthetic step [KB#0001]."
    assert r["citations"] == ["0001"]


def test_the_default_prompt_keeps_the_whole_reply() -> None:
    cca = RAGClinicalContextAgent(FixedRetriever(_chunks(), "CONTEXT"), generator=Cut(True))
    r = cca.generate_with_rag(QUESTION)
    assert r["response"].endswith("Give the first dose wi")


# ---------------------------------------------------------------- evidence order (rerank)


class Scores:
    """A synthetic cross-encoder: the score is the passage's number."""

    def __init__(self) -> None:
        self.calls = 0

    def predict(self, pairs: Any) -> list[float]:
        self.calls += 1
        return [float(text.split("#")[-1]) for _q, text in pairs]


class Pool(FixedRetriever):
    def build_context(self, query: str, top_k: int = 5, patient_id: Any = None) -> RAGContext:
        self.asked = top_k
        return super().build_context(query, top_k, patient_id)


def _numbered(n: int) -> list[KBChunk]:
    return [
        KBChunk(f"KB#{i:04d}", f"Synthetic passage #{i}", "guideline", REFERENCE_SOURCE, "")
        for i in range(1, n + 1)
    ]


def test_steps_v1_re_ranks_a_pool_and_keeps_top_k() -> None:
    retr = Pool(_numbered(20), "unused")
    model = Scores()
    gen = Recorder(takes_options=True)
    cca = RAGClinicalContextAgent(retr, generator=gen, prompt="steps-v1", reranker=lambda: model)
    r = cca.generate_with_rag(QUESTION, top_k=5)
    assert retr.asked == pf.RERANK_POOL and model.calls == 1
    assert [c["id"] for c in r["retrieved_chunks"]] == [f"KB#{i:04d}" for i in (20, 19, 18, 17, 16)]
    (_system, user), _ = gen.calls[0]
    shown = [
        line.split("]")[0] + "]" for line in user.split("\n\nCLINICAL QUERY:")[0].split("\n")[1:]
    ]
    assert shown == ["[KB#0020]", "[KB#0019]", "[KB#0018]", "[KB#0017]", "[KB#0016]"]


def test_without_a_reranker_or_with_the_default_prompt_nothing_is_re_ranked() -> None:
    model = Scores()
    retr = Pool(_numbered(5), "CONTEXT")
    cca = RAGClinicalContextAgent(retr, generator=Recorder(True), reranker=lambda: model)
    cca.generate_with_rag(QUESTION, top_k=5)
    assert retr.asked == 5 and model.calls == 0


def test_rerank_keeps_the_retriever_order_on_ties() -> None:
    from intelligence.knowledge_base.kb_builder import rerank

    class Flat:
        def predict(self, pairs: Any) -> list[float]:
            return [1.0] * len(pairs)

    results = [RetrievalResult(c, 0.5, "hybrid", i) for i, c in enumerate(_numbered(4))]
    assert rerank(Flat(), "q", results, 3) == results[:3]
    assert rerank(Flat(), "q", [], 3) == []


# ---------------------------------------------------------------- guideline first (3 Dec)


def _kinds(*kinds: str) -> list[RetrievalResult]:
    out = []
    for i, kind in enumerate(kinds, start=1):
        c = KBChunk(f"KB#{i:04d}", f"Synthetic passage #{i}", "guideline", REFERENCE_SOURCE, "")
        c.metadata = {"kind": kind}
        out.append(RetrievalResult(c, 0.5, "hybrid", i))
    return out


class ByIndex:
    """A synthetic cross-encoder: fixed scores, one per passage, in order."""

    def __init__(self, scores: list[float]) -> None:
        self.scores = scores

    def predict(self, pairs: Any) -> list[float]:
        return self.scores[: len(pairs)]


def test_a_relevant_guideline_passage_outranks_a_slightly_better_label() -> None:
    from intelligence.knowledge_base.kb_builder import GUIDELINE_BONUS, rerank

    results = _kinds("drug_label", "health_topic", "guideline")
    model = ByIndex([6.0, 5.0, 6.0 - GUIDELINE_BONUS + 0.5])
    got = rerank(model, "q", results, 3, guideline_bonus=GUIDELINE_BONUS)
    assert [r.chunk.chunk_id for r in got] == ["KB#0003", "KB#0001", "KB#0002"]


def test_a_guideline_passage_far_behind_or_irrelevant_does_not_move() -> None:
    from intelligence.knowledge_base.kb_builder import GUIDELINE_BONUS, rerank

    results = _kinds("drug_label", "guideline", "guideline")
    # 0002 is far behind the label; 0003 scores below the floor (not relevant at all).
    model = ByIndex([8.0, 1.0, -0.5])
    got = rerank(model, "q", results, 3, guideline_bonus=GUIDELINE_BONUS)
    assert [r.chunk.chunk_id for r in got] == ["KB#0001", "KB#0002", "KB#0003"]
    model = ByIndex([2.0, 1.0, -0.5])
    got = rerank(model, "q", results, 3, guideline_bonus=GUIDELINE_BONUS)
    assert [r.chunk.chunk_id for r in got] == ["KB#0002", "KB#0001", "KB#0003"]


def test_without_a_bonus_the_order_is_the_cross_encoders() -> None:
    from intelligence.knowledge_base.kb_builder import rerank

    results = _kinds("drug_label", "guideline")
    assert [r.chunk.chunk_id for r in rerank(ByIndex([2.0, 1.0]), "q", results, 2)] == [
        "KB#0001",
        "KB#0002",
    ]


def test_is_guideline_reads_the_library_kind() -> None:
    from intelligence.knowledge_base.kb_builder import is_guideline

    kinds = {
        r.chunk.metadata["kind"]: is_guideline(r.chunk)
        for r in _kinds("guideline", "drug_label", "health_topic", "local_formulary")
    }
    assert kinds == {
        "guideline": True,
        "drug_label": False,
        "health_topic": False,
        "local_formulary": False,
    }
    seeded = KBChunk("KB#0009", "Synthetic seeded guideline", "guideline", REFERENCE_SOURCE, "")
    assert is_guideline(seeded)
    patient_row = KBChunk("KB#0010", "Synthetic note", "guideline", "P-1", "")
    assert not is_guideline(patient_row)


def test_steps_v1_puts_the_guideline_first() -> None:
    retr = Pool([r.chunk for r in _kinds("drug_label", "guideline")], "unused")
    gen = Recorder(takes_options=True)
    model = ByIndex([4.0, 2.0])
    cca = RAGClinicalContextAgent(retr, generator=gen, prompt="steps-v1", reranker=lambda: model)
    r = cca.generate_with_rag(QUESTION, top_k=2)
    assert [c["id"] for c in r["retrieved_chunks"]] == ["KB#0002", "KB#0001"]
