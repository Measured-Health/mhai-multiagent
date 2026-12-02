"""Build a guideline library from its PDFs
(intelligence/knowledge_base/guideline_pdf.py).

Each document must be an entry of models/guideline-documents.lock, and each
PDF's bytes the ones it pins (pdf_sha256). An operator runs this on the
build machine (our pinned embedder), never on a laptop or a worker.

One document that is its own library:

    uv run python scripts/reflib_guideline.py --document who-malaria \\
        --pdf /src/who-malaria-2026-09-10.pdf --models /models --fetch --out /out

A library that gathers several documents (their lock entries name it in
"library"); every one of its documents is given, as NAME=PATH:

    uv run python scripts/reflib_guideline.py --library us-federal-guidelines \\
        --pdf cdc-sti-2021=/src/cdc-sti-2021.pdf --pdf nhlbi-scd-2014=/src/... \\
        --models /models --out /out

It prints the counts (pages, pages and lines left out, empty pages,
sections, rows, rows per document), the artefact's path, row count and
SHA-256, and the licence status. Record the artefact in the lock entries
(artefact_sha256, count). Only a library whose documents are all
"permitted" may also be pinned as loadable, in models/reference-library.lock
and core's reflibPins.

--dry-run converts without embedding and prints the counts only.
"""

from __future__ import annotations

import argparse
import sys
from collections import Counter
from pathlib import Path

from intelligence.knowledge_base import guideline_pdf as guidelines
from intelligence.knowledge_base import reference_library as reflib


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawTextHelpFormatter)
    which = p.add_mutually_exclusive_group(required=True)
    which.add_argument("--document", help="a document that is its own library, e.g. who-malaria")
    which.add_argument(
        "--library", help="a library of several documents, e.g. us-federal-guidelines"
    )
    p.add_argument(
        "--pdf", action="append", required=True, help="PATH, or NAME=PATH with --library"
    )
    p.add_argument("--lock", type=Path, default=guidelines.LOCK_PATH)
    p.add_argument("--models", type=Path, help="pinned model folder (role dense)")
    p.add_argument("--fetch", action="store_true", help="download the pinned dense model first")
    p.add_argument("--out", type=Path)
    p.add_argument("--dry-run", action="store_true")
    args = p.parse_args(argv)
    counts: Counter[str] = Counter()
    try:
        docs = guidelines.load_documents(args.lock)
        if args.document is not None:
            doc = docs.get(args.document)
            if doc is None or doc.library or len(args.pdf) != 1:
                raise guidelines.GuidelineError("not_in_lock")
            members = [doc]
            data = {doc.name: reflib._read_once(Path(args.pdf[0]))}
            name = doc.name
        else:
            name = args.library
            members = guidelines.library_documents(docs, name)
            data = {}
            for item in args.pdf:
                doc_name, sep, path = item.partition("=")
                if not sep or doc_name in data:
                    raise guidelines.GuidelineError("bad_pdf_argument")
                data[doc_name] = reflib._read_once(Path(path))
            if not members or set(data) != {d.name for d in members}:
                raise guidelines.GuidelineError("library_documents")
        if args.dry_run:
            for d in members:
                per: Counter[str] = Counter()
                guidelines.convert(d, data[d.name], per)
                counts.update(per)
                counts[f"rows:{d.name}"] += per["rows"]
            print(f"dry run {name}: {dict(counts)}")
            return 0
        if args.models is None or args.out is None:
            p.error("--models and --out are required unless --dry-run")
        embed, embedder = reflib.pinned_embedder(args.models, args.fetch)
        if args.document is not None:
            header, rows = guidelines.build(
                members[0], data[name], embed, embedder=embedder, counts=counts
            )
        else:
            header, rows = guidelines.build_library(
                name, members, data, embed, embedder=embedder, counts=counts
            )
    except reflib.LibraryError as e:
        print(f"refused: {e}", file=sys.stderr)
        return 1
    args.out.mkdir(parents=True, exist_ok=True)
    path, sha = reflib.write_artefact(header, rows, args.out)
    print(f"{name}: {dict(counts)}")
    print(f"artefact: {path} rows={header.count} dim={header.dim} sha256={sha}")
    print(f"embedder: {embedder}")
    for d in members:
        print(f"licence {d.name}: {d.licence} (status {d.licence_status})")
    if not all(guidelines.loadable(d) for d in members):
        print("NOT loadable yet: a licence needs a decision; keep the artefact ready, do not pin")
    return 0


if __name__ == "__main__":
    sys.exit(main())
