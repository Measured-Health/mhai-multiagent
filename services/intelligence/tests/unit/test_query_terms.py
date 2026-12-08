"""knowledge_base.query_terms: the retrieval query of a question and its form (doctors'
evaluation, 3 Dec 2026). Synthetic text only."""

from __future__ import annotations

from typing import Any

import pytest

from intelligence.knowledge_base.query_terms import (
    MAX_QUERY_CHARS,
    malaria_confirmed,
    retrieval_query,
)


def test_the_question_comes_first_and_is_kept_whole() -> None:
    q = "Adult 28, fever 3 days, RDT positive, first-line treatment?"
    assert retrieval_query(q, {}).startswith(q)


def test_a_positive_rdt_asking_for_treatment_adds_the_malaria_treatment_words() -> None:
    got = retrieval_query("Adult 28, fever 3 days, RDT positive, first-line treatment?", {})
    assert "malaria rapid diagnostic test" in got
    assert "treatment of uncomplicated malaria" in got
    assert "artemisinin-based combination therapy" in got


def test_severe_malaria_asks_for_the_severe_malaria_section() -> None:
    got = retrieval_query("What is the recommended treatment for severe malaria in adults?", {})
    assert "treatment of severe malaria" in got
    assert "uncomplicated" not in got


def test_acts_are_spelt_out() -> None:
    got = retrieval_query("which ACTs are recommended?", {"age": 28})
    assert "artemisinin-based combination therapy" in got


def test_a_question_that_confirms_nothing_gets_no_treatment_words() -> None:
    got = retrieval_query("Should malaria be confirmed with a test before treatment?", {})
    assert "treatment of uncomplicated malaria" not in got
    assert "treatment of severe malaria" not in got


@pytest.mark.parametrize(
    "patient",
    [{"malaria_test": "positive"}, {"symptoms": ["fever", "mRDT positive"]}],
)
def test_the_form_confirms_malaria_too(patient: dict[str, Any]) -> None:
    got = retrieval_query("What should I give?", patient)
    assert "treatment of uncomplicated malaria" in got


def test_the_form_symptoms_and_history_join_the_query() -> None:
    patient = {
        "age": 33,
        "sex": "female",
        "symptoms": ["fever", "headache", "right lower abdominal pain"],
        "medical_history": "no previous surgery",
    }
    got = retrieval_query("What should I do?", patient)
    for words in ("fever", "headache", "right lower abdominal pain", "no previous surgery"):
        assert words in got


def test_pidgin_and_typos_get_the_guideline_words() -> None:
    assert "malaria" in retrieval_query("wat is the treatmnt for uncomplicatd malria in adult", {})
    assert "treatment" in retrieval_query("wat is the treatmnt for malria", {})
    belle = retrieval_query("Her belle dey pain am for right side", {})
    assert "abdominal" in belle and "pregnant" not in belle
    assert "pregnant" in retrieval_query("Belle woman wey get malaria", {})
    assert "child" in retrieval_query("Pikin get fever", {})


def test_odd_patient_data_is_skipped_never_raised() -> None:
    odd: dict[str, Any] = {
        "symptoms": [None, 3, {"x": 1}, " "],
        "medical_history": 7,
        "malaria_test": ["positive"],
        "pregnancy_status": None,
    }
    assert retrieval_query("Synthetic question?", odd) == "Synthetic question?"
    assert retrieval_query("Synthetic question?", None) == "Synthetic question?"


def test_the_query_is_bounded_and_the_question_survives_a_long_form() -> None:
    q = "Adult with fever, RDT positive: treatment?"
    patient = {"symptoms": ["x" * 500] * 100, "medical_history": "y" * 5000}
    got = retrieval_query(q, patient)
    assert len(got) <= MAX_QUERY_CHARS and got.startswith(q)


@pytest.mark.parametrize(
    "text,want",
    [
        ("rdt positive", True),
        ("rdt was +ve", True),
        ("positive malaria rdt", True),
        ("he has malaria", True),
        ("malaria parasites seen on smear", True),
        ("rdt negative", False),
        ("is it malaria?", False),
    ],
)
def test_malaria_confirmed(text: str, want: bool) -> None:
    assert malaria_confirmed(text) is want


class _CCA:
    def __init__(self) -> None:
        self.kwargs: dict[str, Any] = {}

    def generate_with_rag(self, question: str, **kwargs: Any) -> dict[str, Any]:
        self.kwargs = kwargs
        return {"response": "INSUFFICIENT EVIDENCE", "citations": [], "retrieved_chunks": []}


class _Orch:
    def __init__(self) -> None:
        self.rag_cca = _CCA()


class _Masker:
    def mask(self, text: str) -> tuple[str, list[Any]]:
        return text, []


def _client(orch: _Orch) -> Any:
    from intelligence.boundary.models import OrchestratorModelClient

    return OrchestratorModelClient(lambda chunks: orch, masker=_Masker())


def test_a_question_ranks_by_its_form_and_expansions() -> None:
    orch = _Orch()
    patient = {"age": 28, "sex": "male", "symptoms": ["fever"], "malaria_test": "positive"}
    _client(orch).generate("First-line treatment?", patient, None, [])
    got = orch.rag_cca.kwargs["retrieval_query"]
    assert got.startswith("First-line treatment? fever malaria test positive")
    assert "treatment of uncomplicated malaria" in got


def test_a_turns_own_retrieval_query_is_kept() -> None:
    orch = _Orch()
    _client(orch).generate("Q?", {"symptoms": ["fever"]}, None, [], retrieval_query="turn query")
    assert orch.rag_cca.kwargs["retrieval_query"] == "turn query"
