# Reference libraries (`medref`, `local-formulary`, guideline documents, `us-federal-guidelines`, Nigerian national guidelines)

Shared, licence-checked reference corpora that every hospital's questions can
cite (migration 00040; `intelligence/knowledge_base/reference_library.py`).
Several libraries can be active at once, one version of each name:

| Library | What | Id block | Kinds (source) | Status |
|---|---|---|---|---|
| `medref` | openFDA drug labels, MedlinePlus health topics | `KB#1nnnnnn` | `drug_label` (openFDA), `health_topic` (MedlinePlus) | 1.0.0 pinned, loaded on the live site |
| `local-formulary` | the pilot site's brand and local drug names | `KB#2nnnnnn` | `local_formulary` (Measured Health) | 1.0.0 pinned (34 rows) |
| `who-malaria` | WHO guidelines for malaria | `KB#3nnnnnn` | `guideline` (World Health Organization) | 1.0.0 pinned (owner decision, 23 Nov) |
| `ng-malaria` | Nigeria national malaria guidelines | `KB#4nnnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (owner decision, 23 Nov) |
| `ng-stg` | Nigeria standard treatment guidelines | `KB#5nnnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | no official copy found; not built |
| `us-federal-guidelines` | five U.S. federal guideline documents (STI, latent TB, HIV nPEP, sickle cell disease, asthma) | `KB#9nnnnnn` | `guideline` (Centers for Disease Control and Prevention; National Heart, Lung, and Blood Institute) | 1.0.0 pinned (520 rows; owner decision, 1 Dec) |
| `who-pen` | WHO PEN (2020) | `KB#60nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `who-imci` | WHO IMCI chart booklet (2014) | `KB#61nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `who-pocket-book-children` | WHO Pocket book of hospital care for children (2013) | `KB#62nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `who-anc` | WHO antenatal care recommendations (2016) | `KB#63nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `who-pnc` | WHO postnatal care recommendations (2022) | `KB#64nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `who-hearts` | WHO HEARTS evidence-based treatment protocols (2018) | `KB#65nnnnn` | `guideline` (World Health Organization) | built 1 Dec, **not pinned: licence** |
| `ng-tb` | Nigeria TB/HIV guidelines (2021) and rapid advice on child and adolescent TB (2022) | `KB#70nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (72 rows; owner decision, 2 Dec) |
| `ng-drtb` | Nigeria drug-resistant TB (PMDT) guidelines, 3rd edition (2020) | `KB#71nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (78 rows; owner decision, 2 Dec) |
| `ng-diabetes` | Nigeria national diabetes guideline (2021) | `KB#72nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (101 rows; owner decision, 2 Dec) |
| `ng-scd` | Nigeria national sickle cell disease guideline, 2nd edition (2025) | `KB#73nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (153 rows; owner decision, 2 Dec) |
| `ng-pph` | Nigeria national postpartum haemorrhage guideline (2024) | `KB#74nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (32 rows; owner decision, 2 Dec) |
| `ng-newborn-care` | Nigeria national guideline for basic newborn care (2021) | `KB#75nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (36 rows; owner decision, 2 Dec) |
| `ng-cholera` | NCDC guide to acute watery diarrhoea and cholera (2017) | `KB#76nnnnn` | `guideline` (Nigeria Centre for Disease Control) | 1.0.0 pinned (40 rows; owner decision, 2 Dec) |
| `ng-standing-orders` | National Standing Orders for Community Health Officers (2024) | `KB#77nnnnn` | `guideline` (Community Health Practitioners Registration Board of Nigeria) | 1.0.0 pinned (258 rows; owner decision, 2 Dec) |
| `ng-eml` | Nigeria Essential Medicines List for adults, 8th edition (2024) | `KB#78nnnnn` | `guideline` (Federal Ministry of Health, Nigeria) | 1.0.0 pinned (84 rows; owner decision, 2 Dec) |

Each library has its own block of chunk ids, so libraries never collide in
`kb_chunks`, and its own approved kinds and sources. Blocks 1-9 hold a
million ids each (`KB#<block>nnnnnn`). Blocks 10-99 are sub-blocks of
100,000 ids inside a whole block (`KB#<block>nnnnn`; sub-block 60 is
`KB#6000001` to `KB#6099999`), for small libraries such as one guideline
document; a whole block that holds sub-blocks is used by no library whole
(blocks 6 and 7 here). `kb_chunks` keeps its seven-digit id check (migration 00040);
nothing in the database changes. Both are checked row by
row when an artefact is built and again when it is loaded, by the Python
loader and by `core reference-library load`. The table is
`reference_library.LIBRARIES` in Python and `reflibLibraries` in core, kept
equal by a test on each side. A new library is added to both in one pull
request.

## `medref`: what is in it

| Kind | Source | Licence | Rows kept |
|---|---|---|---|
| `drug_label` | openFDA drug labels (links to DailyMed) | CC0-1.0 | the nine label sections below |
| `health_topic` | MedlinePlus health topics | public domain (U.S. government work) | English only, labelled patient-facing |

Drug label sections, in id order (safety-critical first): boxed warning,
contraindications, warnings and precautions, warnings, drug interactions,
use in specific populations, adverse reactions; then dosage and
administration, indications and usage.

Nothing else from a source bundle is used: no synthetic patient rows of any
type, no question-answer references, no PubMed or Europe PMC abstracts, no
phenotype profiles, ontology terms or trials, and not the six placeholder
guidelines. The converter refuses them by type; the tests pin it.

**What it is not.** These are reference texts (drug label sections and
patient-facing topic summaries), not clinical practice guidelines. They tell
the answer model what a label says, not how a Nigerian hospital should
manage a condition. That is what the guideline libraries below are for, once
their licences are decided; the hospital's own protocols are still to come
(TODO.md, "Shared reference library"). The clinical safety
lead signs off the library before it is used with real patients.

### The bundle of 13 Nov, row by row (decided 23 Nov)

The AI researcher's knowledge base (246,127 rows) is untrusted input: it is
read as JSON, never run. `scripts/build_reference_subset.py` applies the
allow-list below and prints these counts:

| Rows in the bundle | Decision | Why |
|---|---|---|
| `drug_label` / openFDA, 20,739 | **kept: 20,295** | US government data, CC0 on openFDA. 444 left out by the row checks: a section outside the nine above, a link that isn't DailyMed's, or text that is too long or holds a citation or delimiter. |
| `health_topic` / MedlinePlus, 6,984 | **kept: 3,359** | Health topic summaries are written by NLM and are public domain. MedlinePlus also hosts copyrighted content (the A.D.A.M. encyclopedia, drug and herb monographs); none of it is in these rows, which are the `medlineplus.gov/<topic>.html` summaries only. 3,625 left out by the row checks: the Spanish pages, and rows with no valid topic id, title or part. |
| `qa_reference` / MedQuAD, 31,543 | left out (could come in a later version) | CC BY 4.0, so attribution is possible, but the rows have no upstream URL ("see dataset card"), so no row could cite its NIH page. The answers were crawled in 2017 and some source sites have since closed (Genetics Home Reference, NIHSeniorHealth). Question-and-answer text is not guidance and mostly repeats MedlinePlus. |
| `qa_reference` / wikidoc and wikidoc_patient, 22,466 | left out | CC BY-SA 3.0: share-alike would bind what we build from it. Wiki text with no editorial review we can point to. |
| `ontology_term` (MONDO, HPO, DOID), 47,126; `phenotype_profile` / HPO, 12,868 | left out | Terms and definitions, not guidance. HPO has its own licence terms. Useful later for coding, not for answering. |
| `clinical_trial` / ClinicalTrials.gov, 25,576 | left out (later decision) | Trial registrations describe studies, not care. |
| `literature` / PubMed 16,667 and Europe PMC 13,345 | left out (later decision) | Abstracts are the publishers' copyright, and a single study is not guidance. |
| Synthea patient rows (`demographics`, `encounter`, `diagnosis`, `lab`, `medication`, `plan`), 48,807 | **refused** | Synthetic patients. A shared row is never about a patient. The converter refuses every patient type by name, and any row whose source fields hold something other than its source's name. The loader refuses any row with a field outside a closed list. |
| `guideline`, 6 | **refused** | The public demo's six synthetic samples. Nothing that names the demo's source ("Sample reference (synthetic demo)") is ever converted or loaded. |

Kept in all: **23,654 rows**, the same as the pinned `medref` 1.0.0.

### Review copy (owner and clinical safety lead)

Before a library is approved, the people signing it off read the rows as
text, without vectors:

```bash
cd services/intelligence
uv run python scripts/build_reference_subset.py \
    --input /data/chunks.jsonl.gz --retrieved 2026-11-14 --out /data/medref-subset.jsonl.gz
```

Each line holds `content`, `kind`, `source`, `title`, `licence`,
`upstream_id` (the label's set id or the topic id), `url`, `attribution`,
and `section` or `part`. The same input always gives the same bytes. The
bundle of 13 Nov gives SHA-256 `b9b4b7f8…f385` (23,654 rows).

Each row is a shared guideline (`chunk_type` `guideline`, no hospital, no
patient, no source fields) with an id from `KB#1000001` up. Its metadata
holds `kind`, `source`, `title`, `url`, `licence`, `set_id` (labels) or
`topic_id` (topics), `section`, `safety_critical`, `audience`, `retrieved`
(the date the sources were fetched) and `attribution`. Each row carries its
vector from **our** pinned embedder (role `dense` of
`models/answer-gate-models.lock`), never the source bundle's.

## Attribution

Shown with the library and carried on every row:

- Source: MedlinePlus, National Library of Medicine.
- Data provided by the U.S. Food and Drug Administration (open.fda.gov).
- Provided as is, without warranty of any kind. FDA and NLM do not endorse
  MHAI. Not a substitute for the full prescribing information or clinical
  judgement.

## Where `medref`'s artefact lives

The artefact is about 36 MB, so it is **not committed**. Its SHA-256, version
and row count are pinned in `models/reference-library.lock`, and `load`
refuses any other bytes.

- `medref-1.0.0.jsonl.gz` (SHA-256 `d150e380…06e7`, 23,654 rows): on the build server (steven-reid), in
  `~/mhai-reference-library/`. Copy it from there to the machine that runs the
  load; check it with `verify` first.

The repository keeps only a small synthetic fixture in the source bundle's
shape (`services/intelligence/tests/fixtures/reflib/chunks.jsonl`) for the
tests.

## Build a version (operator, build machine)

Never on a laptop: embedding is heavy. The converter reads one member of the
bundle, `bundle/kb/chunks.jsonl.gz`, as a stream; it extracts nothing and
opens nothing else in the bundle.

```bash
cd services/intelligence
uv run python scripts/reflib_convert.py \
    --input /data/bundle-20261114T131446Z-1-001.zip --retrieved 2026-11-14 \
    --version 1.0.0 --models /data/models --fetch --out /data/out
```

It prints the approved counts, the artefact's path, row count and SHA-256.
Pin those in `models/reference-library.lock` by pull request.

The formulary and the guideline documents (same machine, same embedder):

```bash
cd services/intelligence
uv run python scripts/reflib_formulary.py --version 1.0.0 --retrieved 2026-11-23 \
    --models /data/models --fetch --out /data/out
uv run python scripts/reflib_guideline.py --document who-malaria \
    --pdf /data/guidelines-src/who-malaria-2026-09-10.pdf --models /data/models --out /data/out
uv run python scripts/reflib_guideline.py --document ng-malaria --dry-run \
    --pdf /data/guidelines-src/ng-malaria-2020-05.pdf   # counts only, no embedding
S=/data/guidelines-src
uv run python scripts/reflib_guideline.py --library us-federal-guidelines \
    --pdf cdc-sti-2021=$S/cdc-sti-2021.pdf --pdf cdc-ltbi-2020=$S/cdc-ltbi-2020.pdf \
    --pdf cdc-npep-2025=$S/cdc-npep-2025.pdf --pdf nhlbi-scd-2014=$S/nhlbi-scd-2014.pdf \
    --pdf nhlbi-asthma-2020=$S/nhlbi-asthma-2020.pdf --models /data/models --out /data/out
# 1 Dec 2026 (each name with its PDF from guidelines-src/):
#   who-pen who-pen-2020.pdf, who-hearts who-hearts-e-2018.pdf,
#   who-imci who-imci-chart-booklet-2014-03.pdf,
#   who-pocket-book-children who-pocket-book-children-2013.pdf,
#   who-anc who-anc-2016.pdf, who-pnc who-pnc-2022.pdf
uv run python scripts/reflib_guideline.py --document who-pen \
    --pdf /data/guidelines-src/who-pen-2020.pdf --models /data/models --out /data/out
# 2 Dec 2026, the Nigerian national guidelines (each name with its PDF):
#   ng-drtb ng-drtb-pmdt-2020-11.pdf, ng-diabetes ng-diabetes-2021-02.pdf,
#   ng-scd ng-scd-2nd-2025.pdf, ng-pph ng-pph-2024-10.pdf,
#   ng-newborn-care ng-newborn-care-2021-11.pdf,
#   ng-cholera ng-cholera-awd-2017-09.pdf,
#   ng-standing-orders ng-standing-orders-cho-2024.pdf,
#   ng-eml ng-neml-adult-8th-2024.pdf
uv run python scripts/reflib_guideline.py --library ng-tb \
    --pdf ng-tbhiv-2021=$S/ng-tbhiv-2021.pdf \
    --pdf ng-tb-child-2022=$S/ng-tb-child-rapid-advice-2022-07.pdf --models /data/models --out /data/out
uv run python scripts/reflib_guideline.py --document ng-scd \
    --pdf $S/ng-scd-2nd-2025.pdf --models /data/models --out /data/out
```

A pinned artefact goes in `models/reference-library.lock` **and** core's
`reflibPins` (`services/core/cmd/core/reflib.go`) in the same pull request;
`TestReflibPinsMatchLock` fails if they differ. A guideline's artefact
SHA-256 and count also go in its `models/guideline-documents.lock` entry.

## Load it on the live site (operator, on the host)

Use `core reference-library load` from `core-cli` (deploy/README.md, "Live
site: the shared reference library"). It runs as the provisioning login
(migration 00056: library rows only), checks the bytes against the pin
compiled into core (kept equal to `models/reference-library.lock` by a
test), refuses any patient-shaped or demo row, and audits
`reference_library.loaded`. The vectors are already in the artefact,
made on the build server with our pinned embedder, so nothing is embedded
on the host and no GPU is needed.

## Load it from a checkout (development)

With the migration DSN (the role that runs `core migrate up`; the worker can't
write `kb_chunks`):

```bash
cd services/intelligence
uv run python -m intelligence.knowledge_base.reference_library verify medref-1.0.0.jsonl.gz
MHAI_REFLIB_DATABASE_URL=postgres://... \
  uv run python scripts/reflib_load.py medref-1.0.0.jsonl.gz
```

One transaction: the library row, every row (COPY), the previous version of
`medref` retired and its rows deleted, the new version active. Loading the
active version again changes nothing. A version already loaded with other
bytes is refused. To roll back, load the earlier pinned artefact.

## How a question uses it

The worker never reads a whole library. For each question
(`intelligence/boundary/kb_repo.py`):

1. **Candidates, in turns.** Postgres pre-filters the active libraries'
   rows by full-text search on the masked question (any of its words,
   `ts_rank`), ranks each library's matches on their own, and returns at
   most 100 rows in turns: each library's best match, then each library's
   second best, and so on. A small library (34 formulary rows, a few hundred
   guideline sections) is never crowded out by `medref`'s 23,654 rows.
2. **Generic expansion.** If a candidate is a `local_formulary` row (the
   question named a brand, "Lonart"), its generic name
   (`artemether-lumefantrine`, from the pinned row's `generic` field, never
   from the question) is searched as well, every word of it required, for at
   most 20 more rows outside the formulary: that drug's openFDA label
   sections and the guideline's dosing section. At most three generics per
   question.
3. The hospital's own rows and the seeded guidelines are read by their own
   queries, under their own bounds.

The pipeline log line "Indexing N KB chunks" counts all of these. The
vectors come with the rows, so nothing is embedded per question.

**Known limit.** The question is masked before the pre-filter
(`security/hipaa.py`). A brand name that the masker's name gazetteer takes
for a person's name would be masked and not found. If clinicians report a
brand that never retrieves, check the masker first.

## Local formulary (`local-formulary`)

**Why.** Clinicians at the pilot site write brand and local names
("Lonart", "Camosunate", "PCM", "MMT"). The other libraries know generic
names, so without this a question that names a brand retrieves nothing about
the drug.

**Input.** `models/reference/local-formulary.csv` (columns
`brand_or_local_name, generic, class, typical_use, confidence, notes`): drug
names only, no patient data. 48 rows on 23 Nov 2026. The converter
(`intelligence/knowledge_base/local_formulary.py`) keeps only rows of
confidence `high` or `medium`, which gives 34 rows. The 14 `low` rows (the
cough syrups, Astyfer, Hostan, Floranorm and others with an unknown or
"possibly" generic) are left out until a clinician confirms them (TODO.md).

**Row text.** One reference sentence per brand, for example:

> Lonart is a local brand or name used in Nigeria for
> artemether-lumefantrine 20/120 mg. Class: artemisinin-based combination
> therapy (ACT). Typical use: uncomplicated falciparum malaria. Local
> formulary entry: confirm the product and the dose against the pack and the
> national guidelines.

The typical use is kept as written in the CSV, so cautions stay: Maldox
"not first-line for uncomplicated malaria", Chloroquine "not recommended for
falciparum malaria in Nigeria (resistance)". The `notes` column is curation
notes and is not used. Metadata: `brand`, `generic` (dose removed, for the
expansion), `drug_class`, `confidence`, `title`, `licence`, `attribution`.

**Licence.** Our own curation, released as CC0-1.0 (source name
"Measured Health").

**Adding the low-confidence rows later.** A clinician confirms the generic,
class and use. Edit the CSV row, set `confidence` to `high` or `medium`,
then bump the version (1.1.0), rebuild on the build server
(`scripts/reflib_formulary.py`), pin the new SHA-256 and count in
`models/reference-library.lock` and core's `reflibPins` in one pull request,
deploy, and load it (deploy/README.md, "Adding reference libraries"). The
load replaces 1.0.0's rows in one transaction.

## Guideline documents (`who-malaria`, `ng-malaria`, `ng-stg`, and the WHO documents of 1 Dec 2026)

Each document is an **opt-in entry** of `models/guideline-documents.lock`:
title, publisher, edition, the exact URL it was fetched from, the PDF's
SHA-256, the page range used, the licence and its text as found, and a
**licence status**:

- `permitted`: the licence allows our use; it may be pinned as loadable;
- `needs_owner_decision`: built and kept ready on the build server, **not
  pinned**;
- `unknown`: no licence read (no official copy found).

A test refuses a guideline library in `models/reference-library.lock` whose
status is not `permitted`. Pinning one is the owner's decision, made in a
pull request that changes its status and adds its pin.

| Document | Edition | URL fetched (23 Nov 2026) | PDF SHA-256 | Licence as found | Status | Artefact |
|---|---|---|---|---|---|---|
| WHO guidelines for malaria | 10 September 2026 (494 pages; pages 5-271 used) | https://iris.who.int/server/api/core/bitstreams/d3c6488b-3ee6-41cb-960f-ddf0202cd74d/content (from https://www.who.int/publications/i/item/guidelines-for-malaria) | `4e2c67b2…de43b` | CC BY-NC-SA 3.0 IGO: non-commercial, share-alike, no suggestion of WHO endorsement; commercial use needs WHO's permission | **permitted** (owner, 23 Nov) | `who-malaria-1.0.0`, 455 rows, `2c75f177…8701` |
| National Guidelines for Diagnosis and Treatment of Malaria (NMEP, Federal Ministry of Health) | 4th edition, May 2020 (81 pages; pages 13-75 used) | https://drive.google.com/uc?export=download&id=1pxGgYsCjEWYDQ5-2GM5PSeeWHXww7erK (linked from https://www.nmcp.gov.ng/2020/09/21/4th-edition-national-guidelines-for-the-diagnosis-treatment-2020/) | `bda33638…0732` | "© National Malaria Elimination Programme 2020. All rights reserved." No open licence | **permitted** (owner, 23 Nov) | `ng-malaria-1.0.0`, 97 rows, `313db956…fb92` |
| Nigeria Standard Treatment Guidelines (Federal Ministry of Health) | 2022 (launched 24 Nov 2022) | none: no official PDF found online. The Ministry's 2008 link serves a 2-page fax print; the WHO CPCD entry for the 2nd edition was unavailable | none | not read | **unknown** | not built |

The two malaria rows above were set to `permitted` by the owner on 23 Nov
2026 (the lock's notes) and are pinned. On 1 Dec 2026 a condition was added
to `who-malaria`'s note, as reported by the owner: non-commercial use while
the pilot is free of charge; re-decide, or get WHO's written permission,
before any hospital is charged.

### WHO documents beyond malaria (1 Dec 2026)

Fetched on 1 Dec 2026 from who.int (IRIS and WHO's CDN only), built on the
build server with the pinned embedder, checked, and kept there. **None is
pinned**: each is `needs_owner_decision` in the lock.

| Library | Document | Edition | Pages used (PDF) | PDF SHA-256 | Licence as found | Rows | Artefact SHA-256 |
|---|---|---|---|---|---|---|---|
| `who-pen` | WHO package of essential noncommunicable (PEN) disease interventions for primary health care | 2020 (latest) | 8-68, less 19 (risk charts) | `a09cc0ea…c7e6` | CC BY-NC-SA 3.0 IGO | 24 | `c26b8ab3…844f` |
| `who-hearts` | HEARTS technical package: evidence-based treatment protocols | 2018 (WHO/NMH/NVI/18.2) | 11-41 | `c3f4d4f6…104b` | CC BY-NC-SA 3.0 IGO | 27 | `510d3a0a…506e` |
| `who-imci` | IMCI chart booklet | March 2014 | 3-63 | `d10fd1d0…959f` | **All rights reserved** | 72 | `c1363e68…e9fc` |
| `who-pocket-book-children` | Pocket book of hospital care for children | 2nd edition, 2013 | 25-403 | `e17581cf…fb65` | **All rights reserved** | 463 | `a5c345e1…7b65` |
| `who-anc` | WHO recommendations on antenatal care for a positive pregnancy experience | 2016 | 11-136, less 23-30 (methods) | `338300b7…4182` | **All rights reserved** | 212 | `7c8a3207…c16c` |
| `who-pnc` | WHO recommendations on maternal and newborn care for a positive postnatal experience | 2022 | 8-215, less 20-29 (methods) | `f4cbef19…a071` | CC BY-NC-SA 3.0 IGO | 279 | `f868aa82…55e4` |

The exact URLs, landing pages, full licence text, notes and full hashes are
in `models/guideline-documents.lock`. HEARTS was added because WHO PEN 2020
has no chest-pain or hypertensive-emergency criteria; its section 3 (urgent
referral criteria) is what the escalation guard's chest-pain and
blood-pressure rules cite.

**Licence.** Three are CC BY-NC-SA 3.0 IGO (PEN, HEARTS, PNC): copy and
adapt for non-commercial purposes with attribution, no suggestion of WHO
endorsement, no WHO logo, and adaptations under the same licence. The owner
reported a decision on 1 Dec 2026 that these may be used as non-commercial
use while the pilot is free of charge, to be re-decided (or WHO's written
permission obtained; a request was drafted on 1 Dec) before any hospital is
charged. Rows quote the PDF verbatim, and the attribution shown with every
citation names WHO, the title, the edition, the licence and the source
link. That decision is applied by the pin pull request, which the owner
approves directly; this change does not pin. The other three (IMCI 2014,
Pocket book 2013, ANC 2016) say **"All rights reserved"**: they are not
under CC BY-NC-SA, so that decision does not cover them. They need WHO's
written permission (https://www.who.int/copyright) before they can be
pinned.

**Checks on the build server (1 Dec 2026).** Each artefact re-read row by
row with the loader's checks (ids inside the library's block, metadata keys
from the closed list, approved kind and source, no demo source, no prompt
delimiter or citation): all rows pass, and no row carries a patient-shaped
field. A word scan for identifiers (patient name or number, date of birth,
phone) finds only guideline prose ("phone-based follow-up"). Two rebuilds
gave the same SHA-256 (determinism). The malaria artefacts convert to the
same rows as before these converter changes.

**Spot checks, and the known limits of these rows.**

- WHO PEN and the IMCI chart booklet set much of their text in a font whose
  glyphs are offset by 29 code points ("V\\VWROLF" for "systolic"). The
  converter decodes it (`guideline_pdf.unshift`): the PEN hypertension
  diagnosis and the diabetes acute-complications box read correctly. Two
  glyphs in the IMCI ibuprofen dose line can't be read (a tablet fraction);
  they are marked `[?]`, never guessed. A few capital-letter words in
  IMCI's contents page are left undecoded.
- Charts and flow diagrams lose their layout: a row reads the cells in
  reading order (IMCI classifications, PEN and HEARTS protocols).
- WHO PEN has few numbered headings, so its 24 rows carry coarse section
  labels; IMCI rows take the page title as their section
  (`page_title_sections`). PNC headings with a drop capital read with a
  space ("As sessment").
- Rows of the executive-summary tables in ANC and PNC carry a recommendation
  number and text as their section label.

The full licence text as found, page ranges and notes are in the lock. The
WHO PDF says it may be out of date as soon as the online guideline changes.
Each new edition is a new lock entry (new SHA-256) and a new library version.

**The converter** (`intelligence/knowledge_base/guideline_pdf.py`,
`scripts/reflib_guideline.py`):

- text extraction with pypdf (pinned in `uv.lock`), page by page over
  the entry's range, less the entry's `exclude_pages`. No OCR: every PDF here
  has a text layer. Text in a font offset by 29 code points is decoded;
  an unreadable glyph in it becomes `[?]`;
- clean-up: running headers and footers (a line in a page's first or last
  three lines that is there on at least 40% of pages), bare page numbers and
  table-of-contents lines are dropped;
- section-aware chunks: a numbered heading ("4.2.1 Artemether-Lumefantrine
  (AL)") or a lettered one ("B.1.1 Assessment of the newborn") starts a new
  chunk; a chapter's contents list (three or more headings in a row, each
  ending in a page number) is dropped; with `page_title_sections`, a
  page's title in capitals names its section; a glyph name pypdf prints
  for a bullet ("/L50776") becomes a bullet; text is packed into about 380 words, never more
  than 520; a run of dose-table lines is kept in one chunk where it fits;
- each row: "<document> (<edition>), section <heading>, pp. a-b: <text>",
  with metadata `document`, `publisher`, `edition`, `section`, `page_start`,
  `page_end`, `url`, `licence`, `attribution`;
- deterministic: the same PDF gives the same bytes. Rebuilt on 23 Nov, the
  same SHA-256 came out.

It refuses a PDF whose bytes are not the lock's, a document with no entry,
any row with a field outside the closed list (nothing patient-shaped), and
text holding a prompt delimiter or citation (replaced at clean-up).

Optional lock keys (added 1 Dec 2026, used by `us-federal-guidelines`; the
malaria documents don't use them and build to the same bytes):

- `library`: the library the document is built into, when several
  documents share one (one licence, one version, one block of chunk ids;
  there are only nine blocks). Its rows are numbered in document-name
  order; the header's `built_from` is the SHA-256 of the lines
  "name pdf_sha256". A shared library is pinned only if every one of its
  documents is `permitted`. `count` in each entry is that document's rows;
  `artefact_sha256` is the library's;
- `exclude_pages`: pages of the range left out whole;
- `drop_lines`: runs of lines left out of a page, `{page, first, last, why}`,
  matched on the start of a cleaned line; without `last`, to the page's
  end. A marker that is not found is a refusal (`drop_marker_not_found`), so
  third-party material cannot slip back in after a re-extraction;
- `headings: false`: no numbered line names a section (the MMWR and NHLBI
  documents number list items and recommendations, not sections, and a
  wrong section name in a citation misleads). Text is packed by size only.

**What a guideline row is not.** Extracted PDF text loses layout. A dose
table becomes a run of numbers in reading order, which the answer model has
to read correctly. The clinical safety lead signs off each guideline library
before it is loaded.

## Nigerian national guidelines (2 Dec 2026)

**Owner decision, 2 Dec 2026** ("add Nigerian national guidelines beyond
malaria"), the same as for `ng-malaria` (23 Nov, re-confirmed 2 Dec): serve
in MHAI with attribution while the Ministry's permission is requested
(letter drafted 1 Dec 2026); the owner takes responsibility for the licence
reading; revisit before commercial sale. Approved for loading by the product
owner on the clinical lead's behalf, 2 Dec 2026. Every row's attribution
names the publisher, title, edition and source link and says the publisher
does not endorse MHAI; nothing suggests Ministry endorsement.

Fetched on 2 Dec 2026 from official sources only: the Ministry's site
(health.gov.ng), NCDC (ncdc.gov.ng), the Standing Orders board
(chprbn.gov.ng), a Google Drive file the Ministry's own page links, and,
where the official site is gone, the Internet Archive's byte-for-byte
capture (`id_`) of the official upload URL. Each is the current edition
found; nothing was taken from a mirror. Each is its own library in a
sub-block of block 7, except the two TB documents, which share `ng-tb`.

| Library (document) | Issuer, edition | URL fetched | PDF SHA-256 | Pages used (of) | Rows | Licence as printed |
|---|---|---|---|---|---|---|
| `ng-tb` (`ng-tbhiv-2021`) 2021 National Guidelines for the Management of TB/HIV Co-infection in Nigeria | FMOH (NTBLCP), 2021 | Internet Archive capture of ntblcp.org.ng/content/uploads/2023/06/TB-HIV-Clinical-Guidelines.pdf (14 Jul 2024; the NTBLCP site is suspended) | `9af01208…3226d` | 26-89 (127) | 61 | none printed |
| `ng-tb` (`ng-tb-child-2022`) Rapid Advice on Diagnosis and Treatment of Child and Adolescent Tuberculosis in Nigeria | FMOH (NTBLCP), July 2022 | Internet Archive capture of the NTBLCP upload (6 Sep 2025) | `202e31bf…0fe2a5` | 3-12, less 5-6 (23) | 11 | none printed |
| `ng-drtb` National Guidelines for Clinical and Programmatic Management of Drug Resistant TB (PMDT) | FMOH (NTBLCP), 3rd edition, November 2020 | Internet Archive capture of ntblcp.org.ng/content/uploads/2023/06/Final-guideline-in-progress-Repaired.pdf (9 May 2024) | `43ad1c16…77b578` | 11-97, less 39-42, 48-52 (133) | 78 | none printed |
| `ng-diabetes` National Guideline on the Prevention, Control and Management of Diabetes Mellitus | FMOH (NCD Division), February 2021 | Internet Archive capture of the Ministry's health.gov.ng/doc/ URL (31 May 2022) | `cb4ef2f0…f249a8` | 34-137, less 24 pages of references and the FINDRISC figure (187) | 101 | none printed |
| `ng-scd` National Guideline for the Control and Management of Sickle Cell Disease | FMOH, 2nd edition, 2025 | https://health.gov.ng/wp-content/uploads/2026/11/National-Guideline-for-the-Control-and-Management-of-Sickle-Cell-Disease-2nd-Edition.pdf | `093dccbd…8a4f19` | 18-99, less 71 (105) | 153 | "Copyright © 2025. All rights reserved. ... without the prior permission of the Honourable Minister of Health" |
| `ng-pph` National Guideline for the Management of Postpartum Haemorrhage | FMOH&SW, October 2024 | https://health.gov.ng/wp-content/uploads/2025/07/National-guideline-on-PPH-PRINTED-FINAL.pdf | `c4395e5d…a0972` | 14-46, less 18-24 (54) | 32 | none printed (suggested citation only) |
| `ng-newborn-care` National Guideline for Basic Newborn Care | FMOH, 1st edition, November 2021 | https://drive.google.com/uc?export=download&id=1E7CCNlNE7c7fWaCcuscFiKl9kGDcnw2n (linked from the Ministry's Family Health page, archived 20 Sep 2023) | `6d4545d5…0d8e02` | 8-73 (97) | 36 | none printed |
| `ng-cholera` Preparedness and Response to Acute Watery Diarrhoea Outbreaks | FMOH - NCDC, September 2017 | https://ncdc.gov.ng/themes/common/docs/protocols/45_1507196550.pdf | `caba6440…8167e8` | 8-74, less 30-47 (104) | 40 | "Copyright @2017 Federal Ministry of Health - Nigeria Centre for Disease Control ... All rights reserved." |
| `ng-standing-orders` National Standing Orders for Community Health Officers | CHPRBN with NPHCDA, 2024 revision | https://chprbn.gov.ng/wp-content/uploads/2024/12/CHO-Section-1-8-TEXT.pdf | `a22b2425…f62664` | 19-339 (410) | 258 | none printed |
| `ng-eml` Nigeria Essential Medicines List for Adults | FMOH&SW, 8th edition, 2024 | https://health.gov.ng/wp-content/uploads/2025/08/Final-NEML-Adult-8th-Edition.pdf | `00511d93…f6152b` | 10-96 (105) | 84 | "Federal Ministry of Health and Social Welfare All rights reserved." |

Full SHA-256s, landing pages, the licence text as found and per-document
notes (what each range leaves out and why) are in
`models/guideline-documents.lock`. Where no licence is printed, copyright
law reserves all rights to the publisher, so each is recorded "All rights
reserved (no licence printed; ...)". Page numbers in rows are PDF pages.

**Quality checks (2 Dec 2026, build server).** 854 rows. Every row passes
the library's row check (closed metadata keys, approved kind and source, ids
inside its sub-block, no demo source, no delimiter or citation); none holds
"©", "copyright" or "all rights reserved". A scan for patient-shaped text
(patient name or number, date of birth, phone, address, MRN, a Nigerian
phone number, titled personal names) finds guideline prose only ("address
barriers to adherence", the fields a newborn screening register records);
front matter and contributor lists are outside every range. No row holds an
unreadable glyph (`[?]`, a control character, a raw glyph name). Built twice:
the same SHA-256 for all nine artefacts. Twenty-six synthetic clinician
questions (TB/HIV regimen and ART timing, the 4-month child TB regimen and
child doses, the bedaquiline regimen and QT monitoring, diabetes diagnosis,
first-line drugs and hypoglycaemia, hydroxyurea, acute chest syndrome,
tranexamic acid and E-MOTIVE, AMTSL, KMC and newborn danger signs, cholera
rehydration plans and antibiotics, PHC standing orders for fever, retained
placenta and convulsions, essential medicines strengths, and a malaria
control): the top dense match among these libraries and `ng-malaria` came
from the expected library for 24 of 26. The two others were a DR-TB/HIV
passage for ART timing (also correct guidance) and `ng-malaria`'s sickle
cell section for malaria prophylaxis in sickle cell disease.

**Dose tables.** Kept where they read correctly as text (the child HRZE
table, the TB/HIV regimens, PPH uterotonic doses, the cholera rehydration
plans). Left out where they don't: the weight-band dosing tables of
second-line TB medicines in `ng-drtb` (pages 39-42, 48-52) read cell by cell
and lose which dose goes with which weight band; the dosing annexes of the
TB/HIV and child TB documents are outside their ranges (the child TB
annexes reproduce WHO's second-line tables). For those doses the clinician
reads the PDF.

**Known limits.**

- `ng-eml`'s text layer was made by OCR: some names and section numbers are
  misread ("Ivennectin", "S.2" for 5.2); strengths read correctly in the
  rows checked. It is formulary context (what is on the national list), not
  treatment guidance.
- `ng-drtb`'s bullets read as "v" and "Ø"; `ng-standing-orders` tables
  (history, examination, action, advice) read in reading order and carry no
  section labels (`headings: false`: its numbered lines are list items);
  temperatures print as "38.50C" (a superscript o) as in the PDF.
- `ng-scd`'s running header, set in spaced capitals, is dropped by
  `drop_lines` on pages 83-99.
- The 2017 cholera guide predates NCDC's new cholera case management
  guideline (being finalised in 2025, not yet published); the 2021 diabetes
  guideline is the latest found.

**Considered, not built (2 Dec 2026).**

| Candidate | Why not |
|---|---|
| Nigeria Standard Treatment Guidelines, 3rd edition (2022) | No official copy online (the Ministry's site, its media library and archives, WHO's medicines documentation); only the 1st (2008) and 2nd (2016) editions exist as archived Ministry files, both superseded. Request a copy from the Ministry (`ng-stg` stays `unknown`). |
| National TB, Leprosy and Buruli Ulcer Management and Control Guidelines, 7th edition (NTBLCP) | The text layer is OCR output that misreads doses ("ioomg", "zoomg", "soomg" for 100, 200, 500 mg) throughout the dose tables; guessing digits is not acceptable. `ng-tb` covers drug-susceptible TB from the 2021 TB/HIV guidelines and the 2022 child TB rapid advice; `ng-drtb` covers DR-TB. Ask NTBLCP for a clean PDF. |
| National Guidelines for Lassa Fever Case Management, 2nd edition (NCDC, August 2026) | Current, official (ncdc.gov.ng), but a scan with no text layer; the converter does no OCR. The 2018 edition it replaces is superseded. Ask NCDC for a text PDF, or OCR it with a human check. |
| National Guidelines for HIV Prevention, Treatment and Care (2020) | No official copy found (NASCP and NACA sites); a 2024 update was launched but not published online. |
| National Guideline for the Prevention and Management of Hypertension (FMOH&SW, 2023) | Only hosted by a partner (resolvetosavelives.org), not a gov.ng or WHO site. |
| Revised national antenatal care guidelines (launched 15 Apr 2026); pre-eclampsia/eclampsia guideline (launched 21 Apr 2025); obstetric and newborn service protocol (2026) | Launched, not published online. The 2017 ANC orientation package is superseded by the 2026 revision. |
| Nigeria IMCI chart booklet; iCCM guidelines | No official copy online (mirrors only). The Standing Orders cover under-5 assessment at PHC. |
| Nigeria Essential Medicines List for Children, 2nd edition (2024) | Official, but no text layer. |
| NCDC meningitis (2024), diphtheria (2025), mpox (2019), yellow fever (2019) guides | Outbreak preparedness and response guides, lower priority for the pilot; the 2024 meningitis guide has no text layer and the diphtheria file is titled a draft. |
| Typhoid / enteric fever | No national guideline exists (NCDC or FMOH). |

## U.S. federal guidelines (`us-federal-guidelines`)

**Owner decision, 1 Dec 2026:** support conditions beyond malaria now with
sources whose licence allows commercial use today: U.S. federal government
works, which have no copyright in the United States (17 U.S.C. 105). Library
content approved for loading by the product owner on the clinical lead's
behalf, 1 Dec 2026. Each document was checked for a public-domain statement
and for parts taken from third parties (tables or boxes "reprinted with
permission", "adapted from" or "source:" a journal or a society); those
parts are left out by the lock (`exclude_pages`, `drop_lines`), as are front
matter, reference lists and conflict-of-interest statements. Tables sourced
from other federal works (ACIP, USPSTF, CDC reports) are kept. A citation of
a fact ("Source: ..." under a dose footnote) is not reproduced material and
is kept.

All five were fetched on 1 Dec 2026. cdc.gov refuses automated downloads, so
the CDC reports come from CDC Stacks (stacks.cdc.gov), CDC's own archive,
whose records give "Rights: Public Domain".

| Document | Publisher, edition | URL fetched | PDF SHA-256 | Pages used | Left out (beyond front and back matter) | Rows |
|---|---|---|---|---|---|---|
| `cdc-sti-2021` Sexually Transmitted Infections Treatment Guidelines, 2021 | CDC, MMWR Recommendations and Reports 70(4), 23 Jul 2021 | https://stacks.cdc.gov/view/cdc/109048/cdc_109048_DS1.pdf | `c0f1c9da…2c663b60` | 3-137 of 192 | p. 109 (table 1, cervical screening, from Perkins et al., J Womens Health 2021); box 3, p. 61 (Saxon et al., Ann Intern Med 1987); box 4, p. 94 (Sobel et al., Am J Obstet Gynecol 1998); table 2, p. 113 (ASCCP consensus guidelines); table 8, p. 134 (Kellogg/AAP, Pediatrics 2005; Adams et al. 2018); references from p. 137 | 258 |
| `cdc-ltbi-2020` Guidelines for the Treatment of Latent Tuberculosis Infection (NTCA and CDC), 2020 | CDC, MMWR Recommendations and Reports 69(1), 14 Feb 2020 | https://stacks.cdc.gov/view/cdc/85553/cdc_85553_DS1.pdf | `46ed66d4…d89545c6` | 3-10 of 16 | acknowledgments and references from p. 10 | 14 |
| `cdc-npep-2025` Antiretroviral Postexposure Prophylaxis After Sexual, Injection Drug Use, or Other Nonoccupational Exposure to HIV, 2025 | CDC, MMWR Recommendations and Reports 74(1), 8 May 2025 | https://stacks.cdc.gov/view/cdc/177225/cdc_177225_DS1.pdf | `3d70688c…c5319294` | 3-47 of 59 | references pp. 26-31 (from "Conflict of Interest" on p. 26); appendix B and its references (pp. 48-58) | 65 |
| `nhlbi-scd-2014` Evidence-Based Management of Sickle Cell Disease: Expert Panel Report, 2014 | NHLBI, 2014 | https://www.nhlbi.nih.gov/sites/default/files/media/docs/sickle-cell-disease-report%20020816_0.pdf | `5523c6ab…a52108` | 29-110 of 161 (chapters 2-6) | exhibit 9, p. 82 (CKD stages, from Levey et al./KDIGO, Kidney Int 2005); the methods chapter (it reprints an ATS grading table, © 2012 ATS, pp. 25-26) | 92 |
| `nhlbi-asthma-2020` 2020 Focused Updates to the Asthma Management Guidelines | NHLBI, Dec 2020, NIH Publication No. 20-HL-8140 | https://www.nhlbi.nih.gov/sites/default/files/publications/AsthmaManagementGuidelinesReport-2-4-21.pdf | `e11e372b…57727618` | 20-108 of 322 (sections I-VII) | table II, p. 52 (FeNO interpretation, "Reprinted with permission of the American Thoracic Society, ©2019"); references and evidence-to-decision appendices (pp. 109-322) | 91 |

Full SHA-256s, the licence text as found and notes are in
`models/guideline-documents.lock`.

**Licence basis, as found.**

- MMWR (the three CDC reports), on each report's back page: "All material
  in the MMWR Series is in the public domain and may be used and reprinted
  without permission; citation as to source, however, is appreciated." CDC
  Stacks: "Rights: Public Domain". The STI guidelines have non-federal
  co-authors and the latent TB guidelines were written with the National
  Tuberculosis Controllers Association; both were published by CDC in MMWR,
  whose statement covers all its material.
- NHLBI (https://www.nhlbi.nih.gov/about/contact/trademark-branding-and-logo):
  "Unless noted otherwise, information posted on the NHLBI website within the
  nhlbi.nih.gov domain is in the public domain." "Generally, copyrighted
  materials will include a copyright statement." NHLBI "asks only that no
  changes be made to the publications ... and that the material ... not be
  used in any direct or indirect product endorsement or advertising": rows
  are verbatim excerpts with attribution, and every row says the publisher
  does not endorse MHAI. The asthma report was also published in the Journal
  of Allergy and Clinical Immunology (Elsevier); only NIH's own publication is
  used.

**Quality checks (1 Dec 2026, build server).** 520 rows (14 to 258 a
document; 30 to 479 words, median about 400); every row passes the library's
row check (closed metadata keys, nothing patient-shaped, no delimiter or
citation); none holds "©", "copyright", "reprinted with permission" or the
left-out sources' author names; ids `KB#9000001`-`KB#9000520`; rebuilt twice,
same SHA-256. Twelve synthetic clinician questions (gonorrhoea treatment,
syphilis with penicillin allergy, trichomoniasis, LTBI regimens and 3HP,
nPEP timing and regimen, penicillin prophylaxis and acute chest syndrome and
hydroxyurea in sickle cell disease, SMART and intermittent ICS in asthma):
the top dense match came from the expected document for 12 of 12.

**Known limits.** These are U.S. guidelines: drug choices and doses assume
U.S. availability and practice, not Nigeria's. The sickle cell report is
from 2014. An erratum to the STI guidelines exists, and one to the nPEP
recommendations (18 Sep 2025, MMWR 74(35):554, laboratory testing after
long-acting PrEP); the PDFs may predate them. Page numbers in rows are PDF
pages, not printed page numbers.

**Considered, not built (1 Dec 2026).**

| Candidate | Why not now |
|---|---|
| NIH/HHS HIV clinical guidelines (adult and adolescent ARV, perinatal, pediatric; clinicalinfo.hiv.gov) | The site refuses automated downloads (a browser challenge), and no public-domain statement was found to quote; the panels include non-federal members. The opportunistic infections guidelines are co-published with the HIV Medicine Association of IDSA, so not purely federal. The owner can download the PDFs in a browser and confirm the site's terms; then they are added in a 1.1.0. |
| CDC Yellow Book (typhoid, cholera, yellow fever, meningococcal disease, schistosomiasis, Lassa) | Published with Oxford University Press; web chapters only, no PDF to pin; written for travellers. |
| CDC Pink Book and immunization schedules | U.S. schedules (Nigeria follows its own programme); web chapters only. |
| CDC cholera and typhoid clinical guidance, CDC sickle cell pages | Web pages, no PDF to pin; the NHLBI report covers sickle cell disease. |
| ATS/CDC/IDSA drug-susceptible TB treatment (2016) | Co-published with societies in a journal: not a federal work. |
| JNC 7 hypertension report (NHLBI, 2003) | Federal, but superseded. |
| CDC Core Curriculum on Tuberculosis (2021) | A candidate for 1.1.0 (CDC Stacks 104503); its third-party figures not yet checked. |

## Where the artefacts live (build server, steven-reid)

`~/mhai-reference-library/`:

| File | Rows | SHA-256 | Pinned |
|---|---|---|---|
| `medref-1.0.0.jsonl.gz` | 23,654 | `d150e380…06e7` | yes |
| `local-formulary-1.0.0.jsonl.gz` | 34 | `081e0d2e…4744` | yes |
| `guidelines/who-malaria-1.0.0.jsonl.gz` | 455 | `2c75f177…8701` | yes (23 Nov) |
| `guidelines/ng-malaria-1.0.0.jsonl.gz` | 97 | `313db956…fb92` | yes (23 Nov) |
| `guidelines/us-federal-guidelines-1.0.0.jsonl.gz` | 520 | `239c47a5…4651` | yes (1 Dec) |
| `guidelines/who-pen-1.0.0.jsonl.gz` | 24 | `c26b8ab3…844f` | no (licence) |
| `guidelines/who-hearts-1.0.0.jsonl.gz` | 27 | `510d3a0a…506e` | no (licence) |
| `guidelines/who-imci-1.0.0.jsonl.gz` | 72 | `c1363e68…e9fc` | no (licence) |
| `guidelines/who-pocket-book-children-1.0.0.jsonl.gz` | 463 | `a5c345e1…7b65` | no (licence) |
| `guidelines/who-anc-1.0.0.jsonl.gz` | 212 | `7c8a3207…c16c` | no (licence) |
| `guidelines/who-pnc-1.0.0.jsonl.gz` | 279 | `f868aa82…55e4` | no (licence) |
| `guidelines/ng-tb-1.0.0.jsonl.gz` | 72 | `41f87779…304e` | yes (2 Dec) |
| `guidelines/ng-drtb-1.0.0.jsonl.gz` | 78 | `02619b21…7491` | yes (2 Dec) |
| `guidelines/ng-diabetes-1.0.0.jsonl.gz` | 101 | `4b3ac1c1…bd0b` | yes (2 Dec) |
| `guidelines/ng-scd-1.0.0.jsonl.gz` | 153 | `1824432a…396d` | yes (2 Dec) |
| `guidelines/ng-pph-1.0.0.jsonl.gz` | 32 | `1ccf9393…264d` | yes (2 Dec) |
| `guidelines/ng-newborn-care-1.0.0.jsonl.gz` | 36 | `718e91cc…ff52` | yes (2 Dec) |
| `guidelines/ng-cholera-1.0.0.jsonl.gz` | 40 | `2a505763…c491` | yes (2 Dec) |
| `guidelines/ng-standing-orders-1.0.0.jsonl.gz` | 258 | `bf6b1c72…2583` | yes (2 Dec) |
| `guidelines/ng-eml-1.0.0.jsonl.gz` | 84 | `604d16f5…e013` | yes (2 Dec) |
| `guidelines-src/*.pdf` | | the PDFs as fetched | |

All built with our pinned embedder,
`sentence-transformers/all-MiniLM-L6-v2@1110a243fdf4706b3f48f1d95db1a4f5529b4d41`.
