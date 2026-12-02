"""Guideline documents as libraries (intelligence/knowledge_base/guideline_pdf.py):
the opt-in lock, the clean-up, the section-aware chunking and the rows. The
PDFs here are synthetic (tests/unit/_synthetic_pdf.py); no model.
"""

from __future__ import annotations

import dataclasses
import hashlib
import json
from collections import Counter
from pathlib import Path

import pytest

from intelligence.knowledge_base import guideline_pdf as guidelines
from intelligence.knowledge_base import reference_library as reflib
from tests.unit._synthetic_pdf import make_pdf
from tests.unit.test_reference_library_convert import EMBEDDER, fake_embed

HEADER = "Synthetic Guidelines for Synthetic Fever"


def _pages() -> list[list[str]]:
    pages = []
    for p in range(1, 9):
        word = "abcdefgh"[p - 1] * 3
        body = f"Synthetic fever note {word} is treated with the synthetic combination for days."
        lines = [HEADER]
        if p == 1:
            lines += ["TABLE OF CONTENTS", "4 TREATMENT ............................ 3"]
        if p == 3:
            lines += ["4 TREATMENT OF SYNTHETIC FEVER", "4.1 Synthetic combination"]
        if p == 4:
            lines += [
                "Table 2: synthetic dose by weight",
                "5-14 kg 1 tablet 0, 8, 24, 36, 48 and 60 hours",
                "15-24 kg 2 tablets 0, 8, 24, 36, 48 and 60 hours",
            ]
        if p == 6:
            lines += ["4.2 Synthetic severe fever"]
        lines += [body] * 6
        lines += [str(p)]
        pages.append(lines)
    return pages


def _doc(data: bytes, **over: object) -> guidelines.Document:
    base = guidelines.Document(
        name="who-malaria",
        title="Synthetic guideline",
        short_title="Synthetic guideline",
        publisher=reflib.WHO,
        edition="synthetic edition",
        url="https://example.org/synthetic.pdf",
        pdf_sha256=hashlib.sha256(data).hexdigest(),
        first_page=1,
        last_page=8,
        licence="synthetic licence",
        licence_text="Synthetic licence text.",
        licence_status="needs_owner_decision",
        retrieved="2026-11-23",
        version="1.0.0",
    )
    return dataclasses.replace(base, **over)  # type: ignore[arg-type]


WHO_MORE = {"who-pen", "who-hearts", "who-imci", "who-pocket-book-children", "who-anc", "who-pnc"}
# Nigerian national guidelines beyond malaria (owner decision, 2 Dec 2026):
# each its own library in a sub-block of block 7, except the two TB
# documents, which share ng-tb.
NG_MORE = {
    "ng-drtb",
    "ng-diabetes",
    "ng-scd",
    "ng-pph",
    "ng-newborn-care",
    "ng-cholera",
    "ng-standing-orders",
    "ng-eml",
}
NG_TB_DOCS = {"ng-tbhiv-2021", "ng-tb-child-2022"}
FEDERAL = "us-federal-guidelines"
FEDERAL_DOCS = {
    "cdc-sti-2021",
    "cdc-ltbi-2020",
    "cdc-npep-2025",
    "nhlbi-scd-2014",
    "nhlbi-asthma-2020",
}


def test_the_committed_lock_holds_the_opt_in_documents() -> None:
    docs = guidelines.load_documents()
    assert (
        set(docs)
        == {"who-malaria", "ng-malaria", "ng-stg"} | FEDERAL_DOCS | WHO_MORE | NG_MORE | NG_TB_DOCS
    )
    assert docs["who-malaria"].licence == "CC BY-NC-SA 3.0 IGO"
    # The owner's licence decision of 23 Nov 2026: both malaria guidelines
    # are served with attribution; the STG has no official copy yet.
    assert docs["who-malaria"].licence_status == "permitted"
    assert docs["ng-malaria"].licence_status == "permitted"
    assert docs["ng-stg"].licence_status == "unknown" and docs["ng-stg"].pdf_sha256 is None
    assert {n for n, d in docs.items() if guidelines.loadable(d)} == {
        "who-malaria",
        "ng-malaria",
    } | FEDERAL_DOCS | WHO_MORE | NG_MORE | NG_TB_DOCS
    for d in docs.values():
        assert d.publisher in reflib.LIBRARIES[d.library_name].sources["guideline"]
    # 1 Dec 2026: the WHO documents beyond malaria were built and kept on the
    # build server, each with its PDF and artefact pinned in the lock. 2 Dec
    # 2026: the owner decided directly to serve all six (CC BY-NC-SA while the
    # pilot is free; the all-rights-reserved three while WHO's permission is
    # requested), so they are permitted and loadable.
    for name in WHO_MORE:
        d = docs[name]
        assert d.licence_status == "permitted" and guidelines.loadable(d)
        assert d.pdf_sha256 and d.url and d.url.startswith("https://")
        assert ("who.int/" in d.url) and d.publisher == reflib.WHO
    assert docs["who-pen"].exclude_pages == (19,)
    assert docs["who-imci"].page_titles and not docs["who-pen"].page_titles
    lock = json.loads(guidelines.LOCK_PATH.read_text())["documents"]
    for name in WHO_MORE:
        assert len(lock[name]["artefact_sha256"]) == 64 and lock[name]["count"] > 0
    all_rights = {"who-imci", "who-pocket-book-children", "who-anc"}
    assert {
        n for n in WHO_MORE if lock[n]["licence"].startswith("All rights reserved")
    } == all_rights


def test_the_nigerian_national_guidelines_are_pinned_with_the_owner_decision() -> None:
    """Owner decision of 2 Dec 2026, as for ng-malaria: served with
    attribution while the Ministry's permission is requested; the owner
    takes responsibility for the licence reading. Each is pinned, and its
    lock entry says so and names the official source."""
    docs = guidelines.load_documents()
    lock = json.loads(guidelines.LOCK_PATH.read_text())["documents"]
    pins = reflib.load_lock()
    assert guidelines.check_pins(pins, docs) == []
    for name in NG_MORE | NG_TB_DOCS:
        d = docs[name]
        assert d.licence_status == "permitted" and d.licence.startswith("All rights reserved")
        assert d.publisher in {reflib.FMOH_NG, reflib.NCDC_NG, reflib.CHPRBN_NG}
        assert d.url and d.pdf_sha256 and d.url.startswith("https://")
        note = lock[name]["note"]
        assert "Owner decision, 2 Dec 2026" in note and "revisit before commercial sale" in note
        assert "Ministry's permission is requested" in note
        assert len(lock[name]["artefact_sha256"]) == 64 and lock[name]["count"] > 0
        spec = reflib.LIBRARIES[d.library_name]
        assert 70 <= spec.block <= 79 and d.publisher in spec.sources["guideline"]
    for name in NG_MORE:
        assert pins[name].sha256 == lock[name]["artefact_sha256"]
        assert pins[name].count == lock[name]["count"]
    tb = guidelines.library_documents(docs, "ng-tb")
    assert [d.name for d in tb] == sorted(NG_TB_DOCS)
    assert pins["ng-tb"].count == sum(lock[n]["count"] for n in NG_TB_DOCS)
    assert {lock[n]["artefact_sha256"] for n in NG_TB_DOCS} == {pins["ng-tb"].sha256}
    assert docs["ng-cholera"].publisher == reflib.NCDC_NG
    assert docs["ng-standing-orders"].publisher == reflib.CHPRBN_NG
    assert not docs["ng-standing-orders"].headings
    assert len(docs["ng-scd"].drop_lines) == 17


def test_the_federal_documents_share_one_public_domain_library() -> None:
    """Owner decision of 1 Dec 2026: U.S. federal works (17 U.S.C. 105),
    commercial use included, in one library; third-party tables and the
    reference lists are left out by the lock, not by hand."""
    docs = guidelines.load_documents()
    members = guidelines.library_documents(docs, FEDERAL)
    assert [d.name for d in members] == sorted(FEDERAL_DOCS)
    for d in members:
        assert d.library == FEDERAL and d.licence_status == "permitted"
        assert d.licence.startswith("Public domain (U.S. federal government work")
        assert d.publisher in {reflib.CDC, reflib.NHLBI} and not d.headings
        assert d.url is not None and d.pdf_sha256 is not None
    sti = docs["cdc-sti-2021"]
    assert 109 in sti.exclude_pages
    assert {p for p, _, _ in sti.drop_lines} == {61, 94, 113, 134, 137}
    assert {p for p, _, _ in docs["nhlbi-asthma-2020"].drop_lines} == {52}
    # A document of a shared library is built with it, never alone.
    with pytest.raises(guidelines.GuidelineError) as info:
        guidelines.build(sti, b"", fake_embed, embedder=EMBEDDER)
    assert str(info.value) == "shared_library"


@pytest.mark.parametrize(
    "change",
    [
        {"schema": "other"},
        {"documents": {"synthetic-other": {}}},
        {"documents": {"medref": {}}},
    ],
)
def test_a_bad_lock_is_refused(tmp_path: Path, change: dict[str, object]) -> None:
    obj = json.loads(guidelines.LOCK_PATH.read_text())
    obj.update(change)
    p = tmp_path / "lock"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("licence_status", "maybe"),
        ("publisher", "Synthetic Publisher"),
        ("url", "http://example.org/x.pdf"),
        ("pdf_sha256", "xyz"),
        ("patient_id", "SYN-1"),
        ("title", "Sample reference (synthetic demo)"),
    ],
)
def test_a_bad_lock_entry_is_refused(tmp_path: Path, field: str, value: str) -> None:
    obj = json.loads(guidelines.LOCK_PATH.read_text())
    obj["documents"]["who-malaria"][field] = value
    p = tmp_path / "lock"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)


@pytest.mark.parametrize(
    "change",
    [
        {"library": "synthetic-other"},
        {"library": "medref"},
        {"exclude_pages": [1]},
        {"exclude_pages": "109"},
        {"drop_lines": [{"page": 61, "first": "BOX 3."}]},
        {"drop_lines": [{"page": 1, "first": "x", "why": "outside the range"}]},
        {"drop_lines": [{"page": 61, "first": "x", "why": "y", "patient_id": "SYN-1"}]},
        {"drop_lines": [{"page": 109, "first": "x", "why": "an excluded page"}]},
        {"headings": "no"},
    ],
)
def test_a_bad_shared_library_entry_is_refused(tmp_path: Path, change: dict[str, object]) -> None:
    obj = json.loads(guidelines.LOCK_PATH.read_text())
    obj["documents"]["cdc-sti-2021"].update(change)
    p = tmp_path / "lock"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)


def test_a_library_name_is_not_a_document_of_another_library(tmp_path: Path) -> None:
    obj = json.loads(guidelines.LOCK_PATH.read_text())
    obj["documents"]["who-malaria"]["library"] = FEDERAL
    p = tmp_path / "lock"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)


@pytest.mark.parametrize(
    ("line", "want"),
    [
        ("4.2.1 Artemether-lumefantrine", "4.2.1 Artemether-lumefantrine"),
        (
            "6 ASSESSMENT AND MANAGEMENT OF SEVERE MALARIA",
            "6 ASSESSMENT AND MANAGEMENT OF SEVERE MALARIA",
        ),
        ("4. Prevention", "4 Prevention"),
        ("1. Give the first dose and observe the patient for one hour before discharge.", None),
        ("12 tablets over three days", None),
        ("2020 was the year", None),
        ("3.1 the history", None),
        ("45 Synthetic", None),
        ("1 Tab twice daily x", None),
        ("2 Tablets 12 hourly", None),
        ("A.1: Dietary interventions", "A.1 Dietary interventions"),
        (
            "B.1.1 Assessment of the newborn for danger signs",
            "B.1.1 Assessment of the newborn for danger signs",
        ),
        ("B.2 the fetus", None),
        ("F.1 Synthetic", None),
        ("3 Available at: www.example.org/publications/", None),
    ],
)
def test_headings(line: str, want: str | None) -> None:
    assert guidelines.heading(line) == want


def test_offset_font_text_is_decoded() -> None:
    # "systolic blood pressure is >= 140 mmHg" in a font offset by 29 code points
    raw = "\x03V\\VWROLF\x03EORRG\x03SUHVVXUH\x03LV\x03\u0232\x03\x14\x17\x13\x03PP+J\x03and/or"
    assert guidelines.unshift(raw) == " systolic blood pressure is \u2265 140 mmHg and/or"
    assert guidelines.unshift("FRQ\u0234UPDWLRQ") == "confirmation"
    # ordinary text, capitals and digits included, is left alone
    plain = "DIAGNOSE: SBP 140/90 (HEARTS) and HbA1c 6.5%; Is it OK?"
    assert guidelines.unshift(plain) == plain
    # a glyph in offset text that can't be read is marked, never guessed
    assert guidelines.unshift("\x03\u00f3\x03RI") == " [?] of"


def test_excluded_pages_and_page_title_sections(tmp_path: Path) -> None:
    obj = json.loads(guidelines.LOCK_PATH.read_text())
    entry = obj["documents"]["who-imci"]
    entry["exclude_pages"] = [entry["first_page"] - 1]  # outside the range
    p = tmp_path / "lock"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)
    entry["exclude_pages"] = [entry["first_page"] + 1, entry["first_page"] + 1]  # repeated
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)
    entry.pop("exclude_pages")
    entry["page_title_sections"] = "yes"
    p.write_text(json.dumps(obj))
    with pytest.raises(guidelines.GuidelineError):
        guidelines.load_documents(p)
    body = "Synthetic chart text about a synthetic sign and what to do next for it. " * 3
    lines = [
        (1, "CHECK FOR SYNTHETIC DANGER SIGNS"),
        (1, body),
        (2, "Synthetic lower-case first line"),
        (2, body),
    ]
    titled = guidelines.chunk_lines(lines, page_titles=True)
    assert titled[0].section == "CHECK FOR SYNTHETIC DANGER SIGNS"
    assert guidelines.chunk_lines(lines)[0].section == ""


def test_a_contents_list_and_glyph_names_are_dropped() -> None:
    body = "Synthetic text of a synthetic section that says what to do. " * 4
    lines = [
        (1, "6.1 Synthetic fever 150"),
        (1, "6.2 Synthetic malaria 156"),
        (1, "6.3 Synthetic meningitis 167"),
        (2, "6.1 Synthetic fever"),
        (2, body),
    ]
    chunks = guidelines.chunk_lines(lines)
    assert all("150" not in c.text and "167" not in c.text for c in chunks)
    assert chunks[0].section == "6.1 Synthetic fever"
    assert guidelines.clean_pages([(1, "/L50776 Give synthetic fluids")]) == [
        (1, "\u2022 Give synthetic fluids")
    ]


def test_clean_up_drops_running_headers_page_numbers_and_contents() -> None:
    pages = [(i + 1, "\n".join(p)) for i, p in enumerate(_pages())]
    lines = guidelines.clean_pages(pages)
    text = [x for _, x in lines]
    assert HEADER not in text
    assert not any(x.isdigit() for x in text)
    assert not any("....." in x for x in text)
    assert "4.1 Synthetic combination" in text


def test_line_clean_up_removes_delimiters_and_citations() -> None:
    assert guidelines._line("a << b >> c kb # 12") == "a « b » c KB no. 12"
    assert not reflib.forged(guidelines._line("x <<<< KB#1000001 >>"))


def test_chunks_follow_sections_and_keep_a_dose_table_together() -> None:
    pages = [(i + 1, "\n".join(p)) for i, p in enumerate(_pages())]
    chunks = guidelines.chunk_lines(guidelines.clean_pages(pages))
    assert all(len(c.text.split()) <= guidelines.MAX_WORDS for c in chunks)
    table = [c for c in chunks if "5-14 kg 1 tablet" in c.text]
    assert len(table) == 1 and "15-24 kg 2 tablets" in table[0].text
    assert table[0].section == "4.1 Synthetic combination"
    sections = [c.section for c in chunks]
    assert "4.2 Synthetic severe fever" in sections
    assert sections.index("4.2 Synthetic severe fever") > sections.index(
        "4.1 Synthetic combination"
    )
    for c in chunks:
        assert c.page_start <= c.page_end


def test_a_long_section_is_cut_within_the_bounds() -> None:
    lines = [(1, "4.1 Synthetic long section")] + [
        (1 + i // 40, "synthetic word " * 20) for i in range(200)
    ]
    chunks = guidelines.chunk_lines(lines)
    assert len(chunks) > 5
    for c in chunks:
        assert len(c.text.split()) <= guidelines.MAX_WORDS
        assert len(c.text) <= guidelines.MAX_BODY_CHARS + 200


def test_convert_a_synthetic_pdf(tmp_path: Path) -> None:
    data = make_pdf(_pages())
    doc = _doc(data)
    counts: Counter[str] = Counter()
    entries, sha = guidelines.convert(doc, data, counts)
    assert sha == doc.pdf_sha256 and counts["pages"] == 8 and counts["rows"] == len(entries)
    for e in entries:
        assert e.content.startswith("Synthetic guideline (synthetic edition)")
        assert reflib.row_refusal(e.content, e.metadata, "who-malaria") == ""
        assert e.metadata["publisher"] == reflib.WHO and e.metadata["document"] == "who-malaria"
        assert isinstance(e.metadata["page_start"], int)
    assert any("section 4.1 Synthetic combination" in e.content for e in entries)

    header, rows = guidelines.build(doc, data, fake_embed, embedder=EMBEDDER)
    assert header.name == "who-malaria" and header.built_from == sha
    assert rows[0].chunk_id == "KB#3000001"
    p1, sha1 = reflib.write_artefact(header, rows, tmp_path)
    header2, rows2 = guidelines.build(doc, data, fake_embed, embedder=EMBEDDER)
    (tmp_path / "b").mkdir()
    _, sha2 = reflib.write_artefact(header2, rows2, tmp_path / "b")
    assert sha1 == sha2


def test_convert_refuses_other_bytes_and_a_document_with_no_source() -> None:
    data = make_pdf(_pages())
    with pytest.raises(guidelines.GuidelineError) as info:
        guidelines.convert(_doc(data, pdf_sha256="ab" * 32), data)
    assert str(info.value) == "pdf_hash_mismatch"
    with pytest.raises(guidelines.GuidelineError) as info:
        guidelines.convert(_doc(data, pdf_sha256=None), data)
    assert str(info.value) == "no_source"
    junk = b"not a pdf"
    with pytest.raises(guidelines.GuidelineError) as info:
        guidelines.convert(_doc(junk), junk)
    assert str(info.value) == "not_a_pdf"


def test_a_guideline_row_with_a_patient_field_is_refused() -> None:
    data = make_pdf(_pages())
    entries, _ = guidelines.convert(_doc(data), data)
    meta = {**entries[0].metadata, "patient_id": "SYN-1"}
    assert reflib.row_refusal(entries[0].content, meta, "who-malaria") == (
        "row_patient_or_unknown_field"
    )
    # Another publisher's text is not this library's.
    meta = {**entries[0].metadata, "source": reflib.FMOH_NG}
    assert reflib.row_refusal(entries[0].content, meta, "who-malaria") == "row_kind_not_approved"


def _federal(data: bytes, name: str, publisher: str, **over: object) -> guidelines.Document:
    return _doc(
        data,
        name=name,
        library=FEDERAL,
        publisher=publisher,
        licence="Public domain (synthetic)",
        licence_status="permitted",
        **over,
    )


def test_leave_out_excluded_pages_and_dropped_lines() -> None:
    data = make_pdf(_pages())
    doc = _doc(
        data,
        exclude_pages=(2,),
        drop_lines=(
            (4, "Table 2: synthetic dose", "15-24 kg 2 tablets"),
            (8, "Synthetic fever note hhh", None),
        ),
    )
    counts: Counter[str] = Counter()
    entries, _ = guidelines.convert(doc, data, counts)
    text = " ".join(e.content for e in entries)
    assert "bbb" not in text and "hhh" not in text and "15-24 kg" not in text
    assert "aaa" in text and "ggg" in text
    assert counts["pages"] == 7 and counts["excluded_pages"] == 1
    assert counts["dropped_lines"] == 3 + 7  # the table; page 8 from the marker to its end
    assert all(e.metadata["page_start"] != 2 for e in entries)


def test_a_dropped_run_whose_marker_is_missing_is_refused() -> None:
    data = make_pdf(_pages())
    for drop in ((4, "No such line", None), (4, "Table 2: synthetic dose", "No such line")):
        with pytest.raises(guidelines.GuidelineError) as info:
            guidelines.convert(_doc(data, drop_lines=(drop,)), data)
        assert str(info.value) == "drop_marker_not_found"


def test_without_headings_no_line_names_a_section() -> None:
    data = make_pdf(_pages())
    entries, _ = guidelines.convert(_doc(data, headings=False), data)
    assert all(e.metadata["section"] == "" and " section " not in e.content for e in entries)
    with_headings, _ = guidelines.convert(_doc(data), data)
    assert any(e.metadata["section"] for e in with_headings)


def test_build_a_shared_library_from_several_documents(tmp_path: Path) -> None:
    a = make_pdf(_pages())
    b = make_pdf(_pages()[:4])
    docs = [
        _federal(b, "nhlbi-synthetic", reflib.NHLBI, last_page=4),
        _federal(a, "cdc-synthetic", reflib.CDC),
    ]
    data = {"cdc-synthetic": a, "nhlbi-synthetic": b}
    counts: Counter[str] = Counter()
    header, rows = guidelines.build_library(
        FEDERAL, docs, data, fake_embed, embedder=EMBEDDER, counts=counts
    )
    assert header.name == FEDERAL and header.count == len(rows) == counts["rows"]
    assert header.licence == "Public domain (synthetic)"
    assert reflib.NHLBI in header.attribution and reflib.CDC in header.attribution
    # Rows are numbered in document-name order from the library's block.
    assert rows[0].chunk_id == "KB#9000001" and rows[-1].chunk_id == f"KB#{9000000 + len(rows)}"
    names = [r.metadata["document"] for r in rows]
    assert names == sorted(names) and set(names) == set(data)
    assert counts["rows:cdc-synthetic"] + counts["rows:nhlbi-synthetic"] == len(rows)
    for r in rows:
        assert reflib.row_refusal(r.content, r.metadata, FEDERAL) == ""
    want = hashlib.sha256(
        "\n".join(f"{n} {hashlib.sha256(data[n]).hexdigest()}" for n in sorted(data)).encode()
    ).hexdigest()
    assert header.built_from == want
    _, sha1 = reflib.write_artefact(header, rows, tmp_path)
    (tmp_path / "b").mkdir()
    h2, r2 = guidelines.build_library(FEDERAL, docs[::-1], data, fake_embed, embedder=EMBEDDER)
    _, sha2 = reflib.write_artefact(h2, r2, tmp_path / "b")
    assert sha1 == sha2


def test_a_shared_library_needs_every_document_and_one_version() -> None:
    a = make_pdf(_pages())
    docs = [_federal(a, "cdc-synthetic", reflib.CDC), _federal(a, "cdc-other", reflib.CDC)]
    for data, members in (
        ({"cdc-synthetic": a}, docs),
        (
            {"cdc-synthetic": a, "cdc-other": a},
            [docs[0], dataclasses.replace(docs[1], version="1.0.1")],
        ),
        ({"cdc-synthetic": a, "cdc-other": a}, [docs[0], dataclasses.replace(docs[1], library="")]),
        ({}, []),
    ):
        with pytest.raises(guidelines.GuidelineError) as info:
            guidelines.build_library(FEDERAL, members, data, fake_embed, embedder=EMBEDDER)
        assert str(info.value) == "library_documents"
