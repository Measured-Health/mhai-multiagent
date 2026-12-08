"""The model seam of the run_query job: ModelClient (spec §12, plan Task 11).

The job calls four things, each on a worker thread:

  mask(text) -> str                       PII masking (PIIMasker)
  generate(question, patient_context,     retrieval and generation, one
           patient_id, chunks)            call (departure 9)
           -> Generation
  verify(generation) -> Verification      NLI and HGA
  model_versions() -> dict[str, str]

OrchestratorModelClient wraps DynamicOrchestratorAgent and PIIMasker
without changing them: it builds an orchestrator per job over that job's
chunks (never mutating a shared agent) and runs its CCA and HGA with the
query's own thresholds, as process_query does. Failures escalate (ADR
0005): a missing or failing agent gives ESCALATE, degraded, with no score;
nothing here invents one.

StubModelClient returns fixed synthetic answers and can be told, per stage,
to fail (a ModelError with a code), raise (any exception) or block (until
an event is set). It is for tests and the CI smoke test: the settings
refuse INTELLIGENCE_MODEL_CLIENT=stub outside APP_ENV=development, and
build_model_client refuses it again.

Pinned models (plan Task 23): model_versions() is the legacy entries (cca,
dense, nli, as configured) overlaid by the roles the worker verified from
models.lock, each "<name>@<version>#<first 12 hex of the manifest SHA-256>"
(_SAFE_VERSION allows '#' in that form only; core's modelVersionPattern
matches it). nli is not a pinnable role yet (lock.ROLES has no suite for it;
TODO.md "Pinnable roles"), so the worker refuses INTELLIGENCE_MODEL_ROLES=nli
at start-up and the NLI model today is always the configured one. The pinned
branch of nli_factory is the path it will take once nli is pinnable: from the
verified directory only, with local_files_only=True and use_safetensors=True,
after HF_HUB_OFFLINE=1 is set, and not at all until the pin is verified (the
job escalates), never the configured hub model instead.

The local route's answer model (own answer model plan, PR 3): local_generator picks the
CCA's generator. With ``cca`` pinned it is tools.llama_client.PinnedLlamaGenerator over
the ``llama`` sidecar, and the local client's preflight (before every job, before
anything is built) requires the sidecar to serve exactly the verified
``<name>@<version>#<sha12>``; model_versions() then records ``cca`` as that string (the
pinned overlay). Without a pinned ``cca`` it is Ollama, only in development or with
INTELLIGENCE_LOCAL_UNPINNED=on; otherwise RefusedGenerator. A failed preflight escalates
the job with failed_agents ("CCA",) and the outcome ``local_unverified``, and nothing is
generated; there is no fallback to Ollama, the cloud or another version.

Our own model on the GPU (the ``own`` route; deploy/README.md, "Our own model on the
GPU"): a job whose route is ``own`` (core's: the hospital's model policy has own_model on,
off by default) runs on own_client, the local client's builder with its own generator: a
PinnedLlamaGenerator over the ``gpu-model`` service, whose preflight requires exactly the
configured ``<name>@<version>#<sha12>``, and the answer profile the operator named
(agents.answer_profile.by_id), so its prompt is that model's (agents.prompt_formats).
Retrieval, NLI, the HGA and the escalation guard are the local route's, unchanged:
nothing is relaxed for it. Without INTELLIGENCE_OWN_MODEL=on every own job escalates as
``local_unverified``; it never falls back to the local route or the cloud. model_versions()
records ``cca`` as the own model's alias.

Nothing here logs question text, patient data or model output; Generation
and Verification keep text out of their repr.
"""

from __future__ import annotations

import logging
import os
import re
import sys
import threading
from collections import Counter
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import TYPE_CHECKING, Any, Protocol, runtime_checkable

from intelligence.boundary.config import ConfigError, WorkerSettings

if TYPE_CHECKING:
    from intelligence.agents.answer_profile import AnswerProfile
    from intelligence.agents.orchestrator import DynamicOrchestratorAgent
    from intelligence.boundary.cloud.client import CloudCall
    from intelligence.boundary.thread import ThreadPrompt
    from intelligence.knowledge_base.kb_builder import KBChunk
    from intelligence.tools.llama_client import LocalLLMSettings, OwnModelSettings

log = logging.getLogger("intelligence.boundary.models")

MODEL_CLIENTS = ("orchestrator", "stub", "sample")
STAGES = ("mask", "generate", "verify")
DECISIONS = ("PASS", "REGENERATE", "ESCALATE")
_RETRYABLE = frozenset({"unavailable", "internal", "overloaded"})
_MODEL_CODES = frozenset({"unavailable", "internal", "overloaded", "invalid_request"})
_SAFE_KEY = re.compile(r"[A-Za-z0-9_.:\-]{1,64}")
# A version with no '#', or a pinned role's "<name>@<version>#<hash12>"
# (modelstore.verify.version_string): '#' is allowed in that form only.
_PINNED_VERSION = (
    r"[a-z0-9][a-z0-9-]{1,62}@(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})"
    r"\.(?:0|[1-9][0-9]{0,8})#[0-9a-f]{12}"
)
_SAFE_VERSION = re.compile(r"[A-Za-z0-9_.:/@+\-]{1,128}|" + _PINNED_VERSION, re.ASCII)
_CHUNK_ID = re.compile(r"[A-Za-z0-9#_.:\-]{1,16}")
MAX_CITED = 50
# The local route's outcome when the answer model can't be shown to be the verified one
# (cloud.vocab.LOCAL_OUTCOMES).
LOCAL_UNVERIFIED = "local_unverified"


class ModelError(Exception):
    """A model stage failed with a code from the closed set (never text)."""

    def __init__(self, code: str) -> None:
        if code not in _MODEL_CODES:
            raise ValueError("not a model error code")
        super().__init__(code)
        self.code = code

    @property
    def retryable(self) -> bool:
        return self.code in _RETRYABLE


@dataclass(frozen=True)
class Generation:
    """What generate() returns. question and response stay out of repr."""

    question: str = field(default="", repr=False)
    response: str = field(default="", repr=False)
    cited_chunk_ids: tuple[str, ...] = ()
    retrieved_chunk_ids: tuple[str, ...] = ()
    model_used: str = ""
    failed_agents: tuple[str, ...] = ()
    available: bool = False
    retrieval_ms: float | None = None
    generation_ms: float | None = None
    patient_id: str | None = field(default=None, repr=False)
    # The client's per-job state for verify() (the orchestrator it built).
    handle: Any = field(default=None, repr=False, compare=False)
    # The cloud route (plan Task 9): versions this generation adds to the
    # decision's model_versions (cca, cca_route; none on a failure), where
    # its text went (vocab.EGRESS), the outcome (vocab.OUTCOMES; None on
    # the local path) and the provider's reported tokens.
    versions: Mapping[str, str] = field(default_factory=dict)
    egress: str = "none"
    cloud_outcome: str | None = None
    tokens_in: int = 0
    tokens_out: int = 0
    # What the escalation guard reads (guardrails.escalation_guard): the masked patient
    # context and this job's chunks (id -> text), in-process only.
    patient_context: Mapping[str, Any] = field(default_factory=dict, repr=False, compare=False)
    chunk_texts: Mapping[str, str] = field(default_factory=dict, repr=False, compare=False)
    # Interactive consultations (design 2026-12-01 §7.7, §7.4, §7.8): whether the model's
    # answer profile declares clarify-v1 (a NEED INFO reply may be a request), the earlier
    # turns the thread-v1 block trimmed (None: no block), and the earlier answers' claims
    # that passed (what changed_from_earlier compares this answer with).
    clarify_v1: bool = False
    thread_turns_dropped: int | None = None
    earlier_claims: tuple[str, ...] = field(default=(), repr=False, compare=False)


@dataclass(frozen=True)
class Verification:
    """What verify() returns: the guardrail decision, ids and numbers only."""

    decision: str = "ESCALATE"
    trust_score: float | None = None
    verified: bool = False
    degraded: bool = True
    failed_agents: tuple[str, ...] = ()
    scores: Mapping[str, float] = field(default_factory=dict)
    flag_penalty: float | None = None
    weights: Mapping[str, float] = field(default_factory=dict)
    # (type, severity) of each flag: never the claim text a flag quotes.
    flags: tuple[tuple[str, str], ...] = ()
    # The escalation guard's codes: its reasons (escalation_guard.REASONS) and the ids
    # of the rules that fired. Never text.
    guard_reasons: tuple[str, ...] = ()
    guard_rules: tuple[str, ...] = ()
    # The HGA's support gate (hga_nli.SUPPORT_GATE_CODES; "" when it didn't run) and
    # each citation's result (hga_nli.citation_checks, checked by _citation_checks):
    # chunk id, NLI label and score, action, reason code, and the claim. The claim is
    # a sentence of the answer, so it stays out of repr; it goes to the decision row
    # with the answer, never to a log or the audit fact.
    support_gate: str = ""
    citation_checks: tuple[Mapping[str, Any], ...] = field(default=(), repr=False)
    # The claim indexes of this answer that NLI finds contradict an earlier checked claim of
    # the consultation (§7.8): a marker, never a gate. Indexes only.
    changed_from_earlier: tuple[int, ...] = ()


def trust_band(v: Verification) -> str | None:
    """The band the result shows (low, mid, high), from the guardrail's own
    decision; None when nothing was verified (no score to band)."""
    if not v.verified or v.trust_score is None:
        return None
    return {"PASS": "high", "REGENERATE": "mid"}.get(v.decision, "low")


@runtime_checkable
class ModelClient(Protocol):
    def mask(self, text: str) -> str: ...

    def generate(
        self,
        question: str,
        patient_context: Mapping[str, Any],
        patient_id: str | None,
        chunks: Sequence[KBChunk],
        *,
        call: CloudCall | None = None,
        retrieval_query: str | None = None,
        thread: ThreadPrompt | None = None,
        clarify_codes: tuple[str, ...] = (),
    ) -> Generation: ...

    def verify(self, generation: Generation) -> Verification: ...

    def model_versions(self) -> dict[str, str]: ...


class Pinned(Protocol):
    """What the worker verified (modelstore.loader.PinnedModels)."""

    def versions(self) -> dict[str, str]: ...

    def path(self, role: str) -> Path: ...


PinnedSource = Callable[[], Pinned | None]


def _escalated(
    failed: Sequence[str],
    guard_reasons: Sequence[str] = (),
    guard_rules: Sequence[str] = (),
) -> Verification:
    """Fail closed: unverified or missing goes to a human, with no score."""
    return Verification(
        decision="ESCALATE",
        trust_score=None,
        verified=False,
        degraded=True,
        failed_agents=tuple(failed),
        guard_reasons=tuple(guard_reasons),
        guard_rules=tuple(guard_rules),
    )


def _chunk_texts(chunks: Sequence[Any]) -> dict[str, str]:
    out: dict[str, str] = {}
    for c in chunks:
        cid, text = getattr(c, "chunk_id", None), getattr(c, "content", None)
        if isinstance(cid, str) and isinstance(text, str):
            out[cid] = text
    return out


def _guard_question(generation: Generation) -> tuple[Any, Any]:
    """(the guard's verdict on the question, the rule set; None when it can't load)."""
    from intelligence.guardrails import escalation_guard as eg

    try:
        rules = eg.default()
    except Exception as e:
        log.error("escalation_guard.unavailable error=%s", type(e).__name__)
        return eg.UNAVAILABLE, None
    try:
        texts = generation.chunk_texts
        cited = [
            texts[c]
            for c in eg.cited_ids(generation.response, generation.cited_chunk_ids)
            if c in texts
        ]
    except Exception as e:  # fail closed: escalate, never skip the guard
        log.warning("escalation_guard.failed check=cited error=%s", type(e).__name__)
        return eg.UNAVAILABLE, rules
    return eg.check_question(rules, generation.question, generation.patient_context, cited), rules


def _embedder(orch: Any, rules: Any) -> Callable[[Sequence[str]], Any] | None:
    """The retriever's dense model when it is the one the recital threshold was set on
    (the pinned embedder); None otherwise (the guard's lexical relevance)."""
    from intelligence.config.settings import get_config

    dense = getattr(getattr(getattr(orch, "rag_cca", None), "retriever", None), "dense", None)
    model = getattr(dense, "model", None)
    if (
        getattr(dense, "_loaded", False) is not True
        or not callable(getattr(model, "encode", None))
        or str(get_config().DENSE_MODEL) != rules.recital.embedder
    ):
        return None

    def embed(texts: Sequence[str]) -> Any:
        assert model is not None
        return model.encode(list(texts), normalize_embeddings=True, show_progress_bar=False)

    return embed


def _recited(orch: Any, generation: Generation, rules: Any) -> bool:
    """The guard's recital check; a failure counts as a recital (fail closed)."""
    from intelligence.guardrails import escalation_guard as eg

    try:
        return eg.is_recital(
            rules,
            generation.question,
            generation.response,
            list(generation.chunk_texts.values()),
            _embedder(orch, rules),
        )
    except Exception as e:
        log.warning("escalation_guard.failed check=recital error=%s", type(e).__name__)
        return True


def _clean_versions(versions: Mapping[str, Any]) -> dict[str, str]:
    out: dict[str, str] = {}
    for k, v in versions.items():
        k, v = str(k), str(v)
        if _SAFE_KEY.fullmatch(k) and _SAFE_VERSION.fullmatch(v):
            out[k] = v
    return out


def _number(v: Any) -> float | None:
    return float(v) if isinstance(v, int | float) and not isinstance(v, bool) else None


_NLI_LABELS = frozenset({"ENTAILMENT", "NEUTRAL", "CONTRADICTION"})
_CITATION_ACTIONS = frozenset({"PASS", "FLAG", "REDACT"})


def _citation_checks(raw: Any) -> tuple[dict[str, Any], ...]:
    """The HGA's per-citation results, each checked field by field; an entry that
    doesn't fit is dropped rather than stored (core checks them again)."""
    from intelligence.agents.hga_nli import (
        CITATION_REASONS,
        MAX_CITATION_CHECKS,
        MAX_CLAIM_TEXT,
    )

    out: list[dict[str, Any]] = []
    for c in raw if isinstance(raw, list | tuple) else ():
        if not isinstance(c, Mapping):
            continue
        cid, label, action, reason = (
            c.get("chunk_id"),
            c.get("nli_label"),
            c.get("action"),
            c.get("reason"),
        )
        conf = _number(c.get("nli_confidence"))
        idx, claim = c.get("claim_index"), c.get("claim_text")
        if not (
            isinstance(cid, str)
            and _CHUNK_ID.fullmatch(cid)
            and label in _NLI_LABELS
            and action in _CITATION_ACTIONS
            and reason in CITATION_REASONS
            and conf is not None
            and 0.0 <= conf <= 1.0
            and isinstance(idx, int)
            and not isinstance(idx, bool)
            and isinstance(claim, str)
        ):
            continue
        out.append(
            {
                "chunk_id": cid,
                "claim_index": idx,
                "claim_text": " ".join(claim.split())[:MAX_CLAIM_TEXT],
                "nli_label": label,
                "nli_confidence": conf,
                "action": action,
                "reason": reason,
            }
        )
        if len(out) == MAX_CITATION_CHECKS:
            break
    return tuple(out)


def _verify_with(orch: Any, generation: Generation) -> Verification:
    """Local verification (NLI and HGA) of an available generation, with
    the question's own thresholds, as process_query does. The local and the
    cloud client both use it, so a cloud answer is verified exactly as a
    local one (design section 9).

    The escalation guard (guardrails.escalation_guard, ADR 0017) reads the question
    first: a red flag, missing patient information or a dose out of the cited chunks'
    scope makes the decision ESCALATE whatever NLI says; a PASS that only recites its
    chunks, off the question, becomes the rule set's recital action. A guard that
    can't run escalates. Its reason codes go into the verification, never text.

    The HGA checks citations against the chunks retrieved for this question only
    (generation.retrieved_chunk_ids, #28): a citation of any other chunk of the job is
    redacted and supports nothing, and with nothing retrieved nothing can PASS. Its
    support gate (#5) is in the HGA's decision."""
    verdict, rules = _guard_question(generation)
    if not verdict.escalate and rules is not None:
        # Check 3c (guard 1.4.0): a confirmed diagnosis asking what to do needs an answer
        # naming one of its treatments, never symptom relief alone.
        from intelligence.guardrails import escalation_guard as eg

        treated = eg.check_treatment(
            rules, generation.question, generation.patient_context, generation.response
        )
        if treated.reasons:
            verdict = eg.Verdict(
                (*verdict.reasons, *(r for r in treated.reasons if r not in verdict.reasons)),
                (*verdict.rule_ids, *treated.rule_ids),
            )
    reasons, rule_ids = list(verdict.reasons), list(verdict.rule_ids)
    hga = getattr(orch, "hga", None)
    if hga is None:
        return _escalated(("HGA",), reasons, rule_ids)
    try:
        classified = orch.classifier.classify(generation.question)
        t = orch.threshold_manager.get_thresholds(classified)
        r = hga.verify(
            response_text=generation.response,
            patient_id=generation.patient_id,
            pass_threshold=t.trust_pass,
            escalate_threshold=t.trust_escalate,
            critical_penalty=t.critical_flag_penalty,
            warning_penalty=t.warning_flag_penalty,
            allowed_chunk_ids=frozenset(generation.retrieved_chunk_ids),
        )
        trust = _number(r.get("trust_score"))
        if trust is None:
            raise TypeError("no trust score")
    except Exception as e:
        log.warning("model stage failed agent=HGA error=%s", type(e).__name__)
        return _escalated(("HGA",), reasons, rule_ids)
    decision = str(r.get("decision", "")).upper()
    if decision not in DECISIONS:
        decision = "ESCALATE"
    gate = r.get("support_gate", "")
    if decision == "PASS" and "support_gate" in r and gate != "passed":
        decision = "REGENERATE"  # belt and braces: the HGA's gate already caps it
    if verdict.escalate:
        decision = "ESCALATE"
    elif decision == "PASS" and rules is not None and _recited(orch, generation, rules):
        from intelligence.guardrails.escalation_guard import RECITAL

        decision = rules.recital.action
        reasons.append(RECITAL)
        rule_ids.append("recital")
    if reasons:
        log.info("escalation_guard reasons=%s rules=%s", ",".join(reasons), ",".join(rule_ids))
    scores = {
        k: s
        for k, s in (
            ("nli", _number(r.get("nli_score"))),
            ("coherence", _number(r.get("coherence_score"))),
            ("numerical", _number(r.get("numerical_score"))),
            ("se", _number(r.get("semantic_entropy_score"))),
        )
        if s is not None
    }
    weights = {
        str(k): float(w)
        for k, w in (r.get("weights") or {}).items()
        if _number(w) is not None and _SAFE_KEY.fullmatch(str(k))
    }
    flags = tuple(
        (str(f.get("type", ""))[:32], str(f.get("severity", ""))[:16])
        for f in r.get("flags") or ()
        if isinstance(f, dict)
    )
    checks = _citation_checks(r.get("citations"))
    # A marker, after the decision is made (§7.8): it never changes the decision.
    changed = _changed_from_earlier(hga, generation.earlier_claims, checks)
    if changed:
        flags = (*flags, ("changed_from_earlier", "warning"))
    return Verification(
        decision=decision,
        trust_score=trust,
        verified=True,
        degraded=False,
        scores=scores,
        flag_penalty=_number(r.get("flag_penalty")),
        weights=weights,
        flags=flags,
        guard_reasons=tuple(reasons),
        guard_rules=tuple(rule_ids),
        support_gate=gate if isinstance(gate, str) and _SAFE_KEY.fullmatch(gate) else "",
        citation_checks=checks,
        changed_from_earlier=changed,
    )


# changed_from_earlier (§7.8): at most this many of this answer's claims are compared,
# and a contradiction counts at this NLI confidence or more.
MAX_CHANGED_CLAIMS = 20
CHANGED_MIN_CONFIDENCE = 0.5


def _changed_from_earlier(
    hga: Any, earlier: Sequence[str], checks: Sequence[Mapping[str, Any]]
) -> tuple[int, ...]:
    """The claim indexes of this answer that the loaded NLI model finds contradict an
    earlier checked claim of the consultation. Nothing without earlier claims or a loaded
    model; any failure gives nothing (a marker, never a gate). Indexes only."""
    if not earlier or not checks:
        return ()
    inner = getattr(hga, "_inner", hga)
    nli = getattr(inner, "nli_verifier", None)
    if nli is None or not callable(getattr(nli, "verify_pairs", None)):
        return ()
    if getattr(nli, "_loaded", True) is not True:
        return ()  # the rule-based fallback is no judge of a contradiction
    from intelligence.knowledge_base.kb_builder import strip_citation_tags

    claims: dict[int, str] = {}
    for c in checks:
        idx, text = c.get("claim_index"), c.get("claim_text")
        if isinstance(idx, int) and isinstance(text, str) and idx not in claims:
            claims[idx] = strip_citation_tags(text)
        if len(claims) == MAX_CHANGED_CLAIMS:
            break
    premises = [strip_citation_tags(p) for p in earlier]
    pairs = [(p, h) for h in claims.values() for p in premises]
    try:
        results = nli.verify_pairs(pairs)
    except Exception as e:
        log.warning("changed_from_earlier.failed error=%s", type(e).__name__)
        return ()
    out: list[int] = []
    for k, idx in enumerate(claims):
        rows = results[k * len(premises) : (k + 1) * len(premises)]
        if any(
            getattr(getattr(r, "label", None), "value", None) == "contradiction"
            and isinstance(getattr(r, "confidence", None), float | int)
            and r.confidence >= CHANGED_MIN_CONFIDENCE
            for r in rows
        ):
            out.append(idx)
    return tuple(out)


# --- the orchestrator -------------------------------------------------------------


Builder = Callable[[Sequence["KBChunk"]], "DynamicOrchestratorAgent"]


class OrchestratorModelClient:
    """DynamicOrchestratorAgent and PIIMasker, unchanged, behind ModelClient.

    build(chunks) makes the orchestrator for one job, its retriever indexed
    over that job's chunks; generate() runs its CCA, verify() its HGA with
    the thresholds the orchestrator's classifier and threshold manager give
    the question (passed per call, as process_query does).

    profile gives the answer profile (agents.answer_profile) of the model
    this client generates with, read before every job and passed to
    build(chunks, profile=...); None calls build(chunks), as the cloud
    clients do, so a local model's profile never reads a cloud answer.
    """

    def __init__(
        self,
        build: Builder,
        masker: Any = None,
        versions: Mapping[str, str] | None = None,
        pinned: PinnedSource | None = None,
        preflight: Callable[[], None] | None = None,
        profile: Callable[[], AnswerProfile] | None = None,
    ) -> None:
        if masker is None:
            from intelligence.security.hipaa import PIIMasker

            masker = PIIMasker()
        self._build = build
        self._masker = masker
        self._mask_lock = threading.Lock()  # PIIMasker counts detections
        self._versions = _clean_versions(versions or {})
        self._pinned = pinned
        # The local generator's check before every job (local_generator): raises when
        # the answer model can't be shown to be the verified one.
        self._preflight = preflight
        self._profile = profile

    def mask(self, text: str) -> str:
        with self._mask_lock:
            masked, _detections = self._masker.mask(text)
        return str(masked)

    def generate(
        self,
        question: str,
        patient_context: Mapping[str, Any],
        patient_id: str | None,
        chunks: Sequence[KBChunk],
        *,
        call: CloudCall | None = None,
        retrieval_query: str | None = None,
        thread: ThreadPrompt | None = None,
        clarify_codes: tuple[str, ...] = (),
    ) -> Generation:
        if self._preflight is not None:
            try:
                self._preflight()
            except Exception as e:
                detail = getattr(e, "detail", None)
                log.warning(
                    "local.unverified reason=%s",
                    detail if isinstance(detail, str) and _SAFE_KEY.fullmatch(detail) else "-",
                )
                return Generation(
                    question=question, failed_agents=("CCA",), cloud_outcome=LOCAL_UNVERIFIED
                )
        try:
            # Building loads the models: a failure here escalates like any
            # other model failure (ADR 0005).
            profile = None if self._profile is None else self._profile()
            if profile is None:
                orch = self._build(list(chunks))
            else:
                orch = self._build(list(chunks), profile=profile)  # type: ignore[call-arg]
        except Exception as e:
            log.warning("model stage failed agent=build error=%s", type(e).__name__)
            return Generation(question=question, failed_agents=("CCA",))
        cca = getattr(orch, "rag_cca", None)
        if cca is None:
            return Generation(question=question, failed_agents=("CCA",), handle=orch)
        from intelligence.agents import answer_profile as ap

        threaded = profile is not None and profile.thread == ap.THREAD_V1 and thread is not None
        clarify_v1 = profile is not None and profile.clarify == ap.CLARIFY_V1
        dropped: int | None = None
        try:
            # A turn of a consultation ranks by its own retrieval query (design §7.8);
            # a question is asked as before.
            extra: dict[str, Any] = {"retrieval_query": retrieval_query} if retrieval_query else {}
            if threaded:
                # thread-v1 (§8): the consultation so far before the evidence, within its
                # budget, counted with the served model's tokenizer when it offers one.
                from intelligence.boundary import thread as th

                assert thread is not None
                count = getattr(getattr(cca, "generator", None), "count_tokens", None)
                block, dropped = th.fit(thread, count if callable(count) else None)
                extra["thread_block"] = block
                question = thread.question
            if clarify_v1 and clarify_codes:
                from intelligence.boundary.need_info import instruction

                extra["system_extra"] = instruction(clarify_codes)
            r = cca.generate_with_rag(
                question,
                top_k=5,
                triage_context=dict(patient_context),
                patient_id=patient_id,
                **extra,
            )
            response = r["response"]
            if not isinstance(response, str):
                raise TypeError("no response text")
        except Exception as e:
            log.warning("model stage failed agent=CCA error=%s", type(e).__name__)
            return Generation(question=question, failed_agents=("CCA",), handle=orch)
        retrieved = tuple(
            str(c.get("id"))
            for c in r.get("retrieved_chunks") or ()
            if isinstance(c, dict) and _CHUNK_ID.fullmatch(str(c.get("id")))
        )
        cited: list[str] = []
        for n in r.get("citations") or ():
            cid = f"KB#{n}"
            if cid in retrieved and cid not in cited:
                cited.append(cid)
        total = _number(r.get("total_latency_ms"))
        retrieval = _number(r.get("retrieval_latency_ms"))
        return Generation(
            question=question,
            response=response,
            cited_chunk_ids=tuple(cited[:MAX_CITED]),
            retrieved_chunk_ids=retrieved,
            model_used=str(r.get("model_used", "")),
            available=True,
            retrieval_ms=retrieval,
            generation_ms=(total - retrieval) if total is not None and retrieval else total,
            patient_id=patient_id,
            handle=orch,
            patient_context=dict(patient_context),
            chunk_texts=_chunk_texts(chunks),
            clarify_v1=clarify_v1,
            thread_turns_dropped=dropped,
        )

    def verify(self, generation: Generation) -> Verification:
        if not generation.available:
            return _escalated(generation.failed_agents or ("CCA",))
        return _verify_with(generation.handle, generation)

    def model_versions(self) -> dict[str, str]:
        """The legacy entries overlaid by the verified pinned roles' strings."""
        out = dict(self._versions)
        pinned = self._pinned() if self._pinned is not None else None
        if pinned is not None:
            out.update(_clean_versions(pinned.versions()))
        return out


def set_hub_offline() -> None:
    """HF_HUB_OFFLINE=1 (and TRANSFORMERS_OFFLINE=1) for this process.
    huggingface_hub reads it when first imported, so this runs before any
    transformers or huggingface_hub import a pinned model's loading makes; if
    one was imported earlier, its flag is set too. local_files_only=True on
    every pinned load is the second wall."""
    os.environ["HF_HUB_OFFLINE"] = "1"
    os.environ["TRANSFORMERS_OFFLINE"] = "1"
    constants = sys.modules.get("huggingface_hub.constants")
    if constants is not None:
        constants.HF_HUB_OFFLINE = True  # type: ignore[attr-defined]


class SharedEncoder:
    """One loaded sentence-transformers model, shared by every job's retriever.

    It holds the weights and the tokenizer only: no chunk, vector or vocabulary
    of any job (each job's DenseRetriever keeps its own index). encode() runs
    under a lock, as a fast tokenizer must not be used from two threads at once;
    on CPU one encode already uses every core, so the lock costs little."""

    def __init__(self, model: Any) -> None:
        self._model = model
        self._lock = threading.Lock()

    def encode(self, *args: Any, **kwargs: Any) -> Any:
        with self._lock:
            return self._model.encode(*args, **kwargs)

    def get_sentence_embedding_dimension(self) -> int | None:
        dim = self._model.get_sentence_embedding_dimension()
        return None if dim is None else int(dim)


def dense_factory(model_name: str, device: str = "cpu") -> Callable[[], SharedEncoder | None]:
    """The shared dense model, loaded on first use (on a job's thread) and reused
    by every later job of this client: a SharedEncoder, or None when
    sentence-transformers is not installed (each job's retriever then indexes with
    TF-IDF, whose scikit-learn import is made here, once). Only a load that
    succeeds, or the missing package, is kept: a load that raises raises again on
    the next job's call, so that job fails to build and escalates, as before."""
    lock = threading.Lock()
    shared: dict[str, SharedEncoder | None] = {}

    def dense() -> SharedEncoder | None:
        with lock:
            if "dense" not in shared:
                try:
                    from sentence_transformers import SentenceTransformer
                except ImportError:
                    log.warning("dense model unavailable: TF-IDF fallback")
                    try:
                        import sklearn.feature_extraction.text  # noqa: F401
                    except ImportError:
                        pass  # each job's TF-IDF index fails, and the job escalates
                    shared["dense"] = None
                else:
                    shared["dense"] = SharedEncoder(SentenceTransformer(model_name, device=device))
            return shared["dense"]

    return dense


def rerank_factory(model_name: str, device: str = "cpu") -> Callable[[], Any]:
    """The shared cross-encoder that re-ranks a job's candidates for the steps-v1 prompt
    (agents.prompt_formats, "Evidence order"), loaded on first use and reused. A load that
    raises raises again on the next job's call, so that job escalates (ADR 0005). Its
    predict() runs under a lock: one tokenizer is not shared by two threads at once."""
    lock = threading.Lock()
    shared: dict[str, Any] = {}

    class _Locked:
        def __init__(self, model: Any) -> None:
            self._model = model

        def predict(self, pairs: Any) -> Any:
            with lock:
                return self._model.predict(pairs, show_progress_bar=False)

    def rerank() -> Any:
        with lock:
            if "model" not in shared:
                from sentence_transformers import CrossEncoder

                shared["model"] = _Locked(CrossEncoder(model_name, device=device))
            return shared["model"]

    return rerank


def nli_factory(
    model_name: str, pinned: PinnedSource, *, pinned_nli: bool, device: str = "cpu"
) -> Callable[[], Any]:
    """The shared NLI verifier, made on first use: the configured model, on device
    (boundary.device; prepared by the worker before any job). On cuda the model must
    load: a load that fails raises (the job escalates), never the rule-based checks.
    pinned_nli is the path for when nli becomes pinnable; until its suite
    exists the worker refuses an nli role at start-up. With it: from the
    verified directory only (local_files_only, use_safetensors, offline),
    and not at all until the pin is verified (RuntimeError: the job
    escalates).
    TODO(TODO.md "Pinnable roles"): reachable once nli is in lock.ROLES."""
    lock = threading.Lock()
    shared: dict[str, Any] = {}

    def nli() -> Any:
        with lock:
            if "nli" not in shared:
                if pinned_nli:
                    p = pinned()
                    if p is None:
                        raise RuntimeError("the pinned nli model is not verified")
                    set_hub_offline()
                    from intelligence.agents import hga_nli

                    shared["nli"] = hga_nli.NLIEntailmentVerifier(
                        model_name=str(p.path("nli")),
                        device=device,
                        local_files_only=True,
                        require_model=True,
                    )
                else:
                    from intelligence.agents import hga_nli

                    if device == "cpu":
                        shared["nli"] = hga_nli.NLIEntailmentVerifier(
                            model_name=model_name, device="cpu"
                        )
                    else:
                        shared["nli"] = hga_nli.NLIEntailmentVerifier(
                            model_name=model_name, device=device, require_model=True
                        )
            return shared["nli"]

    return nli


def _local_nli(folder: Path, device: str = "cpu") -> Callable[[], Any]:
    """The NLI verifier from a verified folder only (local_files_only, safetensors,
    require_model), made once on first use."""
    lock = threading.Lock()
    shared: dict[str, Any] = {}

    def nli() -> Any:
        with lock:
            if "nli" not in shared:
                from intelligence.agents import hga_nli

                shared["nli"] = hga_nli.NLIEntailmentVerifier(
                    model_name=str(folder),
                    device=device,
                    local_files_only=True,
                    require_model=True,
                )
            return shared["nli"]

    return nli


def default_orchestrator(
    pinned: PinnedSource | None = None,
    pinned_roles: Sequence[str] = (),
    settings: WorkerSettings | None = None,
) -> OrchestratorModelClient:
    """The production client: each job gets its own knowledge base,
    retriever, CCA and HGA over that job's chunks (departure 10: indexing
    per job; a cached index is performance-plan work). The dense model, the
    NLI model and the generator are shared: they hold no per-request state
    (dense_factory, nli_factory). Loads
    the models on first use, on the job's thread. pinned gives what the
    worker verified (None until then); pinned_roles are the roles it needs;
    settings the local route's (local_generator; None: the defaults, and
    development only when APP_ENV says so)."""
    source: PinnedSource = pinned if pinned is not None else (lambda: None)
    gen = _generator_for(source, pinned_roles, settings)
    dev = settings.device.device if settings is not None else "cpu"
    build, versions = local_parts(source, pinned_roles, generator=gen, device=dev)
    return OrchestratorModelClient(
        build,
        versions=versions,
        pinned=source,
        preflight=getattr(gen, "check", None),
        profile=pinned_profile(source),
    )


def pinned_profile(source: PinnedSource) -> Callable[[], AnswerProfile]:
    """The local client's profile: the pinned cca's training manifest's
    (agents.answer_profile.for_pinned), read before every job."""

    def profile() -> AnswerProfile:
        from intelligence.agents import answer_profile

        return answer_profile.for_pinned(source)

    return profile


def local_generator(
    pinned: PinnedSource,
    pinned_roles: Sequence[str],
    settings: Any,
    *,
    development: bool,
    unpinned: bool = False,
) -> Any:
    """The local route's CCA generator (module docstring): the pinned llama sidecar when
    ``cca`` is a pinned role; else Ollama in development or with ``unpinned``
    (INTELLIGENCE_LOCAL_UNPINNED=on); else the refused route, which escalates every job.
    settings is a tools.llama_client.LocalLLMSettings."""
    from intelligence.tools import llama_client

    if "cca" in pinned_roles:

        def expected() -> str | None:
            p = pinned()
            return None if p is None else p.versions().get("cca")

        return llama_client.PinnedLlamaGenerator(llama_client.LlamaSidecar(settings), expected)
    if development or unpinned:
        from intelligence.tools.ollama_client import OllamaGenerator

        if not development:
            log.warning("local.unpinned: the local route answers from an unpinned Ollama model")
        return OllamaGenerator()
    log.error(
        "local.unpinned_refused: no pinned cca and INTELLIGENCE_LOCAL_UNPINNED is off: "
        "every question on the local route escalates"
    )
    return llama_client.RefusedGenerator()


def _generator_for(
    pinned: PinnedSource, pinned_roles: Sequence[str], settings: WorkerSettings | None
) -> Any:
    if settings is not None:
        return local_generator(
            pinned,
            pinned_roles,
            settings.local_llm,
            development=settings.development,
            unpinned=settings.local_unpinned,
        )
    from intelligence.boundary.config import is_development
    from intelligence.tools.llama_client import LocalLLMSettings

    return local_generator(pinned, pinned_roles, LocalLLMSettings(), development=is_development())


def local_parts(
    pinned: PinnedSource | None = None,
    pinned_roles: Sequence[str] = (),
    *,
    generator: Any = None,
    local_models: Mapping[str, Path] | None = None,
    device: str = "cpu",
) -> tuple[Builder, dict[str, str]]:
    """default_orchestrator's builder and versions, for the cloud clients
    (plan Task 9): they retrieve and verify with the same local models.
    pinned and pinned_roles as for default_orchestrator. generator is the
    CCA's generator (local_generator's; the answer gate scores a candidate GGUF
    through its own: intelligence.doceval.answers.gate); None is
    local_generator's choice with the default settings. local_models ({"dense", "nli"} ->
    a verified folder, doceval.answers.gate_models) loads both models from
    those folders only, offline, instead of the configured hub names.
    build(chunks, profile=...) reads the answers with that answer profile
    (agents.answer_profile; the default changes nothing). device is where the NLI and
    dense models run (``cpu`` or ``cuda``; boundary.device.prepare must have passed
    for cuda)."""
    if device not in ("cpu", "cuda"):
        raise ConfigError("the pipeline's device must be cpu or cuda")
    if local_models is not None:
        set_hub_offline()
    pinned_nli = "nli" in pinned_roles
    if pinned_nli:
        set_hub_offline()  # before the imports below can import transformers
    source: PinnedSource = pinned if pinned is not None else (lambda: None)
    from intelligence.agents import answer_profile
    from intelligence.agents.hga_nli import (
        CitationVerificationPipeline,
        NLIBackedHGA,
    )
    from intelligence.agents.orchestrator import DynamicOrchestratorAgent
    from intelligence.config.settings import get_config
    from intelligence.knowledge_base.kb_builder import (
        HybridRetriever,
        MedicalKnowledgeBase,
        RAGClinicalContextAgent,
    )

    cfg = get_config()
    if generator is None:
        generator = _generator_for(source, pinned_roles, None)
    dense_name = f"sentence-transformers/{cfg.DENSE_MODEL}"
    if local_models is not None:
        dense_name = str(local_models["dense"])
        nli = _local_nli(local_models["nli"], device)
    else:
        nli = nli_factory(str(cfg.NLI_MODEL), source, pinned_nli=pinned_nli, device=device)
    # The weights are loaded once and shared; the index over a job's chunks never is.
    dense = dense_factory(dense_name, device)
    rerank = rerank_factory(str(cfg.RERANK_MODEL), device)

    def build(
        chunks: Sequence[KBChunk],
        profile: AnswerProfile = answer_profile.DEFAULT,
        generator_override: Any = None,
    ) -> DynamicOrchestratorAgent:
        kb = MedicalKnowledgeBase()
        kb.chunks = {c.chunk_id: c for c in chunks}
        retriever = HybridRetriever(dense_model=dense_name, device=device, encoder=dense)
        retriever.index_kb(kb)
        verifier = nli()
        hga = answer_profile.wrap_hga(
            NLIBackedHGA(
                nli_verifier=verifier,
                citation_pipeline=CitationVerificationPipeline(verifier, kb),
            ),
            profile,
        )
        from intelligence.agents import prompt_formats

        cca = RAGClinicalContextAgent(
            retriever,
            generator=generator if generator_override is None else generator_override,
            prompt=profile.prompt,
            # Only the steps-v1 format selects its evidence this way (measured on our own
            # model); every other prompt is unchanged.
            reranker=rerank if profile.prompt == prompt_formats.STEPS_V1 else None,
        )
        return DynamicOrchestratorAgent(rag_cca=cca, hga=hga)

    from intelligence.guardrails import escalation_guard

    # The guard's rule set, pinned: one that can't load refuses here, before any job.
    guard = escalation_guard.default()
    return build, {
        "cca": generator.name,
        "dense": str(cfg.DENSE_MODEL),
        "nli": str(cfg.NLI_MODEL),
        "escalation_guard": guard.version_string,
    }


# --- the stub -----------------------------------------------------------------------


class StubModelClient:
    """Fixed synthetic answers, for tests and the CI smoke test only.

    fail={stage: code} raises ModelError(code); raises={stage: exc} raises
    exc; block={stage: event} waits for the event (at most block_timeout
    seconds, then raises). started[stage] is set when a stage begins; calls
    counts them. Stages: mask, generate, verify.
    """

    MASKED = "Synthetic masked question."
    ANSWER = "Synthetic stub answer: follow the shared guideline."

    def __init__(
        self,
        *,
        fail: Mapping[str, str] | None = None,
        raises: Mapping[str, BaseException] | None = None,
        block: Mapping[str, threading.Event] | None = None,
        decision: str = "PASS",
        trust_score: float = 0.9,
        block_timeout: float = 120.0,
        reply: str | None = None,
        clarify_v1: bool = False,
    ) -> None:
        for m in (fail, raises, block):
            if m is not None and not set(m) <= set(STAGES):
                raise ValueError("unknown stage")
        if decision not in DECISIONS:
            raise ValueError("unknown decision")
        self._fail = dict(fail or {})
        self._raises = dict(raises or {})
        self._block = dict(block or {})
        self._decision = decision
        self._trust = trust_score
        self._block_timeout = block_timeout
        self._lock = threading.Lock()
        self.calls: Counter[str] = Counter()
        self.started = {s: threading.Event() for s in STAGES}
        self.seen_questions: list[str] = []
        self.seen_chunk_ids: list[tuple[str, ...]] = []
        # Interactive consultations: the reply to give (a NEED INFO line, say), whether
        # this stub plays a clarify-v1 model, and what each generate() was handed.
        self._reply = reply
        self._clarify_v1 = clarify_v1
        self.seen_threads: list[Any] = []
        self.seen_clarify_codes: list[tuple[str, ...]] = []

    def _enter(self, stage: str) -> None:
        with self._lock:
            self.calls[stage] += 1
        self.started[stage].set()
        gate = self._block.get(stage)
        if gate is not None and not gate.wait(self._block_timeout):
            raise TimeoutError("stub stage blocked too long")
        if stage in self._raises:
            raise self._raises[stage]
        if stage in self._fail:
            raise ModelError(self._fail[stage])

    def mask(self, text: str) -> str:
        self._enter("mask")
        return self.MASKED

    def generate(
        self,
        question: str,
        patient_context: Mapping[str, Any],
        patient_id: str | None,
        chunks: Sequence[KBChunk],
        *,
        call: CloudCall | None = None,
        retrieval_query: str | None = None,
        thread: ThreadPrompt | None = None,
        clarify_codes: tuple[str, ...] = (),
    ) -> Generation:
        self._enter("generate")
        ids = tuple(c.chunk_id for c in chunks if _CHUNK_ID.fullmatch(c.chunk_id))
        with self._lock:
            self.seen_questions.append(question)
            self.seen_chunk_ids.append(tuple(c.chunk_id for c in chunks))
            self.seen_threads.append(thread)
            self.seen_clarify_codes.append(tuple(clarify_codes))
        return Generation(
            question=question,
            response=self.ANSWER if self._reply is None else self._reply,
            clarify_v1=self._clarify_v1,
            cited_chunk_ids=ids[:1],
            retrieved_chunk_ids=ids,
            model_used="stub",
            available=True,
            retrieval_ms=0.0,
            generation_ms=0.0,
            patient_id=patient_id,
        )

    def verify(self, generation: Generation) -> Verification:
        self._enter("verify")
        if not generation.available:
            return _escalated(generation.failed_agents or ("CCA",))
        return Verification(
            decision=self._decision,
            trust_score=self._trust,
            verified=True,
            degraded=False,
            scores={"nli": 0.9, "coherence": 1.0, "numerical": 0.85, "se": 0.7},
            flag_penalty=0.0,
            weights={"alpha": 0.35, "beta": 0.25, "gamma": 0.2, "delta": 0.2},
        )

    def model_versions(self) -> dict[str, str]:
        return {"stub": "1"}


def build_model_client(settings: WorkerSettings, pinned: PinnedSource | None = None) -> ModelClient:
    """The client INTELLIGENCE_MODEL_CLIENT names. The stub only in
    development (checked again here, not only in the settings: F14).
    pinned gives the verified pinned models (settings.model_roles)."""
    if settings.model_client == "stub":
        if not settings.development:
            raise ConfigError("INTELLIGENCE_MODEL_CLIENT=stub runs only with APP_ENV=development")
        log.warning("model client is the stub: synthetic answers only")
        return StubModelClient()
    if settings.model_client == "sample":
        from intelligence.boundary.config import is_demo

        # Checked again here, not only in the settings: the demo's labelled
        # sample answers never run in production (boundary.sample).
        if not (settings.development or is_demo()):
            raise ConfigError(
                "INTELLIGENCE_MODEL_CLIENT=sample runs only with APP_ENV=demo or development"
            )
        if not settings.sample_hospitals or settings.cloud.providers or settings.model_roles:
            raise ConfigError(
                "INTELLIGENCE_MODEL_CLIENT=sample needs its hospitals, no cloud, no roles"
            )
        from intelligence.boundary.sample import SampleModelClient

        log.warning(
            "model client is sample: labelled sample answers for %d demo hospital(s), no model",
            len(settings.sample_hospitals),
        )
        return SampleModelClient()
    if settings.model_client == "orchestrator":
        return default_orchestrator(pinned, settings.model_roles, settings)
    raise ConfigError("INTELLIGENCE_MODEL_CLIENT must be orchestrator, stub or sample")


# --- the stub's local parts, for the cloud fake (plan Task 10) -------------------------


class _KeywordRetriever:
    """retrieve() over one job's chunks by shared words: no model, no
    download. Only what chunk_visible_to allows for patient_id."""

    def __init__(self, chunks: Sequence[KBChunk]) -> None:
        self._chunks = list(chunks)

    def retrieve(self, query: str, top_k: int = 5, patient_id: str | None = None) -> list[Any]:
        from intelligence.knowledge_base.kb_builder import RetrievalResult, chunk_visible_to

        words = set(str(query).lower().split())
        visible = [c for c in self._chunks if chunk_visible_to(c, patient_id)]
        scored = sorted(
            ((len(words & set(c.content.lower().split())), i, c) for i, c in enumerate(visible)),
            key=lambda t: (-t[0], t[1]),
        )
        return [
            RetrievalResult(chunk=c, score=float(s), retrieval_method="keyword", rank=r)
            for r, (s, _, c) in enumerate(scored[:top_k])
        ]


class _StubCCA:
    def __init__(self, chunks: Sequence[KBChunk]) -> None:
        self.retriever = _KeywordRetriever(chunks)

    def generate_with_rag(self, *args: Any, **kwargs: Any) -> Any:
        raise RuntimeError("the stub's parts never generate locally")


class _StubHGA:
    """The stub client's fixed verification, as an HGA."""

    def verify(self, response_text: str, **kwargs: Any) -> dict[str, Any]:
        return {
            "trust_score": 0.9,
            "decision": "pass",
            "nli_score": 0.9,
            "coherence_score": 1.0,
            "numerical_score": 0.85,
            "semantic_entropy_score": 0.7,
            "flag_penalty": 0.0,
            "flags": [],
            "weights": {"alpha": 0.35, "beta": 0.25, "gamma": 0.2, "delta": 0.2},
        }


def stub_parts() -> tuple[Builder, dict[str, str]]:
    """A builder whose orchestrator has a keyword retriever over the job's
    chunks and an HGA giving the stub's fixed verification (development
    only, with the stub client; and the cloud-fake tests)."""

    def build(chunks: Sequence[KBChunk]) -> DynamicOrchestratorAgent:
        from intelligence.agents.orchestrator import DynamicOrchestratorAgent

        return DynamicOrchestratorAgent(rag_cca=_StubCCA(chunks), hga=_StubHGA())

    return build, {"dense": "stub", "nli": "stub"}


# --- the router (plan Task 10) -----------------------------------------------------------


class _Unconfigured:
    """A cloud route whose provider this worker hasn't enabled (core and the
    worker's settings disagree): masks with the local masker, and every
    generation escalates as unconfigured, logged and counted. Nothing is
    sent, and nothing runs locally in its place."""

    def __init__(self, local: ModelClient, provider: str) -> None:
        self._local = local
        self._provider = provider

    def mask(self, text: str) -> str:
        return self._local.mask(text)

    def generate(
        self,
        question: str,
        patient_context: Mapping[str, Any],
        patient_id: str | None,
        chunks: Sequence[KBChunk],
        *,
        call: CloudCall | None = None,
        retrieval_query: str | None = None,
        thread: ThreadPrompt | None = None,
        clarify_codes: tuple[str, ...] = (),
    ) -> Generation:
        from intelligence.boundary import telemetry

        log.error("cloud.unconfigured provider=%s", self._provider)
        telemetry.record_cloud_alert(self._provider, "unconfigured")
        return Generation(failed_agents=("CCA",), available=False, cloud_outcome="unconfigured")

    def verify(self, generation: Generation) -> Verification:
        return _escalated(generation.failed_agents or ("CCA",))

    def model_versions(self) -> dict[str, str]:
        return {k: v for k, v in self._local.model_versions().items() if k != "cca"}


class _OwnOff:
    """The own route on a worker without our own model (INTELLIGENCE_OWN_MODEL off):
    masks with the local masker, and every generation escalates as local_unverified,
    logged. Nothing runs on the local route or the cloud in its place."""

    def __init__(self, local: ModelClient) -> None:
        self._local = local

    def mask(self, text: str) -> str:
        return self._local.mask(text)

    def generate(
        self,
        question: str,
        patient_context: Mapping[str, Any],
        patient_id: str | None,
        chunks: Sequence[KBChunk],
        *,
        call: CloudCall | None = None,
        retrieval_query: str | None = None,
        thread: ThreadPrompt | None = None,
        clarify_codes: tuple[str, ...] = (),
    ) -> Generation:
        log.warning("own.off: a question on the own route, and this worker has no own model")
        return Generation(failed_agents=("CCA",), available=False, cloud_outcome=LOCAL_UNVERIFIED)

    def verify(self, generation: Generation) -> Verification:
        return _escalated(generation.failed_agents or ("CCA",))

    def model_versions(self) -> dict[str, str]:
        return {k: v for k, v in self._local.model_versions().items() if k != "cca"}


class _WithoutRole:
    """A pinned set without one role's version (the own client records its own cca)."""

    def __init__(self, inner: Pinned, role: str) -> None:
        self._inner = inner
        self._role = role

    def versions(self) -> dict[str, str]:
        return {k: v for k, v in self._inner.versions().items() if k != self._role}

    def path(self, role: str) -> Path:
        return self._inner.path(role)


def own_client(
    own: OwnModelSettings,
    llm: LocalLLMSettings,
    build: Builder,
    versions: Mapping[str, str],
    pinned: PinnedSource | None = None,
) -> OrchestratorModelClient:
    """The own route's client (module docstring): build with our own model's generator
    and answer profile; the local route's retrieval and verification."""
    import dataclasses

    from intelligence.agents import answer_profile
    from intelligence.tools import llama_client

    profile = answer_profile.by_id(own.profile)
    if profile is None:  # the settings checked it; belt and braces
        raise ConfigError("INTELLIGENCE_OWN_MODEL_PROFILE must name a known answer profile")
    sidecar = llama_client.LlamaSidecar(dataclasses.replace(llm, url=own.url))
    alias = own.alias
    gen = llama_client.PinnedLlamaGenerator(sidecar, lambda: alias)
    source: PinnedSource = pinned if pinned is not None else (lambda: None)

    def without_cca() -> Pinned | None:
        p = source()
        return None if p is None else _WithoutRole(p, "cca")

    def build_own(
        chunks: Sequence[KBChunk], profile: AnswerProfile = profile
    ) -> DynamicOrchestratorAgent:
        return build(chunks, profile=profile, generator_override=gen)  # type: ignore[call-arg]

    return OrchestratorModelClient(
        build_own,
        versions={**versions, "cca": alias},
        pinned=without_cca,
        preflight=gen.check,
        profile=lambda: profile,
    )


class ModelRouter:
    """The client for a job's route, decided by core and read from the
    claimed row (never from the message). local is the local client; cloud
    maps an enabled provider to its CloudModelClient; own is our own model
    on the GPU (None: the own route escalates)."""

    def __init__(
        self,
        local: ModelClient,
        cloud: Mapping[str, ModelClient],
        only_hospitals: frozenset[str] | None = None,
        own: ModelClient | None = None,
    ) -> None:
        self.local = local
        self.own = own
        self._cloud = dict(cloud)
        # The sample client's hospitals (boundary.sample); None: every hospital.
        self._only = only_hospitals

    def serves(self, hospital_id: str) -> bool:
        """Whether this worker may answer a job of hospital_id (the verified
        token's). A sample worker answers its listed demo hospitals only."""
        return self._only is None or str(hospital_id).lower() in self._only

    def client_for(self, route: str) -> tuple[ModelClient, str]:
        """(the client, its provider), "local" for the local route and "own"
        for our own model (escalating when this worker has none). A cloud
        route with no client here, or any route outside vocab.ROUTES, is
        unconfigured."""
        from intelligence.boundary.cloud.vocab import PROVIDERS, ROUTES

        if route == "local":
            return self.local, "local"
        if route == "own":
            return (self.own if self.own is not None else _OwnOff(self.local)), "own"
        provider = route[len("cloud:") :] if route in ROUTES else "unknown"
        client = self._cloud.get(provider) if provider in PROVIDERS else None
        if client is None:
            return _Unconfigured(self.local, provider), provider
        return client, provider

    def close(self) -> None:
        """Close each cloud client (its shared transport) once."""
        seen: set[int] = set()
        for c in self._cloud.values():
            transport = getattr(c, "transport", None)
            if transport is None or id(transport) in seen:
                continue
            seen.add(id(transport))
            try:
                c.close()  # type: ignore[attr-defined]
            except Exception as e:
                log.warning("cloud client close failed error=%s", type(e).__name__)


def build_model_router(settings: WorkerSettings, pinned: PinnedSource | None = None) -> ModelRouter:
    """The local client INTELLIGENCE_MODEL_CLIENT names, and one cloud
    client per enabled provider (none by default), retrieving and verifying
    with the same local parts: the orchestrator's, or the stub's in
    development. pinned gives the verified pinned models (None until
    verified)."""
    if settings.model_client == "sample":
        # Never a cloud client beside the sample (the settings refuse providers).
        return ModelRouter(build_model_client(settings), {}, settings.sample_hospitals)
    if not settings.cloud.providers and settings.own_model is None:
        return ModelRouter(build_model_client(settings, pinned), {})

    local: ModelClient
    if settings.model_client == "orchestrator":
        source: PinnedSource = pinned if pinned is not None else (lambda: None)
        gen = _generator_for(source, settings.model_roles, settings)
        build, versions = local_parts(
            source, settings.model_roles, generator=gen, device=settings.device.device
        )
        local = OrchestratorModelClient(
            build,
            versions=versions,
            pinned=source,
            preflight=getattr(gen, "check", None),
            profile=pinned_profile(source),
        )
    else:
        local = build_model_client(settings)  # the stub, development only
        build, versions = stub_parts()
    cloud: Mapping[str, ModelClient] = {}
    if settings.cloud.providers:
        from intelligence.boundary.cloud.client import build_cloud_clients

        cloud = build_cloud_clients(settings.cloud, build, versions)
    own: ModelClient | None = None
    if settings.own_model is not None and settings.model_client == "orchestrator":
        own = own_client(settings.own_model, settings.local_llm, build, versions, pinned)
    return ModelRouter(local, cloud, own=own)
