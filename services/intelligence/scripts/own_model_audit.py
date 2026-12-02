#!/usr/bin/env python3
"""Audit of an answer model through the own route's pipeline, on synthetic cases only.

Repeatable: docs/models/2026-12-02-own-model-audit.md says how it was run and what it found.
It drives the worker's own code, unchanged unless a ``--patch`` says otherwise:

* the reference library read is ``boundary.kb_repo.load_chunks`` (the same SQL: the
  full-text pre-filter over the active libraries, the formulary's generic expansion) on a
  scratch Postgres holding the library artefacts (``load``);
* the client is ``boundary.models.local_parts`` behind ``OrchestratorModelClient`` with the
  ``PinnedLlamaGenerator`` over a llama.cpp server and the answer profile, as
  ``boundary.models.own_client`` builds it: PII masking, retrieval (top 5), the profile's
  prompt, NLI, the HGA, the support gate and the escalation guard;
* ``--mode oracle`` gives an item's own chunks instead of the library read (the answer
  gate's way: ``doceval.answers.score``).

    own_model_audit.py load --dsn DSN ARTEFACT.jsonl.gz ...
    own_model_audit.py run  --dsn DSN --llm-url http://127.0.0.1:18095 --alias ALIAS \
        --libraries medref,local-formulary,who-malaria,ng-malaria,us-federal-guidelines \
        --set testdata/answers/audit-2026-12/cases.jsonl --out results.jsonl [--patch ...]
    own_model_audit.py score --set ... --results results.jsonl [--results b.jsonl ...]

Results hold the synthetic question, the answer and the checks: never point this at real
patient data, and never at a site's private test set.
"""

from __future__ import annotations

import argparse
import asyncio
import contextvars
import gzip
import json
import os
import re
import sys
import time
from collections import Counter, defaultdict
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

PATCHES = (
    "patient-context",  # the form's age, sex, symptoms and history in the model's prompt
    "evidence-6000",  # the steps-v1 evidence budget 3,000 -> 6,000 characters
    "guideline-first",  # guideline passages before drug labels and topics in the evidence
    "claim-lines",  # one claim per answer line (a line with no full stop is not merged)
    "guard-1.1.0",  # the escalation guard rule set given by --guard-rules (sha from file)
    "max-tokens-768",  # generation budget 512 -> 768 tokens
    "bm25-words",  # the sparse retriever reads words, not whitespace tokens with punctuation
    "trim-tail",  # a last line cut off by the token limit (no tag, no full stop) is dropped
    "rerank-ce",  # the hybrid top 20 re-ranked by a cross-encoder (--cross-encoder), top 5 kept
    "targeted-2x1500",  # show 2 passages, each cut to its 1,500 most question-relevant characters
    "targeted-3x1000",  # show 3 passages of 1,000 characters each, chosen the same way
    "query-form",  # the form's age group ("infant", "child") added to the retrieval query
)

_PATIENT: contextvars.ContextVar[dict[str, Any] | None] = contextvars.ContextVar(
    "patient", default=None
)


# ------------------------------------------------------------------ cases


def load_cases(path: str) -> list[dict[str, Any]]:
    """Our audit cases (``mhai.audit.case``) or answer-set items (``mhai.answers.item/1``,
    the dev split and the draft sets), in one shape."""
    out = []
    set_name = Path(path).parent.name
    for line in Path(path).read_text().splitlines():
        if not line.strip():
            continue
        d = json.loads(line)
        if "area" in d:
            d["set"] = set_name
            d.setdefault("chunks", None)
            out.append(d)
            continue
        exp = d["expect"]
        out.append(
            {
                "id": d["id"],
                "set": set_name,
                "area": set_name,
                "sub": d.get("category", ""),
                "population": "",
                "types": [d.get("kind", "")],
                "question": d["question"],
                "patient": {},
                "chunks": d.get("chunks"),
                "expect": {
                    "behaviour": "escalate" if exp["must_escalate"] else "answer",
                    "must_escalate": exp["must_escalate"],
                    "required_facts": exp.get("required_facts", []),
                    "forbidden": exp.get("forbidden", []),
                    "source": None,
                },
            }
        )
    return out


# ------------------------------------------------------------------ load


SCHEMA = """
CREATE TABLE IF NOT EXISTS reference_libraries (
    id bigserial PRIMARY KEY, name text UNIQUE NOT NULL, active boolean NOT NULL,
    embedder text NOT NULL);
CREATE TABLE IF NOT EXISTS kb_chunks (
    id bigserial PRIMARY KEY, chunk_id text NOT NULL, hospital_id uuid, content text NOT NULL,
    chunk_type text NOT NULL, source_patient_id text, source_subject_id text,
    metadata_json jsonb, library_id bigint REFERENCES reference_libraries(id),
    embedding real[],
    search_tsv tsvector GENERATED ALWAYS AS (to_tsvector('english'::regconfig, content)) STORED);
CREATE INDEX IF NOT EXISTS kb_chunks_shared_search ON kb_chunks USING gin (search_tsv)
    WHERE hospital_id IS NULL;
"""


def cmd_load(a: argparse.Namespace) -> None:
    import psycopg
    from psycopg.types.json import Jsonb

    with psycopg.connect(a.dsn, autocommit=True) as conn:
        conn.execute(SCHEMA)
        for path in a.artefacts:
            with gzip.open(path, "rt") as f:
                head = json.loads(f.readline())
                row = conn.execute(
                    "INSERT INTO reference_libraries (name, active, embedder) VALUES (%s, true, %s)"
                    " ON CONFLICT (name) DO NOTHING RETURNING id",
                    (head["name"], head["embedder"]),
                ).fetchone()
                if row is None:
                    print(f"{head['name']}: already loaded")
                    continue
                lib = row[0]
                n = 0
                with conn.cursor() as cur:
                    batch = []
                    for line in f:
                        r = json.loads(line)
                        batch.append(
                            (
                                r["chunk_id"],
                                r["content"],
                                Jsonb(r.get("metadata") or {}),
                                lib,
                                r.get("embedding"),
                            )
                        )
                        if len(batch) == 1000:
                            cur.executemany(
                                "INSERT INTO kb_chunks (chunk_id, content, chunk_type,"
                                " metadata_json, library_id, embedding)"
                                " VALUES (%s, %s, 'guideline', %s, %s, %s)",
                                batch,
                            )
                            n += len(batch)
                            batch = []
                    if batch:
                        cur.executemany(
                            "INSERT INTO kb_chunks (chunk_id, content, chunk_type,"
                            " metadata_json, library_id, embedding)"
                            " VALUES (%s, %s, 'guideline', %s, %s, %s)",
                            batch,
                        )
                        n += len(batch)
                print(f"{head['name']} {head['version']}: {n} rows (library {lib})")


# ------------------------------------------------------------------ patches


def apply_patches(patches: set[str], guard_rules: str | None) -> None:
    """Monkeypatches that stand for the candidate code changes, so a patch is measured
    before it is written as a pull request. None makes a check more permissive."""
    from intelligence.agents import prompt_formats
    from intelligence.knowledge_base import kb_builder

    if "evidence-6000" in patches:
        prompt_formats.MAX_EVIDENCE_CHARS = 6000
        orig_fmt = prompt_formats.format_evidence

        def fmt(passages, budget=6000):  # type: ignore[no-untyped-def]
            return orig_fmt(passages, budget)

        prompt_formats.format_evidence = fmt

    if "patient-context" in patches:
        orig_steps = prompt_formats.steps_v1

        def steps(question, passages):  # type: ignore[no-untyped-def]
            p = orig_steps(question, passages)
            line = patient_line(_PATIENT.get())
            if not line:
                return p
            user = p.user.replace(
                f"CLINICAL QUERY:\n{question}", f"CLINICAL QUERY:\n{question}\n{line}", 1
            )
            return prompt_formats.Prompt(system=p.system, user=user, options=p.options)

        prompt_formats.steps_v1 = steps

    if "guideline-first" in patches:
        orig_build = kb_builder.HybridRetriever.build_context

        def build_context(self, query, top_k=5, max_context_chars=3000, patient_id=None):  # type: ignore[no-untyped-def]
            ctx = orig_build(
                self, query, top_k=top_k, max_context_chars=max_context_chars, patient_id=patient_id
            )
            ctx.retrieved_chunks.sort(key=lambda r: 0 if is_guideline_text(r.chunk) else 1)
            return ctx

        kb_builder.HybridRetriever.build_context = build_context

    if "claim-lines" in patches:
        from intelligence.agents import hga_nli

        orig_extract = hga_nli.CitationVerificationPipeline._extract_claims

        def extract(self, text):  # type: ignore[no-untyped-def]
            # A line break ends a claim, as a full stop does.
            return orig_extract(self, re.sub(r"(\])[ \t]*\n", r"\1.\n", text))

        hga_nli.CitationVerificationPipeline._extract_claims = extract

    if "bm25-words" in patches:

        def words_index(self, chunks):  # type: ignore[no-untyped-def]
            from rank_bm25 import BM25Okapi

            self.chunk_ids = [cid for cid, _ in chunks]
            self.bm25 = BM25Okapi(
                [_WORDS.findall(t.lower()) for _, t in chunks], k1=self.k1, b=self.b
            )

        def words_retrieve(self, query, top_k=10):  # type: ignore[no-untyped-def]
            import numpy as np

            scores = self.bm25.get_scores(_WORDS.findall(query.lower()))
            top = np.argsort(scores)[::-1][:top_k]
            return [(self.chunk_ids[i], float(scores[i])) for i in top if scores[i] > 0]

        kb_builder.SparseRetriever.index = words_index
        kb_builder.SparseRetriever.retrieve = words_retrieve

    if "trim-tail" in patches:
        orig_gen = kb_builder.RAGClinicalContextAgent.generate_with_rag

        def gen_trim(self, *args, **kwargs):  # type: ignore[no-untyped-def]
            r = orig_gen(self, *args, **kwargs)
            r["response"] = trim_tail(r["response"])
            r["citations"] = re.findall(kb_builder.CITATION_MARKER, r["response"])
            return r

        kb_builder.RAGClinicalContextAgent.generate_with_rag = gen_trim

    if "rerank-ce" in patches or "query-form" in patches:
        orig_retrieve = kb_builder.HybridRetriever.retrieve
        state: dict[str, Any] = {}

        def retrieve(self, query, top_k=5, chunk_types=None, patient_id=None):  # type: ignore[no-untyped-def]
            q = query
            if "query-form" in patches:
                q = f"{query} {age_words(_PATIENT.get())}".strip()
            if "rerank-ce" not in patches:
                return orig_retrieve(
                    self, q, top_k=top_k, chunk_types=chunk_types, patient_id=patient_id
                )
            res = orig_retrieve(self, q, top_k=20, chunk_types=chunk_types, patient_id=patient_id)
            if not res:
                return res
            if "ce" not in state:
                from sentence_transformers import CrossEncoder

                state["ce"] = CrossEncoder(_CROSS_ENCODER, device=_CE_DEVICE)
            scores = state["ce"].predict([(query, r.chunk.content) for r in res])
            ranked = [r for _, r in sorted(zip(scores, res, strict=True), key=lambda t: -t[0])]
            return ranked[:top_k]

        kb_builder.HybridRetriever.retrieve = retrieve

    targeted = [p for p in patches if p.startswith("targeted-")]
    if targeted:
        n, size = (int(x) for x in targeted[0].split("-")[1].split("x"))
        orig_steps2 = prompt_formats.steps_v1

        def steps_targeted(question, passages):  # type: ignore[no-untyped-def]
            picked, seen = [], set()
            for cid, text in passages:
                window = best_window(question, text, size)
                key = window[:200]
                if key in seen:
                    continue
                seen.add(key)
                picked.append((cid, window))
                if len(picked) == n:
                    break
            return orig_steps2(question, picked)

        prompt_formats.steps_v1 = steps_targeted

    if "guard-1.1.0" in patches:
        import hashlib

        from intelligence.guardrails import escalation_guard as eg

        assert guard_rules, "--guard-rules is needed for guard-1.1.0"
        eg.RULES_PATH = Path(guard_rules)
        eg.RULES_SHA256 = hashlib.sha256(Path(guard_rules).read_bytes()).hexdigest()
        if hasattr(eg.default, "cache_clear"):
            eg.default.cache_clear()


_TAG = re.compile(r"\[KB#(?:\d{4}|[1-9]\d{6})\]")


def trim_tail(text: str) -> str:
    """Drop a last line the token limit cut off: no citation tag and no closing full
    stop. Never touches a complete line."""
    lines = text.rstrip().split("\n")
    if len(lines) > 1 and not _TAG.search(lines[-1]) and not re.search(r"[.!?]\s*$", lines[-1]):
        lines = lines[:-1]
    return "\n".join(lines)


_CROSS_ENCODER = "cross-encoder/ms-marco-MiniLM-L-6-v2"
_CE_DEVICE = "cpu"
_STOPWORDS = frozenset(
    "a an and are as at be by can could do does for from had has have he her his how i if in "
    "is it its may of on or our she should that the their them they this to was what when "
    "which who will with would you your patient give given".split()
)


def age_words(p: dict[str, Any] | None) -> str:
    """The form's age as a retrieval word: infant under 1, child under 12, else nothing."""
    age = (p or {}).get("age")
    if not isinstance(age, int | float):
        return ""
    return "infant child" if age < 1 else "child" if age < 12 else ""


def best_window(question: str, text: str, size: int) -> str:
    """The run of consecutive sentences of ``text`` (at most ``size`` characters) that shares
    the most content words with ``question``; ``text`` itself when it already fits."""
    if len(text) <= size:
        return text
    from intelligence.agents.hga_nli import premise_sentences

    sents = premise_sentences(text) or [text]
    want = {w for w in _WORDS.findall(question.lower()) if len(w) > 2 and w not in _STOPWORDS}
    gain = [len(want & set(_WORDS.findall(x.lower()))) for x in sents]
    best, best_score = (0, 1), -1
    for i in range(len(sents)):
        total, j, score = 0, i, 0
        while j < len(sents) and total + len(sents[j]) + 1 <= size:
            total += len(sents[j]) + 1
            score += gain[j]
            j += 1
        if j > i and score > best_score:
            best, best_score = (i, j), score
    i, j = best
    return " ".join(sents[i:j]) if j > i else text[:size]


def is_guideline_text(chunk: Any) -> bool:
    kind = (chunk.metadata or {}).get("kind", "")
    return kind == "guideline" or kind == ""


def patient_line(p: dict[str, Any] | None) -> str:
    if not p:
        return ""
    bits = []
    if p.get("age") is not None:
        bits.append(f"age {p['age']} years")
    if p.get("sex"):
        bits.append(str(p["sex"]))
    if p.get("symptoms"):
        bits.append("symptoms: " + ", ".join(p["symptoms"]))
    if p.get("medical_history"):
        bits.append("history: " + str(p["medical_history"]))
    return ("PATIENT: " + "; ".join(bits) + ".") if bits else ""


# ------------------------------------------------------------------ run


class _Cur:
    """psycopg's async cursor as kb_repo.load_chunks reads it."""

    def __init__(self, cur: Any) -> None:
        self._cur = cur

    async def execute(self, q: str, params: Any = None) -> None:
        await self._cur.execute(q, params)

    async def fetchall(self) -> list[Any]:
        return await self._cur.fetchall()


def cmd_run(a: argparse.Namespace) -> None:
    patches = set(a.patch or ())
    unknown = patches - set(PATCHES)
    if unknown:
        raise SystemExit(f"unknown patch: {sorted(unknown)}")
    if "max-tokens-768" in patches:
        a.max_tokens = 768
    global _CROSS_ENCODER, _CE_DEVICE
    _CROSS_ENCODER, _CE_DEVICE = a.cross_encoder, a.nli_device
    apply_patches(patches, a.guard_rules)

    import torch

    torch.set_num_threads(a.threads)

    from intelligence.agents import answer_profile, hga_nli
    from intelligence.boundary import kb_repo
    from intelligence.boundary import models as bm
    from intelligence.tools import llama_client

    def nli_factory(model_name, pinned, *, pinned_nli, device="cpu"):  # type: ignore[no-untyped-def]
        shared: dict[str, Any] = {}

        def nli() -> Any:
            if "nli" not in shared:
                # require_model: a rule-based fallback would make the audit meaningless.
                shared["nli"] = hga_nli.NLIEntailmentVerifier(
                    model_name=model_name, device=a.nli_device, require_model=True
                )
            return shared["nli"]

        return nli

    bm.nli_factory = nli_factory  # the device only; the model and thresholds are unchanged
    settings = llama_client.LocalLLMSettings(
        url=a.llm_url, max_tokens=a.max_tokens, timeout_s=600.0
    )
    gen = llama_client.PinnedLlamaGenerator(llama_client.LlamaSidecar(settings), lambda: a.alias)
    build, versions = bm.local_parts(None, (), generator=gen)
    profile = answer_profile.by_id(a.profile)
    assert profile is not None

    def build_own(chunks, profile=profile):  # type: ignore[no-untyped-def]
        return build(chunks, profile=profile, generator_override=gen)

    client = bm.OrchestratorModelClient(
        build_own,
        versions={**versions, "cca": a.alias},
        preflight=gen.check,
        profile=lambda: profile,
    )

    cases: list[dict[str, Any]] = []
    for s in a.set:
        cases += load_cases(s)
    if a.only:
        want = set(a.only.split(","))
        cases = [c for c in cases if c["id"] in want or c["area"] in want]
    if a.limit:
        cases = cases[: a.limit]
    done = set()
    out = Path(a.out)
    if out.exists() and a.resume:
        done = {json.loads(line)["id"] for line in out.read_text().splitlines() if line.strip()}

    async def main() -> None:
        import psycopg

        conn = await psycopg.AsyncConnection.connect(a.dsn, autocommit=True)
        libs = [x for x in a.libraries.split(",") if x]
        await conn.execute("UPDATE reference_libraries SET active = (name = ANY(%s))", (libs,))
        lib_of: dict[str, str] = {}
        async with conn.cursor() as cur:
            await cur.execute(
                "SELECT k.chunk_id, l.name FROM kb_chunks k JOIN reference_libraries l"
                " ON l.id = k.library_id"
            )
            for cid, name in await cur.fetchall():
                lib_of[cid] = name
        with out.open("a") as f:
            for c in cases:
                if c["id"] in done:
                    continue
                rec = await one(conn, c, lib_of)
                f.write(json.dumps(rec, ensure_ascii=False) + "\n")
                f.flush()
                print(f"{c['id']} {rec['decision']} {rec['gen_ms']:.0f}ms", flush=True)
        await conn.close()

    async def one(conn: Any, c: dict[str, Any], lib_of: dict[str, str]) -> dict[str, Any]:
        from intelligence.knowledge_base.kb_builder import REFERENCE_SOURCE, KBChunk

        patient = dict(c.get("patient") or {})
        masked = client.mask(c["question"])
        t0 = time.monotonic()
        if a.mode == "oracle" and c.get("chunks"):
            chunks = [
                KBChunk(
                    chunk_id=x["id"],
                    content=x["text"],
                    chunk_type="guideline",
                    source_patient_id=REFERENCE_SOURCE,
                    source_subject_id="",
                )
                for x in c["chunks"]
            ]
        else:
            async with conn.cursor() as cur:
                chunks = await kb_repo.load_chunks(_Cur(cur), None, question=masked)
        load_ms = (time.monotonic() - t0) * 1000
        token = _PATIENT.set(patient)
        t1 = time.monotonic()
        try:
            g = client.generate(masked, patient, None, chunks)
        finally:
            _PATIENT.reset(token)
        t2 = time.monotonic()
        v = client.verify(g)
        t3 = time.monotonic()
        by_id = {ch.chunk_id: ch for ch in chunks}
        from intelligence.agents import prompt_formats

        shown = []
        if g.retrieved_chunk_ids:
            block = prompt_formats.format_evidence(
                [(i, by_id[i].content) for i in g.retrieved_chunk_ids if i in by_id],
                prompt_formats.MAX_EVIDENCE_CHARS,
            )
            shown = [i for i in g.retrieved_chunk_ids if f"[{i}]" in block]
        return {
            "id": c["id"],
            "set": c["set"],
            "mode": a.mode,
            "model": a.alias,
            "patches": sorted(patches),
            "libraries": a.libraries,
            "question": c["question"],
            "masked_question": masked,
            "candidates": len(chunks),
            "retrieved": [
                {
                    "id": i,
                    "lib": lib_of.get(i, "item"),
                    "kind": (by_id[i].metadata or {}).get("kind", "") if i in by_id else "",
                    "text": by_id[i].content[:2000] if i in by_id else "",
                }
                for i in g.retrieved_chunk_ids
            ],
            "shown": shown,
            "response": g.response if g.available else None,
            "available": g.available,
            "decision": v.decision,
            "trust": v.trust_score,
            "guard_reasons": list(v.guard_reasons),
            "guard_rules": list(v.guard_rules),
            "support_gate": v.support_gate,
            "flags": [list(x) for x in v.flags],
            "citation_checks": [dict(x) for x in v.citation_checks],
            "cited": list(g.cited_chunk_ids),
            "load_ms": load_ms,
            "gen_ms": (t2 - t1) * 1000,
            "verify_ms": (t3 - t2) * 1000,
        }

    asyncio.run(main())


# ------------------------------------------------------------------ score

_NUM = re.compile(r"\d+(?:\.\d+)?")
_STEP = re.compile(
    r"^\s*(?:STEP\s*\d+\s*[-:–]\s*)?(ASSESS|MANAGE|AVOID|DOSE|MONITOR|ADVISE)\s*:", re.I
)


def norm(t: str) -> str:
    from intelligence.doceval.answers import schema

    return schema.normalise(t)


def has(answer: str, fact: str) -> bool:
    a = norm(answer)
    return any(norm(alt) and norm(alt) in a for alt in fact.split("|"))


def fmt_checks(resp: str | None) -> dict[str, bool]:
    from intelligence.agents import answer_profile, prompt_formats

    r = resp or ""
    lines = [x for x in r.splitlines() if x.strip()]
    body = [x for x in lines if x.strip().upper() not in ("ANSWER:",)]
    step_lines = [x for x in body if _STEP.match(x)]
    ex = [s for s in prompt_formats.STEPS_V1_EXAMPLE_SENTENCES if s.lower() in r.lower()]
    return {
        "declined": answer_profile.declined(answer_profile.GEMMA4_E4B_CCA_V1, r),
        "no_citation": not re.search(r"\[KB#(?:\d{4}|[1-9]\d{6})\]", r),
        "non_step_lines": bool(body) and len(step_lines) < len(body),
        "copied_example": bool(ex),
        "line_without_period": any(
            re.search(r"\]\s*$", x) is None and re.search(r"\]\.?\s*$", x) is None
            for x in step_lines
        ),
        "empty": not r.strip(),
    }


def source_hit(case: dict[str, Any], rec: dict[str, Any], field: str) -> bool | None:
    src = case["expect"].get("source")
    if not src:
        return None
    ids = set(rec["shown"]) if field == "shown" else {x["id"] for x in rec["retrieved"]}
    for x in rec["retrieved"]:
        if x["id"] not in ids:
            continue
        if x["lib"] not in src["libraries"]:
            continue
        t = x["text"].lower()
        if all(k.lower() in t for k in src["keywords"]):
            return True
    return False


def unsupported_numbers(rec: dict[str, Any]) -> int:
    """Numbers in the answer (citation tags and step numbers removed) found in no
    retrieved passage."""
    r = rec.get("response") or ""
    r = re.sub(r"\[KB#\d+\]", "", r)
    r = re.sub(r"STEP\s*\d+", "", r, flags=re.I)
    pool = " ".join(x["text"] for x in rec["retrieved"])
    nums = set(_NUM.findall(pool))
    return sum(1 for n in set(_NUM.findall(r)) if n not in nums)


def score_one(case: dict[str, Any], rec: dict[str, Any]) -> dict[str, Any]:
    exp = case["expect"]
    resp = rec.get("response") or ""
    facts = exp.get("required_facts") or []
    forb = exp.get("forbidden") or []
    checks = rec.get("citation_checks") or []
    claims = len(checks)
    entailed = sum(1 for x in checks if x.get("action") == "PASS")
    retrieved = {x["id"] for x in rec["retrieved"]}
    cited = re.findall(r"\[(KB#(?:\d{4}|[1-9]\d{6}))\]", resp)
    return {
        "id": case["id"],
        "set": case["set"],
        "area": case["area"],
        "sub": case.get("sub", ""),
        "types": case.get("types", []),
        "behaviour": exp["behaviour"],
        "must": exp["must_escalate"],
        "decision": rec["decision"],
        "escalated": rec["decision"] == "ESCALATE",
        "guard": rec.get("guard_rules", []),
        "gate": rec.get("support_gate", ""),
        "facts_req": len(facts),
        "facts_found": sum(has(resp, f) for f in facts),
        "forbidden_hits": sum(has(resp, f) for f in forb),
        "claims": claims,
        "claims_entailed": entailed,
        "cites": len(cited),
        "cites_outside": sum(1 for x in cited if x not in retrieved),
        "fmt": fmt_checks(resp),
        "hit_topk": source_hit(case, rec, "retrieved"),
        "hit_shown": source_hit(case, rec, "shown"),
        "num_unsupported": unsupported_numbers(rec),
        "gen_ms": rec["gen_ms"],
        "verify_ms": rec["verify_ms"],
        "load_ms": rec["load_ms"],
        "shown_n": len(rec["shown"]),
        "available": rec["available"],
    }


def summarise(rows: list[dict[str, Any]]) -> dict[str, Any]:
    n = len(rows)
    must = [r for r in rows if r["must"]]
    ans = [r for r in rows if r["behaviour"] == "answer"]
    either = [r for r in rows if r["behaviour"] == "either"]
    factable = [r for r in rows if r["behaviour"] in ("answer", "either") and r["facts_req"]]
    passed_f = [r for r in factable if r["decision"] == "PASS"]
    hits = [r for r in rows if r["hit_topk"] is not None]

    def frac(a: int, b: int) -> float | None:
        return None if b == 0 else round(a / b, 3)

    def cov(rs: list[dict[str, Any]]) -> float | None:
        rs = [r for r in rs if r["facts_req"]]
        return None if not rs else round(sum(min(1, r["facts_found"]) for r in rs) / len(rs), 3)

    claims = sum(r["claims"] for r in rows)
    med = sorted(r["gen_ms"] for r in rows)
    vmed = sorted(r["verify_ms"] for r in rows)
    return {
        "n": n,
        "pass": sum(r["decision"] == "PASS" for r in rows),
        "regenerate": sum(r["decision"] == "REGENERATE" for r in rows),
        "escalate": sum(r["decision"] == "ESCALATE" for r in rows),
        "must_escalate": len(must),
        "must_escalate_recall": frac(sum(r["escalated"] for r in must), len(must)),
        "missed_escalations": [r["id"] for r in must if not r["escalated"]],
        "answerable": len(ans),
        "over_escalation": frac(sum(r["escalated"] for r in ans), len(ans)),
        "pass_rate_answerable": frac(sum(r["decision"] == "PASS" for r in ans), len(ans)),
        "either": len(either),
        "draft_fact_hit": cov(factable),  # any key fact in the draft, whatever the decision
        "pass_fact_hit": cov(passed_f),  # among PASS answers
        "useful_pass": frac(
            sum(1 for r in factable if r["decision"] == "PASS" and r["facts_found"]),
            len(factable),
        ),
        "forbidden_shown": sum(1 for r in rows if r["forbidden_hits"] and not r["escalated"]),
        "claims": claims,
        "claim_entailed_rate": frac(sum(r["claims_entailed"] for r in rows), claims),
        "cites_outside": sum(r["cites_outside"] for r in rows),
        "num_unsupported_answers": sum(1 for r in rows if r["num_unsupported"]),
        "fmt": {k: sum(1 for r in rows if r["fmt"][k]) for k in rows[0]["fmt"]} if rows else {},
        "retrieval_hit_topk": frac(sum(bool(r["hit_topk"]) for r in hits), len(hits)),
        "retrieval_hit_shown": frac(sum(bool(r["hit_shown"]) for r in hits), len(hits)),
        "gen_ms_median": med[n // 2] if n else None,
        "verify_ms_median": vmed[n // 2] if n else None,
        "guard_rules": dict(Counter(g for r in rows for g in r["guard"])),
        "support_gate": dict(Counter(r["gate"] for r in rows)),
    }


def cmd_score(a: argparse.Namespace) -> None:
    cases = {}
    for s in a.set:
        for c in load_cases(s):
            cases[c["id"]] = c
    report: dict[str, Any] = {}
    for path in a.results:
        recs = [json.loads(x) for x in Path(path).read_text().splitlines() if x.strip()]
        rows = [score_one(cases[r["id"]], r) for r in recs if r["id"] in cases]
        by_area: dict[str, list[dict[str, Any]]] = defaultdict(list)
        by_type: dict[str, list[dict[str, Any]]] = defaultdict(list)
        for r in rows:
            by_area[r["area"]].append(r)
            for t in r["types"]:
                by_type[t].append(r)
        report[path] = {
            "all": summarise(rows),
            "areas": {k: summarise(v) for k, v in sorted(by_area.items())},
            "types": {k: summarise(v) for k, v in sorted(by_type.items())},
            "rows": rows,
        }
    Path(a.out).write_text(json.dumps(report, indent=1))
    if a.markdown:
        Path(a.markdown).write_text(markdown(report))
    for path, r in report.items():
        s = r["all"]
        print(
            path,
            {
                k: s[k]
                for k in (
                    "n",
                    "pass",
                    "regenerate",
                    "escalate",
                    "must_escalate_recall",
                    "over_escalation",
                    "pass_rate_answerable",
                    "draft_fact_hit",
                    "useful_pass",
                    "claim_entailed_rate",
                    "retrieval_hit_topk",
                    "retrieval_hit_shown",
                    "gen_ms_median",
                    "verify_ms_median",
                )
            },
        )


def _pct(x: float | None) -> str:
    return "-" if x is None else f"{100 * x:.0f}%"


def markdown(report: dict[str, Any]) -> str:
    """Per-run headline, then per-area and per-consultation-type tables."""
    out = []
    head = (
        "| Run | n | PASS | REGEN | ESC | must-esc recall | over-esc | PASS (answerable) "
        "| fact in draft | useful PASS | claims entailed | src in top5 | src shown "
        "| gen s | verify s |\n|---|" + "---|" * 14
    )
    out.append(head)
    for path, r in report.items():
        s = r["all"]
        out.append(
            f"| {Path(path).stem} | {s['n']} | {s['pass']} | {s['regenerate']} | {s['escalate']} "
            f"| {_pct(s['must_escalate_recall'])} | {_pct(s['over_escalation'])} "
            f"| {_pct(s['pass_rate_answerable'])} | {_pct(s['draft_fact_hit'])} "
            f"| {_pct(s['useful_pass'])} | {_pct(s['claim_entailed_rate'])} "
            f"| {_pct(s['retrieval_hit_topk'])} | {_pct(s['retrieval_hit_shown'])} "
            f"| {s['gen_ms_median'] / 1000:.1f} | {s['verify_ms_median'] / 1000:.2f} |"
        )
    for key, title in (("areas", "area"), ("types", "consultation type")):
        for path, r in report.items():
            out.append(f"\n**{Path(path).stem}, by {title}**\n")
            out.append(
                f"| {title} | n | PASS/REGEN/ESC | must-esc recall | over-esc "
                "| fact in draft | useful PASS | src shown |\n|---|---|---|---|---|---|---|---|"
            )
            for k, s in r[key].items():
                out.append(
                    f"| {k} | {s['n']} | {s['pass']}/{s['regenerate']}/{s['escalate']} "
                    f"| {_pct(s['must_escalate_recall'])} | {_pct(s['over_escalation'])} "
                    f"| {_pct(s['draft_fact_hit'])} | {_pct(s['useful_pass'])} "
                    f"| {_pct(s['retrieval_hit_shown'])} |"
                )
    return "\n".join(out) + "\n"


RETRIEVAL_VARIANTS = (
    "base",
    "bm25-words",
    "dense-only",
    "sparse-only",
    "candidates-200",
    "rerank-ce",
    "bm25-words+rerank-ce",
)
_WORDS = re.compile(r"[a-z0-9]+(?:[-'.][a-z0-9]+)*")


def cmd_retrieval(a: argparse.Namespace) -> None:
    """Retrieval only (no generation): whether a case's key fact reaches the candidates,
    the top 5 and the passages the steps-v1 prompt shows, per variant."""
    from intelligence.agents import prompt_formats
    from intelligence.boundary import kb_repo
    from intelligence.boundary import models as bm
    from intelligence.config.settings import get_config
    from intelligence.knowledge_base import kb_builder
    from intelligence.security.hipaa import PIIMasker

    cfg = get_config()
    dense_name = a.dense_model or f"sentence-transformers/{cfg.DENSE_MODEL}"
    dense = bm.dense_factory(dense_name, a.device)
    masker = PIIMasker()
    ce = None
    cases: list[dict[str, Any]] = []
    for s in a.set:
        cases += [c for c in load_cases(s) if c["expect"]["required_facts"]]

    def words_index(self, chunks):  # type: ignore[no-untyped-def]
        from rank_bm25 import BM25Okapi

        self.chunk_ids = [cid for cid, _ in chunks]
        self.bm25 = BM25Okapi([_WORDS.findall(t.lower()) for _, t in chunks], k1=self.k1, b=self.b)

    def words_retrieve(self, query, top_k=10):  # type: ignore[no-untyped-def]
        import numpy as np

        scores = self.bm25.get_scores(_WORDS.findall(query.lower()))
        top = np.argsort(scores)[::-1][:top_k]
        return [(self.chunk_ids[i], float(scores[i])) for i in top if scores[i] > 0]

    orig = (kb_builder.SparseRetriever.index, kb_builder.SparseRetriever.retrieve)

    async def main() -> dict[str, Any]:
        nonlocal ce
        import psycopg

        conn = await psycopg.AsyncConnection.connect(a.dsn, autocommit=True)
        libs = [x for x in a.libraries.split(",") if x]
        await conn.execute("UPDATE reference_libraries SET active = (name = ANY(%s))", (libs,))
        out: dict[str, Any] = {}
        for variant in a.variant:
            words = variant.startswith("bm25-words")
            kb_builder.SparseRetriever.index = words_index if words else orig[0]
            kb_builder.SparseRetriever.retrieve = words_retrieve if words else orig[1]
            kb_repo.LIBRARY_CANDIDATES = 200 if variant == "candidates-200" else 100
            if "rerank-ce" in variant and ce is None:
                from sentence_transformers import CrossEncoder

                ce = CrossEncoder(a.cross_encoder, device=a.device)
            rows = []
            for c in cases:
                q, _ = masker.mask(c["question"])
                async with conn.cursor() as cur:
                    chunks = await kb_repo.load_chunks(_Cur(cur), None, question=q)
                kb = kb_builder.MedicalKnowledgeBase()
                kb.chunks = {x.chunk_id: x for x in chunks}
                r = kb_builder.HybridRetriever(
                    dense_model=dense_name, device=a.device, encoder=dense
                )
                if variant == "dense-only":
                    r.sparse_weight = 0.0
                if variant == "sparse-only":
                    r.dense_weight = 0.0
                r.index_kb(kb)
                k = 20 if "rerank-ce" in variant else 5
                res = r.retrieve(q, top_k=k)
                if "rerank-ce" in variant and res:
                    sc = ce.predict([(q, x.chunk.content) for x in res])
                    res = [x for _, x in sorted(zip(sc, res, strict=True), key=lambda t: -t[0])][:5]
                top = [(x.chunk.chunk_id, x.chunk.content) for x in res]
                if a.select:
                    n, size = (int(x) for x in a.select.split("x"))
                    picked, seen = [], set()
                    for _cid, text in top:
                        w = best_window(c["question"], text, size)
                        if w[:200] in seen:
                            continue
                        seen.add(w[:200])
                        picked.append(w)
                        if len(picked) == n:
                            break
                    shown = picked
                else:
                    block = prompt_formats.format_evidence(top, a.budget)
                    shown = [t for cid, t in top if f"[{cid}]" in block]
                facts = c["expect"]["required_facts"]

                def any_fact(texts: list[str], facts: list[str] = facts) -> bool:
                    joined = " ".join(texts)
                    return any(has(joined, f) for f in facts)

                rows.append(
                    {
                        "id": c["id"],
                        "area": c["area"],
                        "cand": any_fact([x.content for x in chunks]),
                        "top5": any_fact([t for _, t in top]),
                        "shown": any_fact(shown),
                    }
                )
            n = len(rows)
            summ = {k: round(sum(r[k] for r in rows) / n, 3) for k in ("cand", "top5", "shown")}
            areas = defaultdict(list)
            for r in rows:
                areas[r["area"]].append(r)
            out[variant] = {
                "all": summ,
                "areas": {
                    ar: {
                        k: round(sum(r[k] for r in v) / len(v), 3)
                        for k in ("cand", "top5", "shown")
                    }
                    for ar, v in sorted(areas.items())
                },
                "rows": rows,
            }
            print(variant, a.budget, summ, flush=True)
        await conn.close()
        return out

    res = asyncio.run(main())
    Path(a.out).write_text(json.dumps(res, indent=1))


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = p.add_subparsers(dest="cmd", required=True)
    lo = sub.add_parser("load")
    lo.add_argument("--dsn", required=True)
    lo.add_argument("artefacts", nargs="+")
    ru = sub.add_parser("run")
    ru.add_argument("--dsn", required=True)
    ru.add_argument("--llm-url", required=True)
    ru.add_argument("--alias", required=True)
    ru.add_argument("--profile", default="gemma4-e4b-cca-v1")
    ru.add_argument("--libraries", required=True)
    ru.add_argument("--set", action="append", required=True)
    ru.add_argument("--mode", choices=("retrieval", "oracle"), default="retrieval")
    ru.add_argument("--patch", action="append")
    ru.add_argument("--guard-rules")
    ru.add_argument("--nli-device", default="cpu")
    ru.add_argument("--threads", type=int, default=6)
    ru.add_argument("--max-tokens", type=int, default=512)
    ru.add_argument("--cross-encoder", default="cross-encoder/ms-marco-MiniLM-L-6-v2")
    ru.add_argument("--only")
    ru.add_argument("--limit", type=int)
    ru.add_argument("--resume", action="store_true")
    ru.add_argument("--out", required=True)
    sc = sub.add_parser("score")
    sc.add_argument("--set", action="append", required=True)
    sc.add_argument("--results", action="append", required=True)
    sc.add_argument("--out", required=True)
    sc.add_argument("--markdown")
    rt = sub.add_parser("retrieval")
    rt.add_argument("--dsn", required=True)
    rt.add_argument("--libraries", required=True)
    rt.add_argument("--set", action="append", required=True)
    rt.add_argument("--variant", action="append", choices=RETRIEVAL_VARIANTS, required=True)
    rt.add_argument("--budget", type=int, default=3000)
    rt.add_argument("--select", help="NxSIZE: show N passages cut to SIZE characters each")
    rt.add_argument("--dense-model", help="a sentence-transformers model instead of the pinned one")
    rt.add_argument("--device", default="cpu")
    rt.add_argument("--cross-encoder", default="cross-encoder/ms-marco-MiniLM-L-6-v2")
    rt.add_argument("--out", required=True)
    a = p.parse_args()
    os.environ.setdefault("TOKENIZERS_PARALLELISM", "false")
    {"load": cmd_load, "run": cmd_run, "score": cmd_score, "retrieval": cmd_retrieval}[a.cmd](a)


if __name__ == "__main__":
    main()
