"""Field-level evaluation of the notes parser (design 2026-12-08 §10).

    uv run python -m intelligence.notes.evaluate            # the report, as JSON
    uv run python -m intelligence.notes.evaluate --cases    # with every case's misses

Each case is masked with the worker's PIIMasker first (as in the worker), then parsed.
Measures per field: precision, recall and exact match; the four critical error counts
(invented, negation, wrong number, leak); unread-abbreviation recall; "nothing silently
dropped" (expected text in "Other notes"); the parser's time per case.
"""

from __future__ import annotations

import argparse
import json
import math
import time
from collections.abc import Iterable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from intelligence.notes import parser

CASES_DIR = Path(__file__).resolve().parents[2] / "eval" / "notes"
SCALARS = ("age", "sex", "pregnancy", "question")
LISTS = ("complaints", "tests", "history", "medications", "negatives")

GATES = {
    "critical": 0,
    "precision": 0.97,
    "recall": 0.85,
    "unread_recall": 0.95,
    "p95_ms": 100.0,
}


@dataclass
class Count:
    tp: int = 0
    fp: int = 0
    fn: int = 0

    @property
    def precision(self) -> float:
        return 1.0 if self.tp + self.fp == 0 else self.tp / (self.tp + self.fp)

    @property
    def recall(self) -> float:
        return 1.0 if self.tp + self.fn == 0 else self.tp / (self.tp + self.fn)


@dataclass
class Report:
    cases: int = 0
    fields: dict[str, Count] = field(default_factory=dict)
    invented: int = 0
    negation: int = 0
    wrong_number: int = 0
    leak: int = 0
    unread: Count = field(default_factory=Count)
    dropped_kept: Count = field(default_factory=Count)
    times_ms: list[float] = field(default_factory=list)
    misses: list[dict[str, Any]] = field(default_factory=list)

    def count(self, name: str) -> Count:
        return self.fields.setdefault(name, Count())

    @property
    def critical(self) -> int:
        return self.invented + self.negation + self.wrong_number + self.leak

    def overall(self) -> Count:
        c = Count()
        for v in self.fields.values():
            c.tp, c.fp, c.fn = c.tp + v.tp, c.fp + v.fp, c.fn + v.fn
        return c

    def p95_ms(self) -> float:
        if not self.times_ms:
            return 0.0
        xs = sorted(self.times_ms)
        return xs[min(len(xs) - 1, math.ceil(0.95 * len(xs)) - 1)]

    def gates(self) -> dict[str, bool]:
        return {
            "critical": self.critical <= GATES["critical"],
            "precision": all(c.precision >= GATES["precision"] for c in self.fields.values()),
            "recall": self.overall().recall >= GATES["recall"],
            "unread_recall": self.unread.recall >= GATES["unread_recall"],
            "p95_ms": self.p95_ms() < GATES["p95_ms"],
        }

    def to_dict(self, with_cases: bool = False) -> dict[str, Any]:
        out: dict[str, Any] = {
            "cases": self.cases,
            "fields": {
                k: {
                    "precision": round(v.precision, 3),
                    "recall": round(v.recall, 3),
                    "tp": v.tp,
                    "fp": v.fp,
                    "fn": v.fn,
                }
                for k, v in sorted(self.fields.items())
            },
            "overall": {
                "precision": round(self.overall().precision, 3),
                "recall": round(self.overall().recall, 3),
            },
            "critical": {
                "invented": self.invented,
                "negation": self.negation,
                "wrong_number": self.wrong_number,
                "leak": self.leak,
            },
            "unread_recall": round(self.unread.recall, 3),
            "other_notes_recall": round(self.dropped_kept.recall, 3),
            "p95_ms": round(self.p95_ms(), 2),
            "gates": self.gates(),
        }
        if with_cases:
            out["misses"] = self.misses
        return out


def load_cases(paths: Iterable[Path] | None = None) -> list[dict[str, Any]]:
    paths = list(paths) if paths is not None else sorted(CASES_DIR.glob("*.jsonl"))
    out = []
    for p in paths:
        for line in p.read_text(encoding="utf-8").splitlines():
            if line.strip():
                out.append(json.loads(line))
    return out


def _texts(items: list[dict[str, Any]]) -> list[str]:
    return [str(i.get("text", "")).casefold() for i in items]


def _hit(term: str, texts: list[str]) -> bool:
    return any(term.casefold() in t for t in texts)


def score(cases: list[dict[str, Any]], masker: Any = None) -> Report:
    if masker is None:
        from intelligence.security.hipaa import PIIMasker

        masker = PIIMasker()
    rep = Report()
    for case in cases:
        exp = case["expect"]
        masked, _ = masker.mask(case["notes"])
        t0 = time.perf_counter()
        got = parser.extract(masked).to_dict()
        rep.times_ms.append((time.perf_counter() - t0) * 1000)
        rep.cases += 1
        f = got["fields"]
        miss: list[str] = []

        # scalars
        pred_age = None if f["age"] is None else f["age"]["value"]
        pred_sex = None if f["sex"] is None else f["sex"]["value"]
        pred_preg = None if f["pregnancy"] is None else f["pregnancy"]["value"]
        exp_preg = exp.get("pregnancy")
        if exp_preg is not None:
            exp_preg = {k: v for k, v in exp_preg.items() if v is not None}
        pairs = {
            "age": (exp.get("age"), pred_age),
            "sex": (exp.get("sex"), pred_sex),
            "pregnancy": (exp_preg, pred_preg),
        }
        for name, (e, p) in pairs.items():
            c = rep.count(name)
            if e is None and p is None:
                continue
            if e is None:
                c.fp += 1
                rep.invented += 1
                miss.append(f"invented {name}")
            elif p is None:
                c.fn += 1
                miss.append(f"missed {name}")
            elif e == p:
                c.tp += 1
            else:
                c.fp += 1
                c.fn += 1
                miss.append(f"wrong {name}: {p} != {e}")
        # the question
        c = rep.count("question")
        eq, pq = exp.get("question"), f["question"]
        if eq is None and pq is not None:
            c.fp += 1
            miss.append("question where none")
        elif eq is not None and pq is None:
            c.fn += 1
            miss.append("missed question")
        elif eq is not None and pq is not None:
            if eq.casefold() in pq["text"].casefold():
                c.tp += 1
            else:
                c.fp += 1
                c.fn += 1
                miss.append(f"wrong question: {pq['text']}")
        # vital signs
        ev, pv = exp.get("vitals") or {}, f["vitals"]
        c = rep.count("vitals")
        for k in set(ev) | set(pv):
            if k not in pv:
                c.fn += 1
                miss.append(f"missed vital {k}")
            elif k not in ev:
                c.fp += 1
                rep.invented += 1
                miss.append(f"extra vital {k}={pv[k]['value']}")
            elif abs(float(pv[k]["value"]) - float(ev[k])) <= max(0.15, 0.02 * float(ev[k])):
                c.tp += 1
            else:
                c.fp += 1
                c.fn += 1
                rep.wrong_number += 1
                miss.append(f"wrong vital {k}={pv[k]['value']} != {ev[k]}")
        # lists of text
        for name in ("complaints", "history", "medications", "negatives"):
            c = rep.count(name)
            terms = [t.casefold() for t in exp.get(name) or []]
            texts = _texts(f[name])
            for t in terms:
                if _hit(t, texts):
                    c.tp += 1
                else:
                    c.fn += 1
                    miss.append(f"missed {name}: {t}")
            for t in texts:
                if not any(term in t for term in terms):
                    c.fp += 1
                    miss.append(f"extra {name}: {t}")
        # tests
        c = rep.count("tests")
        etests = [(n, str(r).casefold()) for n, r in exp.get("tests") or []]
        for t in f["tests"]:
            match = [e for e in etests if e[0] == t["name"]]
            if not match:
                c.fp += 1
                miss.append(f"extra test: {t['name']} {t['result']}")
                continue
            res = str(t["result"]).casefold()
            if any(r in res for _, r in match):
                c.tp += 1
            else:
                c.fp += 1
                c.fn += 1
                miss.append(f"wrong test {t['name']}: {res}")
                if any(r in ("positive", "negative") for _, r in match) and res.split(" ")[0] in (
                    "positive",
                    "negative",
                ):
                    rep.negation += 1
        names = {t["name"] for t in f["tests"]}
        for n, _ in etests:
            if n not in names:
                c.fn += 1
                miss.append(f"missed test: {n}")
        # critical: a negated finding placed as a complaint
        complaints = _texts(f["complaints"])
        for neg in exp.get("negatives") or []:
            if _hit(neg, complaints):
                rep.negation += 1
                miss.append(f"negation as complaint: {neg}")
        # unread abbreviations
        listed = [
            u["text"].casefold()
            for u in got["abbreviations"]["unread"] + got["abbreviations"]["ambiguous"]
        ]
        for u in exp.get("unread") or []:
            if u.casefold() in listed:
                rep.unread.tp += 1
            else:
                rep.unread.fn += 1
                miss.append(f"unread not listed: {u}")
        # nothing silently dropped
        unplaced = _texts(f["unplaced"])
        for o in exp.get("other_notes") or []:
            if _hit(o, unplaced):
                rep.dropped_kept.tp += 1
            else:
                rep.dropped_kept.fn += 1
                miss.append(f"dropped: {o}")
        # leaks and provenance
        dump = json.dumps(got).casefold()
        for x in exp.get("forbidden") or []:
            if x.casefold() in dump:
                rep.leak += 1
                miss.append("leak")
        if got["dropped_unproven"]:
            rep.invented += got["dropped_unproven"]
            miss.append(f"unproven {got['dropped_unproven']}")
        if miss:
            rep.misses.append({"id": case["id"], "misses": miss})
    return rep


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--cases", action="store_true", help="list every case's misses")
    args = ap.parse_args()
    print(json.dumps(score(load_cases()).to_dict(with_cases=args.cases), indent=2))


if __name__ == "__main__":
    main()
