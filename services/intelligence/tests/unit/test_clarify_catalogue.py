"""The clarification catalogue as the worker reads it (guardrails/clarify.py; interactive
consultations design 2026-12-01 §7.6). Every value here is synthetic."""

from __future__ import annotations

import argparse
import asyncio
from pathlib import Path
from typing import Any

import pytest

from intelligence.guardrails import clarify
from intelligence.guardrails import escalation_guard as eg

REPO = Path(__file__).resolve().parents[4]
CORE_COPY = REPO / "services" / "core" / "internal" / "clarify" / "catalogue.yaml"
RULES = eg.default()
MISSING = [m.id for m in RULES.missing]


def _packaged() -> str:
    return clarify.CATALOGUE_PATH.read_text()


def test_the_packaged_catalogue_loads_against_the_guard_rules() -> None:
    c = clarify.default()
    assert clarify.CODE.fullmatch(c.entries[0].code)
    assert [e.code for e in c.entries] == [
        "weight_kg",
        "age",
        "pregnancy_status",
        "danger_signs_child",
        "vital_signs",
        "key_findings",
    ]
    # Every asked_for names one of the guard's missing_information rules.
    for e in c.entries:
        assert set(e.asked_for) <= set(MISSING), e.code


def test_core_embeds_the_same_bytes() -> None:
    # One source, two readers (core's Go test compares them too).
    assert CORE_COPY.read_bytes() == clarify.CATALOGUE_PATH.read_bytes()


def test_the_two_new_guard_rules_are_asked_for() -> None:
    c = clarify.default()
    mapped = c.codes_for(
        [
            "drug-in-pregnancy-capable-without-status",
            "child-under-5-without-danger-signs",
            "paediatric-dose-without-weight",
            "disposition",
            "hypertension-treatment-without-bp",
            "child-cough-without-breathing-rate",
            "diabetes-control-without-glucose",
            "pregnancy-treatment-without-gestational-age",
            "no-such-rule",
        ]
    )
    assert mapped == {
        "drug-in-pregnancy-capable-without-status": ("pregnancy_status",),
        "child-under-5-without-danger-signs": ("danger_signs_child",),
        "paediatric-dose-without-weight": ("weight_kg",),
        "disposition": ("vital_signs",),
        "hypertension-treatment-without-bp": ("vital_signs",),
        "child-cough-without-breathing-rate": ("vital_signs",),
        "diabetes-control-without-glucose": ("key_findings",),
        "pregnancy-treatment-without-gestational-age": ("pregnancy_status",),
        "no-such-rule": (),
    }


@pytest.mark.parametrize(
    ("edit", "code"),
    [
        (
            lambda s: s.replace("schema: mhai.clarification_catalogue/1", "schema: other/1"),
            "schema",
        ),
        (lambda s: s.replace('version: "1.1.0"', 'version: "one"'), "version"),
        (lambda s: s.replace("code: weight_kg", "code: Weight"), "code"),
        (lambda s: s.replace("code: age", "code: weight_kg"), "code"),
        (
            lambda s: s.replace(
                "asked_for: [paediatric-dose-without-weight]", "asked_for: [no-such-rule]"
            ),
            "asked_for_unknown_rule",
        ),
        (lambda s: s.replace("    fills: [weight_kg]\n", "    fills: []\n"), "fills"),
        (lambda s: s.replace("type: checklist", "type: free_text"), "input"),
        (lambda s: s + "\nextra: 1\n", "top"),
        (lambda s: "[unclosed", "yaml"),
    ],
)
def test_a_bad_catalogue_is_refused_with_a_code(tmp_path: Path, edit: Any, code: str) -> None:
    p = tmp_path / "catalogue.yaml"
    p.write_text(edit(_packaged()))
    with pytest.raises(clarify.CatalogueError) as e:
        clarify.load(p, MISSING)
    assert str(e.value) == code


def test_an_unreadable_catalogue_is_refused(tmp_path: Path) -> None:
    with pytest.raises(clarify.CatalogueError, match="unreadable"):
        clarify.load(tmp_path / "missing.yaml", MISSING)
    link = tmp_path / "link.yaml"
    link.symlink_to(clarify.CATALOGUE_PATH)
    with pytest.raises(clarify.CatalogueError, match="unreadable"):
        clarify.load(link, MISSING)


def test_the_error_never_carries_file_content(tmp_path: Path) -> None:
    p = tmp_path / "catalogue.yaml"
    p.write_text("schema: secret-synthetic-value\n")
    with pytest.raises(clarify.CatalogueError) as e:
        clarify.load(p, MISSING)
    assert "secret" not in str(e.value)


def test_stored_answers_are_read_by_the_catalogue_only() -> None:
    c = clarify.default()
    stored = {
        "weight_kg": 12.5,
        "pregnancy_status": "pregnant",
        "gestation_weeks": 20,
        "danger_signs": ["none"],
        "systolic_bp": 120,
        "malaria_test": "positive",
        "unavailable": ["age", "not_a_code"],
        # not the catalogue's: ignored
        "note": "free text",
        "glucose_mg_dl": 99999,
    }
    got = c.additions(stored)
    assert got == {
        "weight_kg": {"weight_kg": 12.5},
        "pregnancy_status": {"pregnancy_status": "pregnant", "gestation_weeks": 20.0},
        "danger_signs_child": {"danger_signs": ["none"]},
        "vital_signs": {"systolic_bp": 120.0},
        "key_findings": {"malaria_test": "positive"},
    }
    assert c.unavailable(stored) == ("age",)


@pytest.mark.parametrize(
    "stored",
    [
        {"weight_kg": 0.1},  # below the bound
        {"weight_kg": "12"},  # a string, not a number
        {"weight_kg": True},
        {"pregnancy_status": "maybe"},
        {"danger_signs": ["none", "convulsions"]},  # "None of these" with a sign
        {"danger_signs": ["convulsions", "convulsions"]},
        {"danger_signs": "convulsions"},
        {"spo2": 120},
    ],
)
def test_a_value_outside_the_catalogue_is_dropped(stored: dict[str, Any]) -> None:
    assert clarify.default().additions(stored) == {}


def test_answers_render_in_the_catalogues_wording() -> None:
    c = clarify.default()
    assert c.render("weight_kg", {"weight_kg": 12}) == "Weight (kg): 12 kg"
    assert c.render("pregnancy_status", {"pregnancy_status": "not_pregnant"}) == (
        "Pregnancy status: Not pregnant"
    )
    assert c.render(
        "pregnancy_status", {"pregnancy_status": "pregnant", "gestation_weeks": 20}
    ) == ("Pregnancy status: Pregnant, 20 weeks")
    assert c.render("danger_signs_child", {"danger_signs": ["none"]}) == (
        "General danger signs: None of these"
    )
    assert c.render("age", {"age_hours": 72}) == "Age: 3 days"
    assert c.render("vital_signs", {"spo2": 97, "temperature": 37.2}) == (
        "Vital signs: SpO2 97 %; Temperature 37.2 °C"
    )
    assert c.render("weight_kg", {"weight_kg": 9999}) is None
    assert c.render("no_such_code", {}) is None


def test_retrieval_terms_are_words_never_numbers() -> None:
    c = clarify.default()
    assert c.terms("weight_kg", {"weight_kg": 12}) == ["weight"]
    assert c.terms("pregnancy_status", {"pregnancy_status": "pregnant"}) == [
        "pregnancy status",
        "pregnant",
    ]
    for code, vals in c.additions({"systolic_bp": 120, "weight_kg": 12}).items():
        assert not any(ch.isdigit() for w in c.terms(code, vals) for ch in w)


def test_the_pipeline_worker_refuses_to_start_without_it(monkeypatch: pytest.MonkeyPatch) -> None:
    from intelligence.boundary import worker
    from intelligence.boundary.config import WorkerSettings

    def refused() -> Any:
        raise clarify.CatalogueError("schema")

    def never(*a: Any, **k: Any) -> Any:
        raise AssertionError("got past the catalogue")

    monkeypatch.setattr(clarify, "default", refused)
    monkeypatch.setattr(worker, "build_verifier", never)
    settings = WorkerSettings.from_env(
        {
            "APP_ENV": "development",
            "INTELLIGENCE_SERVICE": "pipeline",
            "NATS_URL": "nats://127.0.0.1:4222",
            "INTELLIGENCE_TRUSTED_KEYS_PATH": "/nonexistent/trusted.json",
        },
        service="pipeline",
    )
    with pytest.raises(clarify.CatalogueError):
        asyncio.run(worker.run_service(settings))


def test_the_cli_exits_2_on_a_refused_catalogue(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    from intelligence import cli
    from intelligence.boundary import worker
    from intelligence.boundary.config import WorkerSettings

    async def refused(settings: Any) -> None:
        raise clarify.CatalogueError("schema")

    monkeypatch.setattr(worker, "run_service", refused)
    monkeypatch.setattr(WorkerSettings, "from_env", classmethod(lambda cls, *a, **k: object()))
    assert cli._worker(argparse.Namespace(service="pipeline", log_level="WARNING")) == 2
    assert "clarification catalogue refused: schema" in capsys.readouterr().err
