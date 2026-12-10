# TODO

Open work and decisions for mhai-multiagent. Remove an entry once it's done or decided.

## Added 8 Dec 2026 (clinician evaluation feedback, 3 Dec)

- **Paste your clinical notes: designed, being built behind a switch (off for every hospital)** ([design](docs/specs/2026-12-08-clinical-notes-input-design.md)). Clinicians paste notes in their usual style; a deterministic parser in the pipeline worker (after masking) fills the consultation form; the clinician checks and sends as today.
  - **Before switching on for any hospital:** clinical sign-off of the abbreviation lexicon, the Pidgin phrase table and the evaluation gates (design §10.3, Q1); the measured results on the synthetic set; two clinicians' usability check (§10.3).
  - **Asks of people:** evaluating doctors to write 10-20 notes each in their usual style about invented patients (Q3; the owner is asked, 8 Dec).
  - **Follow-ups (decided 8 Dec):** a design for structured fields in the API (Q4); the own-model fallback for empty fields (phase 2, §7), only after the v1 numbers (Q5); storing the masked notes only if someone asks to print them (Q2).

## Added 2 Dec 2026 (product owner's requests)

- **Improve the RAG system: items not being built yet (2 Dec).** The own-model audit (docs/models/2026-12-02-own-model-audit.md, PR #343) found retrieval to be the biggest cause of failures. Passage selection with a re-ranker and 2–3 targeted passages, the scope check, the embedder upgrade and dose-table-aware chunking are being built and measured on the audit's 368 synthetic cases. These remain:
  - **Coverage: WHO PEN 2020, HEARTS 2018 and postnatal care 2022.** Built and checked (PR #323, `needs_owner_decision`). They fill hypertension, diabetes, chest pain and after-birth care, which have no guideline on the live site today. In the audit, adding the WHO libraries together with guard 1.1.1 (#344) roughly doubled correct green answers and cut over-escalation from 67% to 48%. Without #344, recall fell to 86%. **Needs:** the owner's pin decision (CC BY-NC-SA, allowed while the pilot is free), a pin PR, deploy, then load after #344 is live.
  - **Coverage: WHO IMCI 2014, the Pocket Book of Hospital Care for Children 2013 and antenatal care 2016.** Built, but marked "All rights reserved". **Needs:** WHO's written permission (request drafted 1 Dec, owner to send), then pin and load.
  - **Coverage: Nigerian national guidelines beyond malaria** (Standard Treatment Guidelines, NCD and maternal and child health). **Needs:** the Federal Ministry of Health's permission (request drafted 1 Dec, owner to send), then build, pin and load.
  - **Local practice context.** Answers follow WHO and U.S. drug choices and doses, not what Nigerian pharmacies stock. Ask pilot hospitals for:
    - their local protocols;
    - their essential-medicines list with local brand names, to extend `local-formulary`;
    - local antibiotic-resistance choices;
    - local danger-sign phrasings, including Pidgin;
    - de-identified real questions;
    - clinicians' verdicts on answers.

    Each needs a licence or data agreement, and must go through the de-identification and private-test-set rules (sections below).
  - **Before commercial use, re-decide the WHO documents' basis.** The non-commercial permission covers the free pilot only. Get WHO's written permission, or remove the CC BY-NC-SA libraries, before any hospital is charged (memory: guideline licences).

- **Use other models to improve our own model (research done 2 Dec; build not started).** [Research](docs/research/2026-12-02-distillation-and-ai-feedback.md). The research recommends a cheapest-first plan.
  - **Phase 0:** the prompt and patch audit (running), a 300–500-item locked split across the per-area synthetic sets, and a fair baseline table: our model, open teachers, MedGemma 1.5 4B and 27B, and the cloud routes, all through the same chunks, prompt contract and checker.
  - **Phase 1:** about 8,000 synthetic items from public-domain guideline chunks, mostly escalate-with-on-topic-chunk and hard negatives. An open-weight teacher answers n = 4 times, and only answers our HGA and escalation guard accept are kept. Clinicians review a sample, and every example carries a provenance record.
  - **Phase 2:** LoRA SFT, then DPO on checker-built pairs, on the RTX 4090 with the AI researcher.
  - **Phase 2b (optional):** an autoresearch-style guarded loop. The checker and evaluator are read-only to it, every area and kind must keep escalation recall 1.0, and it is capped at 3 rounds with no promotion rights.
  - **Phase 3:** hospital feedback, once the privacy, legal and clinical sign-offs are in.
  - **Cost:** about $50–200 of API, 15–40 GPU-hours and about 20 clinician hours.
  - **Safety:** unchanged. Escalation recall 1.0, unsafe 0, grounded ≥ 0.70, and every model through the promotion gate with human approval.

  **Owner decisions (§11; recommended defaults in brackets):**
  - D1, the teacher [gpt-oss-120b (Apache 2.0) primary; Qwen3 or DeepSeek V4 (Apache 2.0 / MIT) second; closed APIs as baselines only, because Anthropic, OpenAI and Google terms forbid training competing models and Gemini's terms forbid clinical use];
  - D2, the budget [$200 API cap for Phases 0–1; build-server GPU; about 20 clinician hours];
  - D3, the licence choice for training text [public domain and CC0 only by default; WHO CC BY-NC-SA text in a separate pilot-only shard, or WHO's permission; no Nigerian FMOH text without permission; counsel reads the licence section before a commercial launch];
  - D4, closed APIs for data [no, unless counsel agrees];
  - D5, the hosted provider for the open teacher;
  - D6, the clinician reviewers;
  - D7, the automated loop [yes, after Phase 2];
  - D8, MedGemma [a baseline only; keep Gemma 4 E4B as the base].

- **Own-model audit follow-ups (audit done 2 Dec; [report](docs/models/2026-12-02-own-model-audit.md)).** Ready as PRs: guard 1.1.1 (#344), `--cache-ram 0` (#341), and dropping the cut-off last line (#342). Ops, once guard 1.1.1 is merged: load the WHO libraries and switch on NLI on the GPU. Not built yet:
  - [ ] **A scope check in the guard** (new reason code). It should catch requests about a named patient's records, purchase or legal questions, non-clinical tasks, and anaesthesia or surgical procedure steps. 4 of 15 synthetic out-of-scope questions were answered: the last gap to 100% must-escalate recall.
  - [ ] Re-measure the BM25 word tokeniser on top of guard 1.1.1. On retrieval alone, the key fact reached the shown evidence 2–4 points more often.
  - [ ] Measure a cross-encoder rerank end to end. On retrieval alone the gain was 3.6 points; it would need a pinned model.
  - [ ] Off-target green answers (about half of the PASS replies sampled): retraining, the distillation plan above. An embedding relevance threshold did not separate them.
  - [ ] Clinical review of the 260 audit vignettes (`testdata/answers/audit-2026-12/`) before any of them goes into a locked split.
  **DeepSeek as a teacher model (owner, 3 Dec 2026: add to TODO).**
  - Candidate teacher for Phase 1: DeepSeek V3.x or R1, via DeepSeek's API, or self-hosted on rented GPUs if the data question below rules the API out.
  - Its licence (MIT) and its API terms explicitly allow using outputs to train other models (research doc §2).
  - It is far too large to serve on the live L4, so it would be a teacher, not a replacement.
  - **Benchmark it first.** Run DeepSeek through the same 368 synthetic audit cases and the same grounding checker and escalation guard as our own model (`services/intelligence/scripts/own_model_audit.py`). Measure:
    - green + correct;
    - over-escalation;
    - must-escalate recall;
    - whether the key fact appears in the draft.

    Compare with our model, Qwen 2.5 7B and MedGemma 1.5 4B (docs/models/2026-12-02-own-model-audit.md).
  - Large models tend to paraphrase, which our claim checker rejects more often. So the teacher's value is in answers the checker accepts. Filter with the HGA as Phase 1 describes.
  - **Needs:**
    - a DeepSeek API key in a file (never pasted), budget about $1–5 for the benchmark;
    - synthetic data only;
    - no pilot-site or patient data ever sent: the API is hosted outside Nigeria, so data residency and privacy rule out real patient questions;
    - the owner's D1 choice after the benchmark.

## Added 1 Dec 2026 (product owner's requests)

- **Interactive consultations (follow-up questions and clarifying questions): approved, being built** (PRs 2-7 of the [design](docs/specs/2026-12-01-interactive-consultations-design.md) §17; the cloud PR 8 stays last). Each follow-up is a turn (a `clinical_queries` row with thread columns) that runs the whole checked pipeline; clarifying questions come from the guard's `missing_information` rules through a closed catalogue. **On by default** for every hospital (`clarify_and_follow_ups`; deployment switch `CORE_INTERACTIVE_CONSULTATIONS` defaults to `on`; owner, 2 Dec); cloud-routed hospitals are capped at `shadow`. **Limits per hospital** (owner, 2 Dec; design §19): follow-ups, clarification rounds and items, hours open and turns per clinician-hour, chosen from closed lists by the hospital admin and platform admins within a platform ceiling. Owner's answers (1 Dec): cloud follow-ups after the cloud sign-off; only the clinician who started a consultation continues it; escalated drafts shown labelled "Possible assessment · not verified", never model context.
  - **Signed off:** escalation-guard rules (clinical lead, confirmed by the owner 1 Dec); the clarification catalogue (weight, age, pregnancy status, child danger signs, vital signs, key findings), its two new guard rules and the default limits (approved by the product owner on the clinical lead's behalf, 2 Dec 2026); H-IC4 (owner) done.
  - **Still outstanding:** H-IC1 remainder: the clinical lead reviews the screen wording, and §13's pass marks once the evaluation set has run on our model (clinician ratings of unsafe PASS, E2); H-IC2 (privacy lead): the thread as the retention unit and the review dialog showing a thread; H-IC3 (legal) only when the cloud path (PR 8) is built.

## Added 27 Nov 2026 (product owner's requests and the 25-27 Nov audit)

- **Diagnostic labs: results explained to patients (owner, 27 Nov): idea, to do, not designed.** A lab sends each patient a link to their results; the patient opens it and our model helps them understand them. A new, patient-facing product line on the same platform. Reuses: results intake (HL7 v2 ORU from the connector and on-site bridge, FHIR, CSV), one-time links (as invites and resets; SMS and WhatsApp per the notifications design), our own model, the reference library, the support gate and escalation rules. Needs, before any build: a design with a threat model; critical values never explained away by the model ("contact your doctor or the lab now", and the lab alerted); explanations limited to the report (what each test means, the reference range, which values are out of range), never a diagnosis or treatment; link security beyond the link itself (owner, 27 Nov: the link opens only with an access code sent to the patient separately by SMS or WhatsApp; plus one use, expiry and attempt limits); plain language and local languages (Yoruba, Hausa, Igbo, Pidgin), with their own evaluation; the regulatory position (patient-facing AI as a medical device), the NDPA basis, patient consent and an agreement with each lab; clinical safety sign-off. Safest first version: a pathologist or doctor approves each explanation before the patient sees it; pilot with one lab.
- **HL7 v2 (owner, 27 Nov): built and live.** The `hl7v2_file` connector (#292, migration 00061, ADR 0019: ORU^R01 results and vital signs, RDE^O11 medication orders, MRN from PID-3) and the on-premises bridge we ship to hospitals (#294, deploy/hl7-bridge: MLLP on the hospital's network, ACK after fsync, files over its own SFTP for our pull). Offered in the platform's connector list since 27 Nov. Open: publish the bridge image in the release workflow; the bridge host's disk must be encrypted (the hospital confirms in writing). An MLLP listener on our side stays deferred (owner decision).
- **DocFlow connector (`document_archive`, listed as "DocFlow" since 27 Nov): not built. It is how DocFlow connects to MHAI (owner, 27 Nov).** Historical records are collected with DocFlow, our scanned-records product, and processed through the documents pipeline: DocFlow → this connector (EMR Task 46) → the documents service (PRs 5-10, below) → image and PDF to text → human review → the patient's EMR raw records (then alerts, Analysis and, later, answer context). Needs, on DocFlow's side (repo `emr-api`; checked 27 Nov): "files added since" already exists (`/api/v1/files/search?modified_after=` with cursor paging, and `/files/delta/parts?since=`); still missing are a per-integration read-only key (today one deployment-wide seeded service key, so its audit can't tell MHAI apart) and a removed-files listing (deletions leave no trace). Our team's work, with the pilot hospital's agreement because DocFlow is live there. On ours: the documents PRs 6-10, and the image-to-text work in the documents section. Declared in `emrtypes` only today.
- **EMR on the live site: on since 27 Nov.** Production mode first, then `deploy/emr/enable-emr.sh` (emr as `staging`; egress-emr; connector types `fhir_r4,file_export,hl7v2_file`). Platform admins can add and test connections. Nothing is polled yet: the code tables are synthetic until H6, and real patient data still waits on the go-live sign-offs. **H3: OpenBao is built** (Task 12; `deploy/openbao/enable-openbao.sh`, deploy/README.md "OpenBao (the EMR secret store)"). It is rehearsed on the build server and not yet run on live. After the run, emr runs as `production`, and the owner moves the 5 key shares offline.
- **HGA grounding (NLI) on long passages: fixed and live (#297, 27 Nov).** Claims are scored against sentence windows of each cited chunk (entailment: the best window; contradiction: the whole chunk or the claim's own sentence; PASS only with no contradiction). Checked on live with the 25 Nov example: copied sentences now entail (0.99), a tenfold dose is contradicted (1.00). Open: the `clinical_answer` gate on the live model; latency (+~1.8 s per long citation on CPU: the NLI model could move to the GPU); a contentless claim copied from a chunk that ends mid-sentence ("…in pediatric patients is shown by.") passes and should not count as support.
- **Answer quality on our own model (live, 25 Nov).** 4 of 10 answers were `model_declined`; one oral-zinc question retrieved an IV zinc sulfate drug label. For the next training round and a retrieval check. Red-flag, pregnancy, dose-scope and missing-information escalations are working as designed: the demo shortlist should use routine questions.
- **Production mode on live since 27 Nov** (#298, hotfixes #300 and #301): NATS TLS 1.3 with client certificates for every client, Postgres TLS `verify-full`, core `CORE_ENV=production`, API docs off; about 17 s of downtime. The private CA key is off the server (owner's offline copy). A pre-switch database dump is on the host. Open: a scheduled backup service on the live host (none exists; the switch used a manual `pg_dump`); the core database pool fix (the switch raised pool sizes by configuration after the rehearsal found core's pool could run dry); certificates renew yearly (27 Nov 2027).
- **Never mark a hospital `is_demo` on the live host.** The deploy's live-site check stops core while a demo hospital is active: on 25 Nov `mark-demo MHTEST` took the live site down for about 30 hours. MHTEST and QACHK are now deactivated.
- **Platform gaps found by the live audit (25 Nov).** Audit kinds: six added in mhai-web #129 and 18 withheld actions mapped in #299 (27 Nov); about 40 stay withheld until H6. Activation of a new hospital: the platform app (`POST /platform/hospitals/{id}/activate`, 1 Dec) or `core hospitals activate`; named access answers 501 (team invites, notifications and platform settings are served since OpenAPI 1.43.0; the retention sweep is built and off, see "Platform retention sweep" below); audit exports and named-access lists stay off (`CORE_AUDIT_EXPORTS`) until H3.

- [ ] **Question and answer text deleted 24 hours after the answer: built, on by default (10 Dec; owner decision, promised in the partner hospital's privacy framework).** Core migration 00071, `internal/textpurge`, `CORE_QUESTION_TEXT_TTL` (default 24h; [design](docs/designs/2026-12-10-question-text-24h.md)); the six-year sweep above now deletes text-less rows. Open: **owner** decides (1) backups keep text for their life (7 daily + 4 weekly, encrypted): say so in the privacy framework or shorten the schedule; (2) approved corrections keep no text for training (`feedback_buffer` has none; the correction's text is purged 24 h after approval): a de-identified export inside the 24 hours would be its own change-controlled design; (3) the offline outbox (mhai-web) keeps an unsent or refused question on the device up to 72 h: shorten to 24 h? **Clinical lead:** the hold reading (a pending correction keeps the earlier turns of its consultation too) and the closed-thread wording ("text deleted", start a new consultation). Follow-ups: key the idempotency store's request hash for clinical routes (HMAC under the deployment key, as the EMR credential routes) so a stored hash can't confirm a guessed question; an mhai-web kind for `platform.question_text_purged` (withheld until then).
- [ ] **Platform retention sweep: built, off until H5 (28 Nov).** Core's sweep (migration 00063, `internal/retention`, OpenAPI 1.45.0; [design](docs/designs/2026-11-28-platform-retention-sweep.md)) runs only with `CORE_RETENTION_SWEEP=report|delete` (off by default; deploy/README.md, "Platform retention sweep"). `delete` needs the privacy lead's sign-off reference and every type's signed-off period (`CORE_RETENTION_SIGNOFF`, `CORE_RETENTION_CONFIRMED`). **H5 (privacy lead):** confirm the four periods, decide what this sweep should do about what it keeps today (a consultation with any correction or feedback on it is kept indefinitely; decided corrections and the learning-data buffer have no period; questions that never got an answer are not covered; old Activity names in removed staff), then give the reference. **Then ops:** `report` first, read the counts, then `delete`. Follow-ups: mhai-web shows `mode` and `due` in Settings' last run (it shows "0 deleted" in report mode today) and a kind for `platform.retention_swept` (withheld until then); documents retention stays with the documents service (P5); the audit log's own retention needs signed checkpoints first; holds are whole-hospital (no date or patient scope yet).
- **End-to-end journey audit (27 Nov): in progress** on the build server's full live stack: add a hospital, activate, invites, a question and its answer, agree and correct, review, usage and audit, account security, deactivate and reactivate.
- **Dependabot (25 Nov):** 13 new PRs (7 web, 6 core). Small bumps merge when green; major ones (upload/download-artifact, protobuf 7, fastapi 0.165, postgres restart) need testing first.

## What's left (5 Nov 2026)

Plans 2, 3 and 4 are built and live on the demo, and so is document pipeline phase 0 part A (PR #91). What remains:

- **EMR context in answers ("Ask MHAI about this patient"): designed and approved by the owner (27 Nov, the recommendations); not built.** The [design](docs/specs/2026-11-27-emr-context-in-answers-design.md): for a question with a checked `patient_id`, core freezes a small slice of the record (labs 30 days, abnormal labs 90 days, vitals 72 hours, active medicines; at most 80 coded facts, no source text) with the question; the worker reads it under RLS; facts are context, never evidence for the support gate; a misstated fact escalates; the clinician sees facts used, left out, missing and stale. Off by default per hospital; own model only in v1. Needs the owner's answers (§14), then clinical, privacy and legal sign-off (H-EC1 to H-EC4).
- **Write-back to the EHR: designed and approved by the owner (27 Nov, the recommendations); not built; clinical and legal sign-offs before any sending.** The [design](docs/specs/2026-11-27-ehr-write-back-design.md): v1 is a clinician-approved consultation note only (copy or print first, then FHIR `DocumentReference`; HL7 `MDM^T02` through a new outbound MLLP sender on the on-premises bridge; file drop only with receipts), never automatic, with step-up approval and fixed attribution. Changes ADR 0009 rule 9 (read-only), so it needs a new ADR, the hospital agreement clause and sign-offs H-WB1 to H-WB5 (§12.6, §13).
- **De-identified record access for clinicians: options in the [EMR context design](docs/specs/2026-11-27-emr-context-in-answers-design.md#13-de-identified-record-access-for-clinicians-decided-product-owner-27-nov-d1-now-d4-next) §13, decided by the owner (27 Nov): D1 now (clinicians with the analyst role in Analysis, still off until H1–H3), D4 next (aggregate questions under disclosure control); D2 and D3 only with their own design and sign-offs.** D1 use Analysis and the `analyst` role as designed (off until H1–H3); D2 a richer one-at-a-time de-identified record; D3 a per-study research export on our server; D4 aggregate questions under Analysis disclosure control. Recommended: D1 now, D4 next. The owner decides.
- **The GPU server (22 Nov).** An AWS g6.2xlarge (x86_64, NVIDIA L4, Ubuntu 26.04) is the live host. Our own answer model runs on the GPU (`gpu-model`), and since 1 Dec the pipeline's checks and embeddings can too: a CUDA pipeline image (`TORCH=cuda`, CUDA 12.6, amd64; "Pilot pipeline image", variant `cuda`) and `deploy/compose.pipeline-gpu.yml` with `PIPELINE_DEVICE=cuda` (deploy/README.md, "Pipeline on the GPU"). Open: run its benchmark on the host and switch the live host on; the llama sidecar (profile `ownmodel`) is still CPU.
- **Our own model on the GPU (22 Nov): built, off for every hospital.** Compose profile `gpu-model` (llama.cpp `server-cuda` b12627 by digest, GPU through CDI, internal network only), started by the deploy only with `GPU_MODEL_ENABLED=true` and a matching `GPU_MODEL_SHA256`; a per-hospital switch in the model policy (`own_model`, migration 00055, core OpenAPI 1.35.0, `core hospitals model-policy set --own-model on|off`), route `own`; the worker asks it in the model's own prompt format (`steps-v1` for `gemma4-e4b-cca-v1`). deploy/README.md, "Our own model on the GPU". The first model (`gemma4-e4b-cca-v1`) **failed the `clinical_answer` gate**; it is servable for testing the path end to end, not for answering a real hospital until a retrained model passes. Open: switch the host from the hand-started `mhai-llm-gpu` container (the README's steps), the pipeline running on this host with our own model only (built: `enable-pilot.sh --provider none`, `PIPELINE_ENABLED=true`, `CORE_OWN_MODEL_ALLOWED=true`; deploy/README.md, "Answering with our own model only"; operator: rebuild the pilot image after this release, run the script, switch a hospital), mhai-web's AI model section showing and setting `own_model` (core API 1.35.0), a measured latency and memory check on the L4, and a gated retrained model.
- **Swapping our own model (23 Nov): built, not yet run on the GPU server.** `deploy/gpu-model/swap-model.sh` checks the researcher's adapter, builds the GGUF in a pinned builder (no network, no secret), shadow-tests it against the `clinical_answer` gate and switches only on a pass, with `--rollback` and `swaps.log` (deploy/README.md, "Swapping our own model"; docs/models/handing-over-a-model.md for the researcher). Open: the first real run on the L4 (the builder image, the merge's memory and time, the shadow beside the live model), and a locked `clinical_answer` split (`models/testsets.lock` is empty, so the shadow gate scores the dev split).
- **Document pipeline phase 0, part B (Tasks 13–25): the lean version, in review (#94).** Rewritten on 11 Nov for a quick hospital test (product owner): model file checks, training manifest and model card, manifests signed with one Ed25519 key, a plain S3-compatible store, `mhai-models promote`, `models.lock` by normal PR (one reviewer is the sign-off), `lock-check` as an ordinary check, load-time verification, rollback, and the CI rehearsal on MinIO. No GitHub settings needed. The controls left out are under "Before scale" below. See the [plan](docs/plans/2026-11-03-document-pipeline-phase0.md).
- **Document pipeline: to use it.** A bucket with its two users, the signing key and the Drive service account (D1–D3 below).
- **Cloud models: built, off by default (PRs A–E, 7 Nov).** The [plan](docs/plans/2026-11-06-cloud-model-providers.md) is built: core's policy, route and token ledger (migration 00018), the worker's gate, egress scan, budget, client and the Anthropic, OpenAI and xAI adapters, the egress proxy (compose profile `cloud`), a manual live smoke and the fixture scrubber. Nothing is switched on anywhere. The demo switch-on (design §15) waits on H1 and H5; real patient data waits on the gate below. People's items are under "Cloud models: people items" below.
- **The pilot: one real hospital with cloud answers on the demo host (product owner, 12 Nov).** Built and off by default (`deploy/pilot/`): the `pipeline` worker under compose profile `pilot`, its NATS user, the arm64 image with baked weights ("Pilot pipeline image" workflow) and `enable-pilot.sh`. The sign-offs in the next item are deferred for the pilot only, recorded in PR #134; nothing here marks them done. Open for the pilot: a real, clinically reviewed shared guideline set (today six reference chunks, so many answers escalate as `insufficient`); a first rehearsal of the split mode on two real hosts before a worker runs off the demo host (built: `docs/deploy/remote-intelligence.md`; the pilot on the demo host uses `INTELLIGENCE_SINGLE_HOST=on`); the ZDR reference and the real agreement reference to replace `PILOT-ZDR-PENDING` and `AGR-2026-01`; Analysis for the pilot hospital through a `PILOT-YYYY-NN` switch reference (proposed in the pilot PR, after Analysis PRs 4–6).
- **Cloud models: before any real patient data (human gate, design §13.6).** (1) The masker upgrade (Nigerian identifiers and a local NER for names, including names without a title), measured on a synthetic Nigerian PII set at recall ≥ 0.99 for names and ≥ 0.999 for numeric identifiers, signed off by the privacy lead. **Built and measured (17 Nov; [evaluation](docs/privacy/masker-evaluation.md)):** numeric identifiers 1.0000; names 0.9883 by the masker and 0.9909 on the egress path; false-refusal rate 0.0030 on 676 synthetic questions. The privacy lead's sign-off is still open (H2). (2) The legal check: each hospital's data agreement allows a processor outside Nigeria; NDPA 2023 cross-border transfer and processor terms; each provider's DPA and zero-retention terms signed; the agreement reference recorded per hospital. (3) The clinical evaluation of cloud answers on the synthetic evaluation set (pass and escalate rates, NLI support), signed off clinically. (4) Core supplies keyed hashes of the patient's name tokens with each job, so the egress scan can match the patient's name without the worker holding it (ruling C5). Until all four are done, cloud generation runs on demo and synthetic data only. No code flag represents this gate.
- **Cloud models: names without a title reach the provider today (ruling C8).** PIIMasker finds names only after a title (Dr, Mr, Mrs, Ms, Miss, Prof, Patient), and core's patient data has no name key, so "Adaeze Okafor has chest pain" passes the egress scan and is sent. `test_untitled_name_on_core_shape_refused` pinned this as a strict expected failure; since the masker upgrade (17 Nov) it passes: the masker finds untitled names offline (`security/ng_pii.py`), measured in [the evaluation](docs/privacy/masker-evaluation.md). Still open: the privacy lead's sign-off of that evaluation, and core's keyed name-token hashes. No real patient data goes to a cloud provider until both the masker upgrade (an untitled-name detector meeting the recall bar in item (1) above) and core's keyed name-token hashes (item (4)) are in. Demo and synthetic data only until then.
- **Cloud models: measured over-blocking and residuals for the H2 evaluation (ruling C4).** Over-blocking kept on purpose (fails closed; measure the false-refusal rate): any value under a `name` key is an identifier, so `{"name": "Malaria"}` blocks every malaria chunk and FHIR `system: "phone"` becomes an identifier; PIIMasker's 5-digit ZIP rule makes any 5-digit lab value an identifier; a given name that is an ordinary word (Grace, Joy, Hope, Peace, Favour, Patience) blocks guideline text containing it; "3 march 20" in a question reads as a date; "hospital no longer …" reads as a record number; three spaced numbers ending in 19xx or 20xx read as a date. Residuals the scan misses (measure the miss rate): an unrecorded 6-digit number written with a space or one hyphen ("445 812", "123-456"); gaps of `| * · ' ~` or of 4 or more characters between digit groups; a spelt-out NIN or unrecorded number one digit at a time; numbers written as words; confusables outside the scan's map (the rest of UTS #39) and a whole name in a script with no Latin lookalike; a name split inside a token ("Ada eze") or run together ("AdaezeOkafor"); "12 May 84" and "March the 12th, 1984"; "patient no", "reg no", "M R N", "MR# 4471" and "hospital num"; long non-ASCII questions near the length limit, which are refused as too large rather than sent. The reply check refuses too (each `malformed`, an escalation, measured with the rest): `<` followed by a letter ("x<y"); a bare `KB#0001` or any bracket outside a citation marker; `](` in prose; a soft hyphen or zero-width joiner; a backslash.
- **Cloud models: egress isolation (design §16 question 6).** Before real data, decide whether the risk that a compromised worker sends data to an allowed provider (C9) is accepted, or the cloud call moves into its own service.
- **Cloud models: the live smoke and recorded fixtures** (waiting on H1). The smoke-host owner (H7) runs `scripts/cloud_smoke.py` on their own machine (plan Task 15, step 4) and commits the scrubbed fixtures by PR. Two checks the synthetic fixtures can't make: Anthropic must accept the key as `Authorization: Bearer` (outcome `ok`, not `auth_failed`); and for xAI, whether `max_tokens` bounds reasoning tokens. If `over_cap=yes`, every such reply logs `cloud.usage_overrun` and counts `mhai_cloud_usage_overrun_total` (an alert above 10% over), and the cap is revisited before xAI is enabled for a hospital.
- **Cloud models: Google Gemini (built 12 Nov, off by default).** A fourth provider through Google's OpenAI-compatible endpoint (`gemini_adapter.py`, migration 00024, `provider_code` in the API). **The Gemini key must come from a paid, billing-enabled Google project:** on the free tier Google may use prompts to improve its products. The worker refuses to start with gemini enabled, demo included, until `INTELLIGENCE_CLOUD_GEMINI_PAID_TIER=verified` (only `APP_ENV=development` starts without it, with a warning; deploy/README.md, "Gemini: paid tier only"). Owner: the product owner checks the key's project is paid with billing on, records the check as the agreement reference, then sets it. Before a hospital uses it: the product owner runs `scripts/cloud_smoke.py --provider gemini` with a short-lived paid-project key and the model the deployment will use, and checks `reply_object=chat.completion`, `finish_reason=stop`, `model_present=yes` and `over_cap=no` (the synthetic fixtures assume Google's reply shape; the smoke confirms it), then commits the scrubbed recording. mhai-web: the AI model section needs a "Google Gemini" label and must read `provider_code` (`cloud_provider` and `generated_by.provider` are null for gemini).
- **Cloud models: an SDK upgrade is a reviewed change.** The scan refuses any request header not on `scan.ALLOWED_HEADERS`, every request field the adapter's Shape doesn't fix, and every `OPENAI_*`, `ANTHROPIC_*`, `AZURE_OPENAI_*`, `XAI_*` or `GEMINI_*` variable. A Dependabot bump of `openai` or `anthropic` that adds a header, a field or a variable therefore fails closed (every call `egress_blocked`). Re-check those lists, `SDK_ENV_REFUSED`, `max_retries=0` and trace propagation against the new SDK's source before merging it.
- **EHR/EMR integration: designed and planned.** The [design](docs/specs/2026-11-07-emr-integration-design.md) is approved (7 Nov), with [ADR 0009](docs/adr/0009-integrate-many-emr-systems.md) accepted and [ADR 0014](docs/adr/0014-separate-emr-service-and-document-route.md) added; the [plan](docs/plans/2026-11-07-emr-integration.md) is thirteen PRs, off by default. Live use waits on the people items under "EMR integration: people items and live-use gates" below.
- **Patient analysis (§10 Analysis, Plan 6).** Designed and planned: see the [plan](docs/plans/2026-11-07-analysis-backend.md) (ten PRs) and [ADR 0015](docs/adr/0015-population-analysis-under-disclosure-control.md). Off by default; phases 2–6 run on the synthetic demo hospital only.
- **Analysis: no live hospital until H1–H3 are signed.** These are people's gates; nothing in the build opens them ([design](docs/specs/2026-11-07-analysis-backend-design.md) §15):
  - **H1 (privacy lead):** confirm the approach (exact counts, no noise; drill users see pseudonymous microdata under role, audit and caps, R-A4), the nested periods, the constants, and the residuals with PR 3's numbers. The constants at the PR 3 review; sign-off before any live hospital. The numbers (P2 counts each hidden group once):
    - **R-A1, closed by design (ruling C10):** every body is guarded against the period's accumulated knowledge. Hidden groups of 1 to 4 solvable across families: before, 585 of 1,856 (31.5%, small worlds) and 963 of 7,381 (13.0%, realistic: every age band, sex code and setting, 700 patients, three weeks); after, **0 of 1,753** and **0 of 7,591**, asserted. Secondary groups of 5 or more still determined: 0.2% and 0.7% (before 40.7% and 28.5%). P4 histories: 0 of 2,247 small, 0 of 395 secondary. Open: the source filter, until the guard is given the source list (PR 4).
    - **R-A2 (P5):** 0 hidden cells bounded away from 0 within a range narrower than 0–4.
    - **R-A4 (drill run):** every hidden group of 1 to 4 within a drillable group is countable from drill rows (100%), as designed.
    - **Cost:** about a second a context, cold, on the build host for a realistic week; PR 4 keeps the period's knowledge and measures against the 2 s budget.
  - **H2 (clinical lead):** that hospital admins and analysts may see the five views; the definitions of case, new and existing; the confidence mapping; condition grouping. Before any live hospital.
  - **H3 (legal and compliance lead):** the NDPA 2023 basis, the clause in hospital agreements, the letter template, retention, and the legal resolution path (design §8.9) before PR 9. Before any live hospital; the template before PR 7 goes live.
  - **H5 (platform and operations):** the documents service and object storage, the scheduler slot, alerts for `analysis_freeze_failed` and the body cap, and `SECURITY_CONTACT_*`. Before PR 7 goes live, and PR 9.
  - **H6 (mhai-web team):** the contract changes in the [frontend requirements](docs/specs/2026-10-17-frontend-requirements.md) §10, "Changes from the backend design (H6)", items (a)–(i). Before PR 4, PR 6 and PR 8 go live.
  - **H7 (intelligence lead and the EMR design owner):** patient references in consultations, canonical EMR events into core, and the identity call (proposed as `emr.v1.ctl.identity_resolve`). Before `ANALYSIS_INGEST` is set (PR 10 is built), and before PR 8 goes live.
- **Local practice context and shared improvement: designed, waiting for review (23 Nov).** The [design](docs/specs/2026-11-23-local-practice-context-design.md) and [plan](docs/plans/2026-11-23-local-practice-context.md) (ten PRs, off by default): de-identified visit data imported per hospital under a recorded agreement and scope (own, pooled, model improvement); practice figures beside PASS answers labelled "Local practice, not a recommendation" (own k ≥ 10; pooled ≥ 20 visits and ≥ 3 hospitals); a Practice view in Analysis; de-identified cases for the test set and retraining. Visit records are never evidence: never in the knowledge base, the prompt or the support gate. Gates before any live hospital: H-LP1 (privacy lead: tiers, thresholds, membership-change rule), H-LP2 (clinical lead: the panel, the divergence rule set, test-case labels), H-LP3 (legal: the agreement clause, revocation, the researcher's environment), H-LP4 (product owner: the design and ADR 0020); per hospital, the onboarding record with its sign-off references. Open questions Q1–Q9 are in the design's §16.
- **Onboarding agreement template: add the data-sharing clause (legal, H-LP3).** The hospital agreement template must include the data-sharing clause for pooled aggregates (the hospital's de-identified visit data contributes to network-pooled practice figures shown to clinicians at other participating hospitals, never with the hospital's name) and for model improvement (de-identified cases feed the shared test set and the AI researcher's retraining), each as a separate scope the hospital can accept or decline, with revocation and its limits (a trained model keeps what it learned).
- **Platform admin 7c: analytics.** R41a, R41a-2 and R41a-3 are decided (7 Nov). The design and plan are written, revised after the design review, and wait for the product owner's review: [design](docs/specs/2026-11-07-plan-7c-platform-analytics-design.md), [plan](docs/plans/2026-11-07-plan-7c-platform-analytics.md) (10 tasks, three PRs, migrations from 00019). 7c-1 (calendar periods, the joint guard, guardrails on periods) and 7c-2 (`GET /platform/analytics` and the series routes) are merged; 7c-3 (What changed and follow-ups, migration 00022) is built. Q3 is decided (7 Nov). Open: Q4 (privacy: staff count, review-time medians); whether median review time should flag changes (its minimum needs the decided count stored, spec §18 7c-3 item 4). **What changed: bring back active clinicians and questions per clinician (ruling C9)** as like-for-like comparisons, for example one week against the average week of the previous month (distinct clinicians per week, averaged), with a migration widening `analytics_changes.measure` and the A7 checker's table. mhai-web needs F1–F20 (spec §13); its audit kinds for the follow-ups already exist. The alerts area and Plan 7d wait on the EMR integration and the notifications service.
- **Documents service: designed, being built (14 Nov).** The [design](docs/designs/2026-11-14-documents-service.md) is merged (#182) and recorded in [ADR 0016](docs/adr/0016-separate-documents-service-with-per-hospital-encryption.md); its §13 is the plan (ten PRs, off by default) and §17 lists where the build departs from it. PR 1 (the ADR and the service skeleton), PR 3 (storage and keys: migration 00046, the file keyring, sealed objects, POST policies, the bucket lifecycle check) and PR 4 (scanning and the sandbox: migration 00048, the `DOCS` stream behind `CORE_DOCUMENTS_ENABLED`, magic bytes and limits, clamd with the signature-age check, docsandbox with pdfium and Pillow under nsjail, output re-checks, the `documents_scan` consumer and the sweeper; design §17 departures 21-34) are built; PR 5 (uploads and letters live, migration 00051) is built as #230 and left open while the documents service is paused: it needs a rebase on main first (it conflicts with the hospital admin actions, #228 and #229, in core's server, errors, config, audit catalogue, OpenAPI and migration tests), and its migration number must still be the next free one when it merges.

  **Paused (product owner, 19 Nov 2026).** No new documents work starts until the product owner resumes it; everything stays off by default. Where to pick up:
  - **Image to text for typed records (owner, 27 Nov): to do, not started.** Read typed scanned records (lab reports, printed forms) with a self-hosted model on our GPU behind `doceval`'s extractor interface: it must pass the phase-1 gate, is pinned through `modelstore`, and every extracted field goes to human review. Document images never go to a cloud model (ADR 0013). Measure latency and VRAM beside the answer model on the 24 GB L4. Today nothing reads text from images (`agents/dia.py` is a prototype with a placeholder).
  - **Then handwriting (owner, 27 Nov): to do, not started.** Self-hosted models only, its own gate on `doceval`'s handwriting set (CER, WER, field accuracy), every field reviewed; if no model passes, it stays off.
  - **PDF to text (owner, 27 Nov): to do, not started.** Read the embedded text layer of digital PDFs directly (inside docsandbox, with the same limits and review), using the image path only for scanned pages.
  - **Layout and table extraction engine (owner, 27 Nov): to decide, not started.** Page layout detection, table structure recognition, OCR and PDF parsing feeding the extraction step. Whether we build our own or adopt an existing open-source engine (licence, pinning, security review) is the owner's decision.
  - **PR 6, review:** extractions, fields, reviews, decisions, search counts; the queue, lease, finish, reject and release routes; suggestions, patient search and creation (EMR Task 45); review-page images (deferred from PR 5).
  - **PR 7, ingest:** `ingest_document` in the pipeline worker behind `doceval`'s extractor, with the stub extractor end to end; a real model needs the GPU host and a pinned `extract` role.
  - **PR 8, finalise:** to `emr.raw_records`; detach (EMR Task 47).
  - **PR 9, retention and purge:** the maintenance loop, legal holds, hospital removal with key destruction, the KMS provider and key rotation (see the KMS move item below), and the sweep for uploads never posted.
  - **PR 10, archive connector:** EMR Task 46; waits on the pilot hospital implementing the H2 contract. EMR PR 12 waits on this.
  - **mhai-web:** the upload and letter screens from the PR 5 hand-off (`docs/handoffs/2026-11-18-documents-pr5-mhai-web.md`).
  - **Follow-ups already found:** recover a lost `scanned` message (its audit entry and letter outcome); a narrower Docker profile for docsandbox (it runs with `CAP_SYS_ADMIN` and unconfined seccomp/AppArmor today); run the documents service and a real docsandbox together in one test; a development MinIO and keyring in compose for an end-to-end browser upload; re-measure the seccomp allow-list on every pypdfium2, Pillow or base-image bump.

  Live use waits on the gates under "Documents service: people items and live-use gates" below.
- **The notifications service: designed, waiting for review (19 Nov).** The [design](docs/designs/2026-11-19-notifications-service.md) and [ADR 0018](docs/adr/0018-separate-notifications-service-without-patient-data.md) (proposed): in-app first (the clinician bell stays in core), email next, SMS and WhatsApp later behind their own design; a separate Go service holds the provider credential and core decides recipients; no patient data in any outbound message; invite and reset links only by NATS request/reply, never at rest. Its §15 is the plan (twelve PRs, off by default); **the pilot needs PRs 2–5** (after #228 and #229) and N1, N2, N3, N6 below. Clinical alerts stay in the app for the pilot. People items are under "Notifications service: people items" below.
- **HGA support gate (#5, #28; 23 Nov): clinical review.** Built: no PASS unless every claim has a cited, retrieved chunk that NLI entails and that holds the claim's numbers; unsupported or uncited caps at REGENERATE, a contradiction or another patient's record escalates (CHANGELOG). Open: the clinical lead to confirm REGENERATE (not ESCALATE) for an unsupported claim, and whether every sentence counts as a claim (framing sentences without a citation now block a PASS); re-run the `clinical_answer` gate and `scripts/e2e_models.py` on the GPU host and record the new `grounded_pass_rate`; mhai-web to show `citations` ("how this answer was checked").
- **Trained model weights.** These come from the AI researcher and are the one thing we don't build. Until they arrive, the demo answers with labelled sample answers (`sample-ai`, `INTELLIGENCE_MODEL_CLIENT=sample`; deploy/README.md, "Public demo: sample answers") through the real stack, on the seeded synthetic demo hospital only. When the weights come: turn the demo's sample answers off (`DEMO_SAMPLE_AI=off`) before the pilot's or the own model's pipeline takes the jobs.
- **Public demo dropped (product owner, 22 Nov): the live site.** ai. and platforms.measured-health.org serve the live apps; the demo code is kept but off (`SITE_MODE=live` in both repositories; deploy/README.md, "Live site"). Operator steps: set the variable, remove the demo data from the new server (route A, an empty database), deploy the backend then mhai-web, create the first platform admin with `core-cli`, move the nginx sites to the live proxies (mhai-web deploy/README.md, "Live site"). **Real patient data still waits on every go-live sign-off in this file** (the cloud gate H1–H6, H4, the Analysis sign-offs, the pilot items, production hardening: NATS TLS, `CORE_ENV` not development); the switch signs nothing off. No answer worker runs on the live site until the pilot's pipeline or the own model does. The own-model-only pipeline (no cloud key) is built: deploy/README.md, "Answering with our own model only"; mhai-web's AI model section should show a 422 on `own_model` as "this deployment doesn't serve our own model".
- **Public demo (16 Nov; scheduled reset 19 Nov; off since 22 Nov): shared demo accounts.** Visitors share the seeded accounts (deploy/README.md, "Public demo"): they see each other's questions, can change a shared password or enrol two-step on a "new" account, and can trip the per-login sign-in ceiling (an hour) for everyone. The scheduled reset ("Reset backend demo", every 6 hours by default) now undoes all of that and removes visitors' consultations and corrections. Still open: within one interval visitors still see each other's questions (a per-visitor demo account or per-session history is the fix if this bites); the reset doesn't remove uploaded letters, clearances, Analysis views or notification settings visitors make; the first scheduled run needs a deploy of this change first (it ships `demo/reset-demo.sh`), and it does nothing until the demo seed runs (today it refuses: the demo database holds a non-demo hospital).
- **Dependabot backlog.** 21 open PRs (Go modules, Python groups, GitHub Actions, NATS 2.15); each needs CI and a merge.

## Hospital visit data: de-identification in the pipeline (23 Nov)

Hospitals' visit exports (for test sets, the researcher's retraining and the
local-practice figures) are de-identified before we receive them today. To
onboard hospitals at scale, the ingestion pipeline must do it itself, so a
hospital can hand over a raw export and nothing identifying is ever stored.

- [ ] **A de-identification step in the visit-data import**, run on the server
  before anything is stored, failing closed (a file that can't be fully
  processed is rejected, not half-loaded):
  - drop direct identifiers by column (names, phone numbers, emails,
    addresses, hospital/folder/MRN numbers, NIN, next of kin), refusing
    unknown columns until mapped;
  - scrub free text (complaints, diagnoses, treatments): names and titles,
    phone numbers, emails, ID-like numbers, places, occupations and
    employers, using the existing PII masker plus Nigerian-specific rules
    (names, places, phone formats);
  - generalise quasi-identifiers: ages to bands (exact age over 89 never
    kept), dates to month or shifted per patient, rare diagnoses or
    combinations suppressed below k;
  - remove duplicates; record per run what was removed (counts by rule, no
    values) in the audit log;
  - a re-identification risk check before release (k-anonymity on the
    quasi-identifiers; refuse below the configured k);
  - a human spot check: a sample of de-identified rows reviewed by the
    hospital's data lead before first use, recorded with the sign-off.
- [ ] Synthetic test fixtures covering every rule (never real rows), and a
  regression test for each identifier type found in a real export.
- [ ] The privacy sign-off and the hospital agreement reference are recorded
  per hospital before an import is allowed (see the local-practice context
  design).

## The pilot site's private test set (23 Nov)

Built: `scripts/build_site_testset.py` (deploy/README.md, "The pilot site's
private test set"). Runs on the live server only; the data never leaves it.

- **Operator: build it on the live server** once this change is merged
  (the commands are in deploy/README.md). Keep the printed counts.
- **Clinician: review the set and fill `expected_facts`** for each vignette,
  on the server. Delete rows that still identify someone or are not useful.
- **Later: the converter to `clinical_answer` items** and the site split's
  digest in `models/testsets.lock`, so `swap-model.sh` gates on the site's
  own questions.

## Shared reference library (23 Nov)

Built: `core reference-library load` for the live host (migration 00056) and
the review copy `scripts/build_reference_subset.py`. `medref` 1.0.0 is
23,654 rows: openFDA labels 20,295 and MedlinePlus topics 3,359. Decisions
and exclusions are in docs/models/reference-library.md. Nothing is loaded
on any server yet.

- **Product owner and clinical safety lead: approve `medref` 1.0.0 before it
  is loaded on the live site.** Read the review copy. The safety lead signs off
  the library's use with real patients. It is reference text (drug labels,
  patient-facing summaries), not clinical practice guidance. Then the
  operator runs deploy/README.md, "Live site: the shared reference library".
- **Owner: decide the guideline licences (23 Nov).** Sourced, built and kept
  ready on the build server, not pinned (docs/models/reference-library.md,
  "Guideline documents"):
  - WHO guidelines for malaria (10 Sep 2026): **CC BY-NC-SA 3.0 IGO**, which
    is non-commercial and share-alike. Decide whether serving it in MHAI is
    within the licence, or ask WHO (https://www.who.int/copyright).
  - Nigeria national malaria guidelines (NMEP, 4th edition, May 2020): "All
    rights reserved", no open licence. Ask NMEP or the Federal Ministry of
    Health for written permission.
  - Nigeria Standard Treatment Guidelines (2022): no official PDF found
    online. Get an official copy from the Federal Ministry of Health, with
    its licence terms.
  - The hospital's own protocols: still to come.
  Each permitted document is pinned by pull request and gets the clinical
  safety lead's sign-off before it is loaded.
- **U.S. federal guidelines (`us-federal-guidelines` 1.0.0, 1 Dec).** Owner
  decision, 1 Dec 2026: serve conditions beyond malaria now from U.S. federal
  government works (public domain, 17 U.S.C. 105, commercial use included).
  Five documents, 520 rows, pinned: CDC STI treatment guidelines 2021, CDC
  latent TB infection treatment 2020, CDC HIV nPEP 2025, NHLBI sickle cell
  disease expert panel report 2014, NHLBI asthma 2020 focused updates.
  Library content approved for loading by the product owner on the clinical
  lead's behalf, 1 Dec 2026.
  - **Operator: load it** once this change is deployed (deploy/README.md,
    "Adding reference libraries", U.S. federal guidelines).
  - **Known limits, for the clinical safety lead's information** (the
    approval above stands). US-practice
    guidance: drug choices (e.g. ceftriaxone doses, hydroxyurea monitoring,
    asthma inhalers) assume US availability; the 2014 sickle cell report and
    the 2021 STI guidelines have later updates (an STI erratum; an nPEP
    erratum of 18 Sep 2025 on lab testing after long-acting PrEP).
  - **Not built, and why** (docs/models/reference-library.md, "U.S. federal
    guidelines"): NIH HIV clinical guidelines (clinicalinfo.hiv.gov refuses
    automated downloads; no public-domain statement found; the opportunistic
    infections guidelines are co-published with HIVMA/IDSA), CDC Yellow Book
    (published with Oxford University Press; web pages only), CDC Pink Book
    and immunization schedules (US schedules), CDC cholera and typhoid
    clinical pages (web pages, no PDF), JNC 7 hypertension (2003,
    superseded). The owner can download the HIV guideline PDFs in a browser
    and confirm the site's terms; then they are added as a 1.1.0.
- **Owner: WHO guideline documents beyond malaria (1 Dec 2026).** Six WHO
  documents are built and kept on the build server, listed in
  `models/guideline-documents.lock`, **not pinned**
  (docs/models/reference-library.md, "WHO documents beyond malaria"). Each
  step is its own item:
  - **Licence, CC BY-NC-SA 3.0 IGO: `who-pen` (WHO PEN 2020), `who-hearts`
    (HEARTS treatment protocols 2018), `who-pnc` (postnatal care 2022).**
    Decision reported 1 Dec 2026: permitted as non-commercial use while the
    pilot is free of charge; must be re-decided, or WHO's written permission
    obtained (request drafted 1 Dec), before any hospital is charged. The
    owner confirms it on the pin pull request.
  - **Licence, all rights reserved: `who-imci` (IMCI chart booklet 2014),
    `who-pocket-book-children` (Pocket book 2013), `who-anc` (antenatal care
    2016).** The PDFs say "All rights reserved", so the CC BY-NC-SA
    decision does not cover them. Ask WHO for written permission
    (https://www.who.int/copyright), or decide otherwise.
  - **Pin pull request** (one per decision): `licence_status` to
    `permitted` in `models/guideline-documents.lock`, the artefact's
    version, SHA-256 and count in `models/reference-library.lock` and core's
    `reflibPins` (`services/core/cmd/core/reflib.go`); the values are in the
    lock entries.
  - **Approval before loading:** reported 1 Dec 2026 as "approved for loading
    by the product owner on the clinical lead's behalf"; recorded on the pin
    pull request.
  - **Operator: deploy, then load** each pinned library on the live site
    (deploy/README.md, "Adding reference libraries", which lists every
    SHA-256 and the load command).
- **Nigerian national guidelines (`ng-*`, pinned 2 Dec 2026).** Nine
  libraries, 854 rows (docs/models/reference-library.md, "Nigerian national
  guidelines"). Owner decision, 2 Dec 2026: served with attribution while
  the Ministry's permission is requested; the owner takes responsibility for
  the licence reading; revisit before commercial sale.
  - **Owner: the Ministry's written permission is outstanding** (letter
    drafted 1 Dec 2026), for these and `ng-malaria`. It covers documents
    from the Federal Ministry of Health and Social Welfare (TB programme,
    NCD division, family health), NCDC (`ng-cholera`) and CHPRBN with NPHCDA
    (`ng-standing-orders`); each is its own rights holder, so the letter
    names each document. Revisit at once if any declines, and before any
    commercial sale.
  - **Operator: deploy, then load** the nine artefacts (deploy/README.md,
    "Adding reference libraries", which lists each SHA-256).
  - **Owner: official copies still missing.** Nigeria Standard Treatment
    Guidelines (3rd edition, 2022); national HIV guidelines (the 2024
    update); the hypertension guideline (2023, only partner-hosted); the
    revised ANC guidelines (2026), pre-eclampsia/eclampsia guideline (2025)
    and obstetric and newborn service protocol (2026); the IMCI chart
    booklet. Ask the Ministry for PDFs. Also: a clean PDF of the national
    TB, leprosy and Buruli ulcer guidelines, 7th edition (its text layer
    misreads doses), and a text PDF of NCDC's Lassa fever case management
    guidelines, 2nd edition (August 2026; a scan with no text layer).
- **Owner: `who-malaria` licence condition (1 Dec 2026).** Reported: WHO's
  CC BY-NC-SA licence is used as non-commercial use while the pilot is free
  of charge; re-decide, or get WHO's written permission, before any
  hospital is charged. `ng-malaria` was not part of that decision (all
  rights reserved; Ministry permission requested): the lock still shows the
  owner's 23 Nov decision (`permitted`, pinned); the owner confirms whether
  that stands.
- **Clinician: approve the draft question sets** in
  `testdata/answers/draft-ncd`, `draft-child` and `draft-pregnancy` (36
  synthetic vignettes each; fill `clinician_decision` in each
  `REVIEW.csv`). Until then they are drafts, used by no gate.
- **Clinician: confirm the 14 low-confidence formulary rows**
  (`models/reference/local-formulary.csv`: Cofex, Emzolyn, Tuxil-D,
  Broncholyte, Emzoron, Astyfer, Avrofen, Zetagel, Hostan, Anurol, Zolat,
  Floranorm, Emal, Progunal). Each needs its generic, class and use, then
  confidence high or medium; a new formulary version is built and pinned
  (docs/models/reference-library.md, "Local formulary"). A clinician should
  also check the 34 loaded rows once.
- **Operator: load `local-formulary` 1.0.0** on the live site once this
  change is deployed (deploy/README.md, "Adding reference libraries").
- **Later decisions, left out of 1.0.0:** MedQuAD (CC BY 4.0, but rows
  without an upstream URL; re-source with URLs first), ClinicalTrials.gov
  registrations, PubMed and Europe PMC abstracts (publisher copyright). Never:
  WikiDoc (CC BY-SA), synthetic patient rows, the demo's six synthetic
  guidelines.
- **mhai-web:** `reference_library.loaded` is sent bare (withheld) until
  the audit screen has a kind for it.

## Notifications service: people items

**These are people's items. An agent never marks one done**; the named owner closes it. From the [design](docs/designs/2026-11-19-notifications-service.md) §17.

- [ ] **N1 (product owner): choose the email provider and region** from design §12.3 (recommendation: AWS SES if hosting stays on AWS; Postmark, Mailgun EU or Brevo as alternatives). Blocks live email and PR 10.
- [ ] **N2 (privacy lead and counsel, H5):** the provider as a sub-processor in the hospital's processing agreement, the cross-border basis if it is outside Nigeria (NDPA 2023 ss. 41–43), a line in the DPIA. Blocks live email to a hospital's staff.
- [ ] **N3 (ops):** a sending subdomain with SPF, DKIM and DMARC (`p=reject` once clean); the provider account with a send-only credential in the secret store; the egress proxy entry; out of the provider's sandbox. Blocks live email.
- [ ] **N4 (clinical lead):** whether unhandled critical alerts ever go outside the app, after how long, to whom, and the wording. Until then clinical alerts are in-app only and the hospital's call process stays primary. Blocks switching on PR 11.
- [ ] **N5 (product owner):** whether and when SMS or WhatsApp is wanted; it starts the phone-number design. Blocks PR 12.
- [ ] **N6 (product owner):** the From name, the support Reply-To and the support contact printed in emails. Blocks live email.
- [ ] **N7 (product owner, ops):** which platform admins receive operator alerts until Alertmanager runs (links to H9 and the cloud H5 item). Blocks switching on PR 8.
- [ ] **N8 (privacy lead):** confirm retention: inbox and outbox 90 days, delivery records 1 year.
- [ ] **Review the design's decisions D1–D11** (§18) and accept or change ADR 0018 (product owner).

## Cloud models: people items

**These are people's items. An agent never marks one done**; the named owner closes it. From the [plan](docs/plans/2026-11-06-cloud-model-providers.md) ("What's needed from people, and when"). The live smoke waits on H1 and H7, the demo on H1 and H5, real data on H2–H4 and H6.

- **H1 (product owner): an Anthropic API key** in a workspace used only by this deployment, with a USD 50/month spend limit (§16), inference scope only where offered; ZDR requested from Anthropic at the same time, its reference given to the platform team. **Ask Anthropic to confirm in writing that `claude-opus-5-5` is covered by our zero-data-retention terms** (the design found nothing documented for Opus 5.5; §16 question 1). **Restrict the key to our egress IP** (the demo host's public address) where the provider offers it (§7). Separately, allow H7 to create short-lived smoke keys, capped at USD 5, in the same workspace. If OpenAI is wanted later: start its ZDR request with sales now. xAI: confirm the team's ZDR Console setting. Needed by Task 15's live run and the demo.
- **H2 (privacy lead): the masker bar** (recall ≥ 0.99 names, ≥ 0.999 numeric identifiers on a synthetic Nigerian PII set) and its sign-off, after the masker upgrade (a separate plan). The upgrade is built and measured (17 Nov): see [docs/privacy/masker-evaluation.md](docs/privacy/masker-evaluation.md) for recall per class, the false-refusal and over-masking rates, the slices and the known limits; the sign-off is this item. The same evaluation also **measures the scan's miss rate on spaced numeric identifiers** ("445 812", which `long_digits` doesn't join), and **measures the egress scan's false-refusal rate** on the synthetic question set. That covers given names that are ordinary words (Grace, Joy, Hope, Peace, Favour, Patience) matching guideline text, and vitals. The rate is reported next to recall, and any change to the scan's rules is decided from it. The over-blocking and residual lists are under "What's left" (ruling C4). Needed before any real patient data.
- **H3 (legal / compliance lead): the legal check:** hospital data agreements (processor outside Nigeria), NDPA 2023 cross-border transfer and processor terms, each provider's DPA and ZDR terms; the `agreement_ref` format the platform admins will record. As built (ruling C2) it is `^(DEMO-SYNTHETIC|(AGR|DPA)-[0-9]{4}-[0-9]{2,8})$`, enforced in core, the audit schema and migration 00018's `CHECK`, so a patient pseudonym or a name can't land in the permanent audit chain; confirm it fits the agreement codes, or ask for a change. Needed before any real patient data.
- **H4 (clinical lead): the clinical evaluation** of cloud answers on the synthetic evaluation set, and review of `gate.SYSTEM_PROMPT` (clinical change control). Needed before a hospital's clinicians rely on cloud answers.
- **H4 (clinical lead and a second clinician): the escalation guard's rule set** (`services/intelligence/intelligence/guardrails/rules/escalation-guard.yaml`, ADR 0017). It is a pilot list, clinical sign-off pending: review every red flag, missing-information question type, the dose-scope drug list and the recital threshold, then set `clinical_signoff: signed`, bump the version and re-pin the SHA-256 in the code. Over-escalation measured on the dev split is in the PR. Needed before a second hospital.
- **H5 (product owner / platform): the demo host:** CPU host with memory for the embedding and NLI models, the pipeline service enabled (its NKey, database login, trusted keys), the key file mounted. **The pipeline has no route to Hugging Face** (only the provider hosts through the proxy), so the embedding and NLI weights must be baked into the image or mounted read-only, with `HF_HUB_OFFLINE=1`. **Name who receives the alerts:** the 80% budget alert (`cloud.budget_high`), `auth_failed` and `unconfigured` (`mhai_cloud_alerts_total`), and where they are routed (an email or chat channel from the metrics). The budget alert is also counted in `mhai_cloud_budget_alerts_total`. Also `usage_overrun` (`mhai_cloud_alerts_total`, and `mhai_cloud_usage_overrun_total`) and `mhai_cloud_settle_failures_total` (deploy/README.md, "Cloud models"). Needed by the demo.
- **H6 (product owner): egress isolation** (§16 question 6): accept C9 for real data, or schedule the separate cloud service. Needed before any real patient data.
- **H7 (product owner names the person): a smoke-host owner:** one person who runs the live smoke (Task 15) on their own machine, outside any container, with a dedicated short-lived smoke key (USD 5 cap, expiry within a day where offered) pasted from a password manager and revoked straight after. Never steven-reid, mt5-lab or CI. Needed by Task 15's live run.

## Documents service: people items and live-use gates

**These are people's items. An agent never marks one done**; the named owner closes it. From the [design](docs/designs/2026-11-14-documents-service.md) §13 ("Live use"), §14.6 and §15. Every PR leaves documents off: the compose profile `documents` isn't started, and from PR 4 `CORE_DOCUMENTS_ENABLED=false`.

People items:
- [ ] **P1** (product owner, ops): the object store bucket (`mhai-documents-<env>`) and KMS in our cloud account and the data's region, and the documents service's identity. Blocks PR 9's KMS provider and live use (or D5 below).
- [ ] **P2** (ops): a ClamAV signature mirror, or the egress rule for the public one. Blocks PR 4 outside development.
- [ ] **P3** (the pilot hospital with our team): the [archive contract (H2)](docs/designs/2026-11-14-pilot-archive-contract-h2.md) implemented. Blocks PR 10.
- [ ] **P4** (clinical lead): phase 1 thresholds, the pass gate on the locked split, the clinician-for-criticals rule (D12). Blocks live use.
- [ ] **P5** (privacy lead, H5): the region, the retention values in design §6.3, the archive file name as a reviewer hint, the source-removed rule (D10). Blocks the retention sweep (PR 9) and live use.
- [ ] **P6** (legal, H3): the clearance letter template and letter retention. Blocks live letters (PR 5).
- [ ] **P7** (product owner): the GPU host (phase 0 H6) and a pinned `extract` model role. Blocks a real extraction model (PR 7).
- [x] **D5** (product owner, accepted 15 Nov 2026 in writing): the pilot may keep hospital keys in the `file` keyring, **on more than one documents server**, until the move to KMS below. Accepted for the pilot only, with its residual risk (design §14: a compromise of any documents server reads every hospital's documents; the keyring now sits on several disks and in their backups).
- [x] **One keyring shared by several documents servers (needed for the pilot, before a second server).** As built in PR 3, each server creates a hospital's key at its first document under a lock that only works on one machine, so two servers could create two different keys for one hospital and each would refuse the other's documents. Build a `provisioned` keyring mode, the only mode allowed outside development: the service opens the keyring read-only and never creates a key; `documents keyring add-hospital <path> <hospital id>` adds a hospital's key on one admin machine; the same file is then copied to every documents server (0600, owned by the service user) and each restarts; a hospital without a key gets `unavailable` and the server stays ready for the others. Every server logs the keyring's fingerprint at start, so a server with an old copy shows up. **Built** (documents design §17 departure 20): `DOCUMENTS_KEYRING_MODE=provisioned` (default; `create` refused outside development), `documents keyring add-hospital`, `unavailable` for a hospital without a key, and the fingerprint (the file's SHA-256) and hospital count in the load and start logs and in health. Steps for ops: services/documents/README.md, "The keyring".
- [ ] **Move hospital keys to a cloud key service (KMS), later.** Required before a second hospital. Steps:
  1. P1: the KMS key in our cloud account and the data's region, and the documents service's identity allowed to wrap and unwrap only (no decrypt-all, no key deletion).
  2. Documents PR 9: the `kms` provider behind the existing KEK interface (`services/documents/internal/kek`), which the service refuses today.
  3. Migrate: for each hospital, unwrap every document's data key with the file KEK and re-wrap it with the KMS key (data keys and objects stay as they are, so nothing is re-encrypted), recording each hospital's switch in the audit log; verify every object opens; then switch the provider to `kms`.
  4. Destroy the file keyring and every backup of it, with a written record, and remove `DOCUMENTS_ALLOW_FILE_KEYRING=pilot` from the deployment.

Live-use gates (all of them, before any real document): phase 1's evaluation passing the pipeline design §6.3 on the locked split with clinical sign-off; the GPU host; the KMS provider or D5 (accepted for the pilot, 15 Nov); P5; NATS TLS and JetStream encryption at rest; for the archive, P3.

Ops items:
- [ ] **The documents bucket's settings (P1, before any upload).** Apply `deploy/documents/bucket-lifecycle.xml` to `mhai-documents-<env>` with the operator's credential (the service only reads it, and reports `storage_ready` false and signs no upload without it), and set the rest of design §6.1: public access blocked, a policy refusing non-TLS requests, versioning on, default server-side encryption on, CORS allowing `POST` from the clinical app's origin only. The documents service's credential needs `s3:PutObject`, `GetObject`, `DeleteObject` and `GetLifecycleConfiguration` on this bucket only. Owner: ops.
- [ ] **The pilot keyring volume (D5 first).** `documents keyring init /keyring/keyring.json` on a volume only the documents container mounts (read-write: a hospital's first document adds its key; the volume is local to one host, so the documents replicas sharing it run there); the keyring's own backup encrypted with the operator's `age` key (design §6.2). Owner: ops.
- [ ] **The documents service's database login on the demo.** `DOCUMENTS_DB_PASSWORD` for `core migrate up` (it makes `documents_app`, a member of `mhai_documents_app` only), when the documents service runs there. Owner: ops.
- [ ] **The demo's `documents` NATS user.** `deploy/nats/nats.conf` has no `documents` user (only core's right to call `documents.v1.ctl.>`) until ops provision `NATS_DOCUMENTS_NKEY`, as for the emr user. Owner: ops, before the documents service runs on the demo.

Build follow-ups:
- [ ] **Compose wiring for a local upload (PR 5).** The `documents` profile configures no keyring and no object store yet (design §17, departure 17); PR 5, which makes core call `presign_upload`, adds a development MinIO with the lifecycle applied and the keyring volume, so the flow runs end to end locally.
- [ ] **ClamAV signatures outside development (P2, before PR 4 runs anywhere but a laptop).** The `freshclam` container reaches the public mirror directly in development only; elsewhere put it behind an egress proxy that allows only the signature mirror (or a private mirror ops run), and give `clamav` the internal `docscan` network only, as compose does (design §5.2, §17 departure 31). Owner: ops.
- [x] **The demo's NATS store before `CORE_DOCUMENTS_ENABLED` there.** `deploy/nats/nats.conf`'s `max_file_store` is 640 MB (22 Nov, with the demo's email): JOBS, DEAD, EMR, DOCS and NOTIFY fit with 128 MiB left for the KV buckets, and the budget tests in `services/core/internal/bus/conf_test.go` check the demo's store (design §17 departure 33).
- [ ] **Core's `core_documents` consumer and the scan's audit entries (PR 5).** The scan writes the row and publishes `documents.v1.<hid>.scanned`; `document.ready` / `document.quarantined` reach the audit chain when core consumes it (design §17 departure 24). Until then `scanned` messages wait on `DOCS` (7 days, 10,000 per hospital).
- [ ] **A Docker seccomp profile for docsandbox narrower than `unconfined`.** Compose runs docsandbox with `seccomp=unconfined` and `apparmor=unconfined` (plus `CAP_SYS_ADMIN`) because nsjail can't build its jails under Docker's default profile; the renderer itself is under nsjail's allow-list. Write a Docker profile allowing what nsjail needs to set a jail up, test it with the image's test stage, and switch compose and CI to it (design §17 departure 28). A sandbox escape through the kernel is the residual risk until then.
- [ ] **Keep the docsandbox seccomp allow-list measured.** It is the calls strace saw over the synthetic samples plus a small margin (design §17 departure 29). When a real document is refused `unreadable` because the renderer was killed by the filter (SIGSYS), add the call by a reviewed PR with the strace that shows it, and re-measure on every pypdfium2, Pillow or base-image bump.
- [ ] **One control responder in gokit.** The documents service's `internal/ctl` repeats the emr service's checks in the same order (design §17, departure 6). Move one responder into `services/gokit/` with the operations table as a parameter, and switch both services to it in a PR of its own, with both suites green.

## EMR integration: people items and live-use gates

**These are people's items. An agent never marks one done**; the named owner closes it. From the [plan](docs/plans/2026-11-07-emr-integration.md) ("What's needed from people") and the [design](docs/specs/2026-11-07-emr-integration-design.md) §17.6 and §20.

Ops items:
- [ ] **Ops, before EMR is switched on anywhere (EMR PR 3):** compose and the deploy don't yet give core its two EMR keys, and core refuses to start with `CORE_EMR_ENABLED=true` without them. Wire `CORE_EMR_SEAL_PUBLIC_KEY_PATH` (the emr service's `seal-<kid>.pub` only, from a volume or file core can read; never the `emr-keys` volume, which holds the private key) and `CORE_IDEMPOTENCY_HMAC_KEY_PATH` (a per-deployment key of at least 32 bytes, generated like the other secrets, readable by core only). Owner: ops.

People items:
- [ ] **H1** (product owner with the pilot hospital): a structured source for labs, then vitals and medications (export or FHIR), its frequency, and a synthetic or de-identified layout sample. PR 11 is built to the published `mhai_csv_v1` format (14 Nov, product owner's go-ahead); H1 now confirms the pilot hospital can export it (or what a version 2 needs) and blocks real alerts for the pilot hospital.
- [ ] **H2** (our team, with the pilot hospital's agreement): the archive's JSON "files added since" listing, a per-integration read-only key, a removed-files listing. Blocks PR 12.
- [ ] **Ops, before egress-emr runs on a deployed host (EMR PR 4):** publish the emr image (`ghcr.io/measured-health/mhai-multiagent-emr`, not built by CI yet), write K_proxy as `secrets/emr-proxy.key` (0400, owned by 65532; `emr keys proxy-init`), and set `EGRESS_EMR_INTERNAL_CIDRS` to the `backend` network's subnet plus the host's own addresses as `/32` (egress-emr refuses to start without it). Watch the logs for `"code":"ranges_overlap"` (connections left out of egress). Owner: ops.
- [ ] **H3** (product owner, ops): ~~choose the managed secret store~~ **chosen: OpenBao on the live host (owner, 27 Nov; not AWS)**. The steps are in [docs/deploy/emr-real-data-prerequisites.md](docs/deploy/emr-real-data-prerequisites.md).
  - Task 12 is built and rehearsed.
  - Left to do:
    - run `openbao/enable-openbao.sh` on live, with the production CA brought back once for `--prepare`;
    - the owner moves the key shares offline (3 of 5, different people and places);
    - name who unseals after a restart.
  - Later: OpenBao on its own machine (in Nigeria if hosting moves), with auto-unseal.
- [ ] **H4** (a named clinical lead and a second clinician): rule set v1, breaker and grouped-mode values, the paused-source wording, map review, the shadow review, names and MRNs in alerts, and the clinical reviewers for `CODEOWNERS`. Blocks Task 30, activation and live use.
- [ ] **H5** (privacy lead and a Nigerian data protection lawyer): DPIA, processing agreement addendum, the hospital's written confirmation that its call process stays primary, NDPA basis, data location, retention values. Blocks any real data.
- [ ] **H6** (product owner): licences for LOINC and WHO ATC/DDD. Blocks Task 21 and any real data. **Step-by-step: [docs/deploy/emr-real-data-prerequisites.md](docs/deploy/emr-real-data-prerequisites.md).**
- [ ] **H7** (the pilot hospital's IT): network path, SFTP host key fingerprint, rotation contact. Blocks PR 11 going live.
- [x] **H8** (product owner): the design's §21 answers. Approved as recommended, 7 Nov.
- [ ] **H9** (product owner, ops): an on-call owner for stale feeds, rule errors, breaker pages, link conflicts, `reconciled_late` and grouped mode. Blocks live use.

Ops items for the demo (people's items; an agent never closes them):
- [ ] **Provision `NATS_EMR_NKEY` on the demo host** (ops). Until then the demo's NATS config (`deploy/nats/nats.conf`) has no emr user and `deploy/compose.yml` has no emr service: an undefined NKey variable stops NATS, and the demo auto-deploys from main. Both come in a later PR, after this item. In dev the emr user is opt-in too (`NATS_EMR_CONF=emr.conf` with `NATS_EMR_PASSWORD`, the profile `emr`); without them NATS runs as before.

Gates before live use (design §17.6; all of them):
- [ ] mhai-web PR 10 shipped (`sources_status`, `arrived_late`, `preliminary`, `amended`, `withdrawn`, grouped mode, nullable MRN). Owner: frontend lead.
- [ ] PR 9 (retention and the exclusion purge) deployed. Owner: release owner.
- [ ] BFF-side credential sealing before the first real hospital's credentials. Owner: frontend lead.
- [ ] Rule set v1 run in shadow with every critical finding reviewed (H4). Owner: clinical lead.
- [ ] The on-call owner named (H9). Owner: product owner.
- [ ] Clinical sign-off (H4) and privacy and legal sign-off (H5). Owners: clinical lead, privacy lead.

## Clinician patient lookup by MRN: built (14 Nov)

Approved by the product owner on 14 Nov ("yes") as designed below, and built: `POST /patients/lookup` (OpenAPI 1.29.0, migration 00039). Where it departs from the note: the route is a `POST` with `{mrn}` in the body, never a `GET` with the MRN in the URL; the MRN is normalised as the EMR index stores it (spaces removed, upper case; leading zeros kept, one rule for every hospital); the limits are per clinician 5 a minute and 50 a hospital day, and per hospital 1000 a day (settings `CORE_PATIENT_LOOKUP_*`); a hit is audited with the patient's id only, an MRN of two patients with both ids (the 409 tells the caller the MRN exists), a miss by `result: miss`; any clinician of the hospital may look up (no treatment-relationship check) on a two-step session, with no step-up code per lookup.

- [ ] mhai-web: a lookup box ("Ask about another patient"): `POST /patients/lookup`, then `patient_id` on `POST /queries`; show 404 as "no patient with that MRN", 409 as "two patients share this MRN: ask your EMR team", 429 as "too many lookups". The new audit kinds (`patients.lookup`, `patients.lookup_limit_reached`) are sent bare until mhai-web has words for them.
- [ ] Privacy lead and ward leads: confirm the limits against a ward's real use (5 a minute, 50 a day per clinician; 1000 a day per hospital), and whether a lookup with no question after it should be flagged in the hospital admin's activity view.
- [ ] Open questions the note left, not built: a reason field; a treatment-relationship check (an encounter on the clinician's unit); step-up for lookups.

### The design note (as written before the build)

Alerts now carry `patient.id`, so a clinician can ask about an alert's patient. A question about any other patient would need a lookup: a clinician types an MRN and gets the patient's id to send as `patient_id`. Not built; it needs a product and privacy decision first (owners: product owner, privacy lead).

- **Shape:** `GET /patients/lookup?mrn=` (clinicians, the caller's hospital only, active patients only), answering at most the id, name, age and sex, or 404. Two active patients with one MRN: 409, never a list to choose from.
- **Exact match only:** the whole MRN, compared exactly (no prefix, substring, fuzzy or name search), so it can't be used to browse the patient list. Should the MRN be normalised (case, spaces, leading zeros) first, and per hospital?
- **Rate limits:** per user and per hospital (for example 30 lookups an hour per clinician), refusing with 429 and flagging a user who hits the limit; misses count too, so MRNs can't be enumerated. What limits fit a ward's real use?
- **Audit:** every lookup, hit or miss, audited as `patients.lookup` with the patient id on a hit and no MRN (the MRN is free text a clinician typed). Do hospitals want a lookup without a later question flagged in the hospital admin's activity view?
- **Who may look up:** any clinician of the hospital, or only one with a treatment relationship (an encounter on the clinician's unit)? The alert link needs none, since the alert was already routed to them.
- **Threats:** a clinician curious about a colleague or a public figure (needs audit and review, maybe a reason field); enumeration by sequential MRNs (exact match plus rate limits); a stolen session (step-up for lookups?); another hospital's patient (RLS and the hospital from the token, as for alerts). A full threat model goes in the design before any build (`secure-design`).

## EMR: HL7 v2 message files (27 Nov)

- [ ] **Deploy:** merge the mhai-web PR adding `hl7v2_file` to the platform app's connector-type enum first (it reads the list strictly), then add `hl7v2_file` to `CORE_EMR_CONNECTOR_TYPES`.
- [ ] **Clinical review:** the OBX-11 status map and the vital-sign LOINC set (`fileexport/hl7.go`) decide what can alert; they follow HL7's v2-to-FHIR map and the FHIR vital-signs profile.
- [ ] **MLLP listener on our side: deferred, needs owner decision** (ADR 0019). Push today goes through the on-site bridge.
- [ ] **Bridge release:** publish `ghcr.io/measured-health/mhai-hl7-bridge:<version>` from the release workflow (CI builds and checks the image; nothing publishes it yet), and give the pilot hospital the version, MHAI's egress address and the connection's public key.
- [ ] **Bridge before go-live:** the hospital confirms in writing that the bridge host's disk is encrypted (privacy sign-off); prefer the VPN (H7) to an internet-facing SFTP port; mutual TLS on MLLP where the engine supports it.
- [ ] **Later:** RDS^O13 / RAS^O17 (needs dispense and administration in the canonical model); ADT^A40 merges as `link_replaced_by`.

## EMR: follow-ups from PR 11 (14 Nov)

- [x] **Migration order:** 00043 (`last_file_at`, file export staleness) follows 00040-00042 (all on main); the migration-count tests list it.
- [ ] **Before H7 (live):** a synthetic SFTP end-to-end run through the real `egress-emr` on the build host (an `emr synth-sftp` development command beside `synth-fhir`), as the FHIR run does (plan departure 72).
- [ ] **Deploy, after H1 and H7:** add `file_export` to `CORE_EMR_CONNECTOR_TYPES`; give the platform admin the host key fingerprint and the export interval from the pilot hospital IT; the pilot hospital creates `processed/` and `rejected/` and writes files as `.part` then renames.
- [ ] **mhai-web:** the `file_export` form shows the new fields from `GET /platform/emr/connector-types` (`username`, `expected_every_minutes`, `mrn_namespace`); no contract change.
- [ ] **Visibility:** store the closed reason of a dead-lettered row or set-aside file (today counted and an `unreadable_data` error row), and export the connector's counts (files loaded, refused, set aside; rows dead-lettered) as metrics. Before scale.
- [ ] **Residuals (plan departure 71):** dead letters carry no patient link (an exclusion's purge can't find them; they hold no value); RSA keys may sign with SHA-1 to an old server (recommend Ed25519); the parsed key isn't zeroed; a file cut at a row boundary can't be told from a complete one.
- [ ] **Clinical:** the CSV connection's code map (`services/emr/maps/<hospital>/<connection>.yaml`, systems `urn:mhai:mhai_csv_v1:results|vitals|medications`) is a clinical change, reviewed with H4.

## EMR: follow-ups from PR 13 (14 Nov)

- [x] **Migration order:** 00033 (a question's patient) follows EMR PR 9's 00032 (merged 14 Nov); the migration-count tests list it.
- [ ] mhai-web: `POST /queries` may send `patient_id` (OpenAPI 1.24.0) and must show 404 `not_found` as "patient not found"; nothing sends it yet.
- [ ] "Ask MHAI about this patient" (design §10.5): patient-scoped retrieval in the worker, which must then check the claimed row's `patient_id` equals the job's (and so the token's `pids`), and treat source text as untrusted model input. The grant endpoint keeps refusing patient ids until a `bff_direct` operation needs one.
- [ ] An in-flight job keeps the `pids` it was minted with when its patient is excluded between the check and the publish, or mid-run (at most the job's deadline, 10 minutes); harmless while the worker doesn't read the patient. Before any patient-scoped read the worker must check the patient is still active (`emr_patient_in_hospital` under the token's hospital) as well as the row check above (security review, 14 Nov).

## EMR: follow-ups from PR 9 (14 Nov)

- [x] **Migration order:** 00032 (purge requests, legal holds, retention) follows EMR PR 8b's 00031; the migration-count tests list it.
- [ ] **Retention values (H5):** the sweep runs only with `CORE_EMR_RETENTION_SWEEP=true` (off by default). Switch it on once the privacy lead confirms design §14.2's values (7 days, 90 days, 13 and 24 months). Owner: privacy lead, then ops.
- [ ] **A wipe path for hospital removal** (plan departure 48): `core emr remove-hospital-data` refuses while any credential metadata remains, and `wipe_credentials` is a platform admin's op only. Add a platform "wipe credentials" action (or an emr-side operator command) and have the removal flow call it before the hook; audit `emr.credentials_deleted`.
- [ ] **Held purges over 90 days** are counted (`emr_purges_held_overdue`) and logged with ids; tell the hospital's privacy contact too once hospitals have one (design §10.6).
- [ ] **Provision the operator's EMR login** (`EMR_ADMIN_DB_USER`, `EMR_ADMIN_DB_PASSWORD`) on a host that needs `core emr exclude`; only the operator holds it. Owner: ops.
- [ ] Hold release and purge run in the loop, which runs only with `CORE_EMR_ENABLED`: a held purge of a hospital whose EMR was switched off waits until it is on again. Revisit if EMR is ever switched off with holds open.
- [ ] Backups: a restore must re-apply exclusions and deletions made since the backup before the data is used (design §10.6, §14.2). An ops runbook item, not code.
- [x] `/hospital/usage` (not in the EMR plan) serves `alerts.UsageBlock` (hospital admin routes, migration 00035).
- [ ] Security review residuals (plan departure 55): place and lift legal holds only through definers that write the audit row (revoke the provisioning role's direct writes); record an operator id on `core emr exclude` rows (as `mhai.operator_id` for the analyst CLI); decide whether `mhai_emr_admin` keeps `emr_merge_patients()` and `emr_reject_match()`; consider a database-side retention switch.

## EMR: follow-ups from PR 8b (14 Nov)

- [x] **Migration order:** 00031 (`emr_consumed`, the consumer's grants) follows Analysis PR 6's 00030 (merged 14 Nov); the migration-count tests list both.
- [ ] Grouped mode (design §12.4: over 30 criticals per hospital in 15 minutes, H4) and the info cap (20 per hospital per hour): not built. Until then every alert notifies; the per-source breaker is the only flood control, and default levels don't admit `info`.
- [ ] Quiet hours after an alert is handled: the rule set has none yet (Rules, "before scale"); until then a fresh finding of a handled rule alerts at once. A higher severity on the same chain re-alerts as designed.
- [ ] `POST /platform/emr/connections/{id}/resume` (Task 37; step-up, `emr.source_resumed`, then `sync_now`): not built; an operator clears `paused` by SQL, recorded in the incident log.
- [ ] EMR dead letters in the Failed jobs view and `emr.v1.ctl.redrive` (Task 38). Core's consumer dead-letters `dead.v1.<hid>.core_emr` (a page, `emr_core_dead_lettered_total`); `core_dead` acks it as an unknown type and the letter stays in `DEAD` 30 days. Until the jobs view reads it, an operator replays the finding id from the letter.
- [x] `emr_consumed` grows by one row per finding status; PR 9's retention sweep trims it 90 days after its finding is gone, and the exclusion purge with the finding.
- [ ] A cross-service run (sync → rules → `core_emr` → acknowledge, A22 across both services) waits for the end-to-end harness to start core's consumer; PR 8b tests the core side against seeded findings.
- [ ] Re-notification is `last_notified_at` (the BFF's polling sees a new or re-raised critical); a push notifier, if one is built, reads it.

## EMR: follow-ups from PR 8a (14 Nov)

- [x] **Migration order:** 00029 (`alerts`) follows Analysis PR 5's 00028 (merged 14 Nov); the migration-count tests list both.
- [x] PR 8b: the finding consumer writes `alerts` (with `connection_id`) and `alert_deliveries` as `mhai_emr_core`, using `alerts.Route`; it records `alert.raised` and `alert.not_raised`; the recipients come through a definer (`alert_route_facts`), with its own audit append policy (00031).
- [ ] Grouped mode (`AlertPageOut.grouped` is always null until then) and the info cap: not built in PR 8b (departure 40). See "EMR: follow-ups from PR 8b".
- [x] The CLI fallback for exclusions (`core emr exclude`, Task 34): built in PR 9, as its own login (`EMR_ADMIN_DB_USER`, `mhai_emr_admin` only), the MRN from stdin, audited via cli.
- [ ] `finding.name` is the source's own display text (core has no LOINC table); a LOINC display label waits for the real tables (Task 21; departure 42).
- [ ] mhai-web (PR 10): `already_handled`'s body carries the alert's `status` in place of the problem's number, as `AlertHandledOut` reads it; the new audit kinds (`alert.*`, `alerts.read`, `emr.patient_matches_read`, `notification_settings.changed`) are sent bare until mhai-web has words for them.
- [ ] A hospital admin's re-queue of a removed named clinician also widens visibility for alerts that clinician can still see (design §12.2); revisit if the clinical lead prefers it only on deactivation and role loss.

## EMR: follow-ups from PR 7 (12 Nov)

- [ ] **Migration order:** 00027 (`emr_findings`) merges after 00024 (Gemini), 00025 (Analysis PR 4) and 00026 (EMR PR 6, renumbered from 00025); it needs EMR PR 6's tables.
- [ ] **Rule set v1 is pilot, clinical sign-off deferred** (product owner). Before a platform admin activates it for a hospital: the clinical lead's review of `services/emr/rules/REFERENCES.md` against the hospital's own laboratory list, and the shadow review (design §11.5). People's item, not an agent's.
- [ ] v1's numeric rules fire only once the real LOINC tables (Task 21, H6) and a reviewed `maps/common/conversions.yaml` with its analytes land; until then only the lab's own critical flags can fire (and the synthetic tables load in development only).
- [ ] Resume a paused source: Task 37's platform `resume` route. Until then an operator clears `emr_connections.paused` by SQL, recorded in the incident log. Still not built after PR 8b (see its follow-ups).
- [x] PR 8b: core reads findings as `mhai_emr_core`, raises alerts for `open` non-shadow findings, updates on `superseded`, withdraws on `withdrawn` (`withdrawn_reason`), and records `breaker_tripped` (`emr.source_paused`).
- [x] PR 8a: `sources_status` calls `emr_sources_status()` (behind when stale or paused).

## EMR: follow-ups from PR 6 (12 Nov)

- [x] PR 8a's `sources_status` reads staleness by the §15.4 rule through `emr_sources_status()` (3 × `poll_seconds`, or paused). The `file_export` rule (expected interval) came with PR 11 (migration 00043).
- [x] Core calls `emr.v1.ctl.sync_now` (as `svc:core`, best effort, after the commit) when a platform admin switches a connection on (PR 8a). The resume route (Task 37, PR 8b) calls it too.

## EMR: follow-ups from PR 5 (11 Nov)

- [x] **PR 9 defers the exclusion purge under a legal hold.** `emr_exclude_patient` still purges at once without a hold, through a durable `emr.purge_requests` row; under a hold the row is held and nothing is deleted until the hold is lifted (design §10.6, A41).
- [x] **PR 8a adds the alert steps** to `emr_merge_patients` (re-point alerts) and `emr_exclude_patient` (withdraw open alerts, clear every alert's patient columns), and `emr_reject_match()` (migration 00029).
- [x] **PR 8a: retry an exclusion or merge on a deadlock (40P01) or serialization failure (40001):** three attempts, then 503 `not_ready`.
- [ ] Re-normalise the last 7 days of a local code after its map changes (design §9.4); not built.
- [ ] Patients are updated in place by a newer Patient resource (the row is the identity); its `raw_id` names the version used. Versioned patient history if the clinical lead wants it.
- [ ] A date-only medication time is stored as no time (`start_at`/`end_at` null); a date column if the rules need it (PR 7).

## EMR: before scale

The product owner asked for the simplest safe version first (11 Nov). These wait until volume needs them:

- [ ] An outbox for `records.v1.*.created` and `emr.v1.*.signal`: they are published after the commit. A lost `created` is re-announced only when the batch is redelivered (a retraction-only update isn't); a lost signal leaves the match row listed but unannounced.
- [ ] The normaliser runs one batch (at most 500 records) in one transaction with a savepoint per record, one batch at a time per process; parallel consumers and per-hospital fairness when volume needs them.
- [ ] The sweep reads at most 5,000 unannounced rows per hospital a minute, as the scheduler's role across hospitals.
- [ ] The sink inserts one row per transaction; batch inserts (`COPY` or multi-row) for large backfills.
- [ ] Metrics (`emr_sink_dropped_fields_total`, the normaliser's counts) are in-process counters; export them when the service gets a metrics endpoint.
- [ ] The cross-connection match query scans patients by `(hospital_id, mrn)`; add a normalised-MRN index per namespace if it shows up in plans.
- [ ] FHIR (PR 6): the scheduler runs due connections one after another in one process; run several at once, with fairness across hospitals, when there are many connections.
- [ ] FHIR: more than 4,000 records that share one `lastUpdated` within the 2-minute overlap would make each run re-read the same window. Add a `_lastUpdated` plus id tie-break (or a server page token) if a source ever does this.
- [ ] FHIR: the daily reconciliation reads at most one run's budget (20 pages). The rest of a busy day's 24 hours isn't reconciled.
- [ ] FHIR: a run that stops at its page limit is still `ok`, so a source with a steady backlog shows as current while it lags. Report the lag (the oldest unread `lastUpdated`) in health.
- [ ] FHIR: `backfill_days` is fixed at 30 (design §7.1 allows a setting up to 365), and `medicationReference` (a separate Medication resource) isn't read. A request that names its medication only by reference stores no code.
- [ ] FHIR: one sign-in token per connection per process, cached in memory. Nothing is shared across emr copies.
- [ ] Rules (PR 7): one rule set at a time. Running a candidate version in shadow beside the active one (design §11.5, `rules.Run(active, shadow)`) waits; until then a new version is shadow for every hospital until each is activated.
- [ ] Rules: the start-up `rule_set_activated` signal (core recording version and hash on the chain at start) isn't sent; the per-hospital activation is audited instead (`emr.rule_set_switched`).
- [ ] Rules: `quiet_hours` per category aren't in the rule set yet (core's fatigue controls, PR 8b, read them).
- [ ] Rules: a new medication doesn't re-run the combination rule for earlier results; only a new observation triggers evaluation.
- [ ] Rules: re-normalisation has no marker, so its findings aren't forced `historical` (old values are historical by the window anyway).
- [ ] Rules: the breaker counts critical findings only; urgent and info floods, and documents as a source, wait.
- [ ] Rules: a patient's history loads at most 5,000 observations and 5,000 medications per evaluation; the consumer is one batch at a time per process.
- [ ] Rules: findings are announced after the commit (with a sweep every minute), not through an outbox.
- [x] Rules (review notes, 13 Nov): a superseding result whose finding is historical (an old amendment) supersedes or withdraws the open finding without an alert of its own; PR 8b updates the open alert in place to it, marked `amended` (departure 37).
- [ ] Rules: a transient database error retries the batch (backoff by delivery) per process; nothing is shared across emr copies.
- [ ] Rules: two consumers on one patient's amendments at once could each supersede the same open finding; one consumer per process today (the patient's `FOR SHARE` lock doesn't serialise them).
- [x] Rules / PR 8a: the emr service no longer announces shadow findings (they are never alerts), so they don't pile up on `emr.v1.<hid>.finding`; the unannounced index leaves them out.
- [ ] The normaliser's `Deliveries` still reads a metadata error as the last delivery (dead-letters on a guess); fix as the rules consumer was.
- [ ] Rules: v1 has thresholds and the lab's flags only. NEWS2, the KDIGO creatinine rise, haemoglobin falls, lactate trends and the potassium combination are built and tested on the synthetic set; adding them to a rule set is a clinical review.

## Analysis: before scale

PR 4 (aggregate routes) is the simplest version that keeps the disclosure guarantees (product owner, 11 Nov). These wait until a live hospital or volume needs them:

- [ ] **Precompute at freeze.** The nightly run doesn't compute the unfiltered bodies and filter lists of a newly frozen period (plan Task 9); the first request does, and a cold quarter can answer 503 `not_ready` a few times while it is finished in the background.
- [ ] **The guard's cost.** Each period's knowledge is kept between requests (`disclose.Ledger`), but one guard still grows with what the period has published (on the build host, realistic dimensions: about 1.4 s a context on average, the worst several seconds). Past the 2 s budget the request answers 503 and the body is stored in the background. Make the final check incremental (only the groups the new equations touch) before a large hospital.
- [ ] **The raw read at hospital scale (measured, PR 4).** On steven-reid, a synthetic hospital of 200,000 subjects and 600,000 facts: `mhai_analysis_cells` took 3.5 s for an unfiltered month, 6.1 s for a quarter, 0.1–0.2 s for a filtered week or month, and up to minutes for the first unfiltered week and 39 s for a quarter with two filters (plans not yet examined). Past the 5 s statement timeout the engine fails closed: every cold request at that size answered 503 within the 2 s budget (p99 2.008 s) and nothing was served unstored, so such a hospital gets no cold body. Before a large hospital: per-block aggregates materialised at freeze (months and quarters summed from them, D2), pairs materialised at freeze (design §11), and the plans examined. The demo hospital (600 subjects) is unaffected.
- [ ] **Materialise pairs** per period at freeze (design §11); `mhai_analysis_cells` counts them per request.
- [ ] **Shared limits and flights across core copies.** The 30-a-minute aggregate limit and the one-computation-per-context map are per process; the period lock and the body's primary key keep the database right across copies.
- [ ] **Ledger memory.** One copy keeps the 64 most recent periods' records; the oldest is rebuilt from the stored bodies when next asked for.
- [ ] **Map `analysis.unusual_querying` to a flagged mhai-web kind, and agree `analysis_viewed`'s facts** (H6). Since 27 Nov `analysis.viewed` maps to `analysis_viewed` with no facts ("Opened Analysis"); unusual querying is still sent bare (mhai-web has no kind for it).
- [ ] **A subject's attributes are its first fact's** (age band, sex, location and setting, specialty, source), for the whole retention: the guard's equations need one value per patient at every level. Per-period attributes need a guard model that allows them (H2 decides whether the definition is acceptable).
- [ ] **A late fact in a hospital's first quarter** can make a first period's "every case is new" false; the guard then finds the raw values inconsistent and the context is stored hidden whole, with the `analysis_inconsistent` alert (fail closed).
- [x] **Smoke:** `TestSmokeAnalysis` runs in boundary-smoke (run on steven-reid for PR 4: passes).
- [ ] **Map the drill-down's audit actions to mhai-web's kinds** (`analysis.patients_viewed` as `analysis_patients_viewed`, `audit.patients_viewed` as `audit_patients_viewed`, and flagged kinds for `analysis.list_limit_reached` and `analysis.patient_cap_reached`): sent bare until their facts and targets are agreed (H6, PR 5).
- [x] **Step-up on `PATCH /hospital/staff/{id}` when it adds `analyst` (Analysis Task 17, moved to the staff-endpoints plan; departure 28).** Built with the hospital admin routes (migration 00035): every staff write takes step-up, not only the Analyst grant. The rules, functions and CLI are built (PR 6, migration 00030); the route calls `analysis.GrantAnalyst` after step-up, maps the six refusals, audits any `clinician` removal with `analysis.AuditAnalystChanges` (or the database refuses the commit) and notifies after commit. Tests `TestT26RouteRefusals` and `TestRemoveAnalystEndsPatientAccessAtOnce`.
- [x] **Map `analyst.granted` and `analyst.removed` to mhai-web's `staff_role_changed`** (target the person; 27 Nov, no facts). Which role changed waits for its facts (H6, PR 6).
- [ ] **Tell every hospital admin of an analyst grant** when the notifications service exists: `analysis.NotifyAnalystGranted` records the ids only today (PR 6).
- [ ] **Letters live (PR 7).** Upload answers 503 `unavailable` outside the demo until the documents service exists (H5): the file should go to it directly, not through core's 64 KiB API body (departure 35); then the documents outcome (`checking → waiting|refused`, `clearance.refused` flagged for `failed_safety_check`) and real, stamped page images. The H3 letter template before any live hospital.
- [ ] **`same_side` needs a hospital domain list and account links (PR 7, departure 32).** Today a platform admin is on a hospital's side when their email domain is the domain of any account of the hospital (fails closed on a shared domain). Plan 11b's verify, reject and revoke routes and grants keep `mhai_clearance_same_side` and the trigger's checks.
- [ ] **Deliver letter reminders and the "ended" notice** when the notifications service exists: they are recorded today (`clearance.reminder_sent` with `delivery: pending`, PR 7).
- [ ] **Map `clearance.ready` and `named_access.changed`** to mhai-web kinds when it has them: sent bare (PR 7).
- [ ] **Drills on location, specialty, source and prevalence (PR 5, departure 19).** None today: pids are stable within a period, so lists split by a dimension the rows don't show could be compared to reveal a hidden small group. Needs a design (for example pids scoped per list, or the dimension shown on the row) and H1's agreement.

## Analysis: EMR facts, blocked and follow-ups (PR 10, 14 Nov)

PR 10 is built (migration 00045, plan departures 78-91) and off by default: ingest needs the hospital's switch on with real references and `ANALYSIS_INGEST=true`.

- [ ] **Recorded diagnoses (blocked).** The EMR canonical model has observations, medications and encounters but no conditions, so no `diagnosis` fact is written. Needs a conditions table in the EMR plan (canonical model, normaliser, ICD-10 mapping), then a source branch here.
- [ ] **Set `ANALYSIS_INGEST=true` only after H2 and H7** (the confidence mapping; references in consultations) and with a hospital raised by Plan 11b's two-person switch. Operators' item; nothing in the build does it.
- [ ] **Agreement and corrections (H2).** Ratings and corrections arrive after the consultation's fact and facts are append-only, so `rating` and `correction` stay null: a feedback fact kind (or counting at freeze) is needed for the agreement and corrections views.
- [ ] **A findings dictionary (H2).** Findings carry no condition (no diagnosis code); naming them by category or analyte needs H2's view definitions.
- [ ] **H1 and H3 to confirm the exclusion and merge handling** (built as the more private choice, departures 87-88): an exclusion forgets unfrozen facts and the reference once the EMR purge is done; frozen facts and bodies stay. A legal resolution of a list holding an excluded subject sends nothing (503); H3 may prefer a per-row "excluded".
- [ ] **Never rotate the reference HMAC key while sealed references exist** (security review M2). A new key matches no subject, so an exclusion would be skipped silently; a rotation needs the old key kept for matching (or a re-key of `analysis_subjects`). Without any keys, a hospital with a change to apply fails the `changes` step every night (the sweep still runs) until the keys are back.
- [ ] **Changes are read with a day's overlap** (security review H1): a purge or merge is stamped when its transaction began, so one that commits after a run is read on the next. A purge transaction longer than a day would still be missed; tracking applied purge and merge ids instead of a time watermark would close it.
- [ ] **Specialty** on consultation facts stays null: it is on the user, which the writer can't read.

## Hospital admin routes: gaps and frontend changes (14 Nov)

Built: `GET /hospital/staff`, `PATCH /hospital/staff/{id}` (roles, specialty; Analyst through 00030), `POST /hospital/staff/{id}/deactivate` and `/reactivate`, `GET` and `PATCH /hospital/settings`, `GET /hospital/usage`, `GET /hospital/activity`, `GET /hospital/review-oversight`, `GET /hospital/corrections/{id}/eligible-reviewers` (migration 00035, OpenAPI 1.24.0).

Gaps (each route is registered and answers 501 `not_implemented`):

- [x] **Invites** (`POST /hospital/staff/invites`, `/resend-invite`, step-up; migration 00050, OpenAPI 1.34.0): an account with `invited_at` set and no password (`status` stays `active`: the contract's enums are additive only, so the client reads `invited_at` and `invite_expires_at`) and a link valid 3 days; the person chooses a password with it (`POST /auth/password/reset`), then signs in and enrols two-step, which closes first-sign-in self-enrolment for invited accounts. Tokens: 32 random bytes, SHA-256 at rest, single use, one live per person and purpose, revoked on removal and deactivation; 500 invites a hospital a day, 5 a person. Display name is the address's local part until the person or an admin can set names (no route edits names yet). `core users create` stays for the first admin.
- [x] **Password reset by an admin** (`/password-reset`, step-up, not yourself): signs the person out everywhere and sends a link valid 30 minutes (3 an hour per person); the old password works until they choose a new one. Redeemed at `POST /auth/password/reset` (public, 10 tries per client IP in 15 minutes, 410 `invalid_token` alike for unknown, used, replaced or expired). The link is `<CORE_APP_URL>/reset-password?token=...`: the token is in the URL because it goes in an email; the clinical page reads it once and clears the address bar.
- [ ] **Product owner: invites and accounts elsewhere.** An address is unique across the platform (one account, one hospital), so an invite can't create an account for an address already in use elsewhere. The reply says `already_staff` only for the caller's own staff; an address in use at another hospital reads `not_available`, the same as one held by a platform account, never naming the other hospital, and nothing of that account is read, changed or sent. A hospital admin can still tell "can't be invited here" from "invited" (security review 19 Nov, M): closing that fully needs either per-hospital accounts for the same address or invites that stay pending in the inviting hospital without an account. Probing is audited (`staff.invite_unavailable`, a count) and capped: past 50 such addresses a hospital in 24 hours an invite is refused whole (429 `rate_limited`, nothing changed).
- [ ] **Forgot password** (`POST /auth/password/forgot`, contract §2.5): the redeem route and tokens are ready; it needs the mail provider (a self-service link can't be shown on screen) and an anti-enumeration design (same reply and timing for any address).
- [ ] **Product owner: links shown on the demo.** On a development server with `CORE_DELIVERY=log` the invite and reset replies carry the link once (`link`), so the demo's admin can pass it on; never in production. Confirm that is acceptable for the public demo (anyone with the demo admin login could invite an address and get its link).
- [x] **Two-step reset by an admin** (`/reset-mfa`, step-up; not yourself; revokes sessions and trusted devices; the person gets a notice) and the **two-step reminder** (`/remind`, once a day per person). Migration 00049, OpenAPI 1.33.0.
- [x] **Removing a person** (`DELETE /hospital/staff/{id}`, step-up; not yourself, not the last admin): the account is deactivated and marked removed (`users.removed_at`), loses roles, two-step, sessions, trusted devices and password, its email becomes a tombstone (`removed-<id>@removed.invalid`) and a correction assigned to it is unassigned; its names stay so past work stays attributed. Migration 00049. **Product owner:** confirm keeping the names is what the retention rules want (the alternative is pseudonymising them, which would change how old consultations read).
- [x] **Reviewer assignment and reminders** (`/hospital/corrections/{id}/assign`, `/remind`): migration 00049 lets a hospital admin set `assigned_to` (an active clinician of the hospital, not the submitter; the trigger holds it too); assignment points a reviewer at a correction, any eligible clinician may still decide it. Reminders go to the assignee, else every eligible reviewer, once an hour per correction; `reminded_at` comes from the outbox.
- [ ] **Show the new actions on Activity and in the platform catalogue** (`staff.removed`, `staff.mfa_reset`, `staff.mfa_reminded`, `correction.reviewer_assigned`, `correction.reviewers_reminded`): withheld until mhai-web's kinds take their facts (H6).
- [ ] **Message delivery (decided 18 Nov, no email provider yet):** every message core owes a person goes through `internal/delivery`: the action records it as due in the outbox (`account_messages`: kind, recipient, correction, by whom, channel; never a token, link, email or text) and hands it to the configured sender after commit. `CORE_DELIVERY=log` (development only, its default there) logs kind and ids and sends nothing; unset outside development means no sender, and every action that must send something fails closed with 503 `no_delivery` before changing anything. When the mail provider is chosen (AWS SES suggested), add a sender (`delivery.Sender`) and allow it in config; nothing else changes.
- [ ] **Notifications service build** (design §15): PR 2, the skeleton, is built (migration 00052: the `mhai_notify` role with no grants, the `notify_app` login, `notify.v1.ctl.health`, the NATS user and compose profile, all off). PR 3, the outbox and deliveries, is built (migration 00053; `CORE_NOTIFY_ENABLED`, off). PR 4, the email channel (SMTP submission from our own mailbox, the product owner's 20 Nov answer to N1), is built. PR 5, invites, resets and reminders going out (`CORE_DELIVERY=notify`, migration 00054), is built. Live use waits on the email people items below. Next per the design: PR 6 (the in-app inbox), PR 7 (preferences and unsubscribe). Retention values (outbox 90 days, deliveries 1 year) wait on N8. **The demo can send email (22 Nov):** `deploy/compose.yml` has the profile `notifications` (the service and `mail-relay`, its only route out, to the SMTP host and port alone), `deploy/nats/nats.conf` the notifications NKey user (`NATS_NOTIFICATIONS_NKEY`, a seedless key until enabled) and a 640 MB `max_file_store` (room for `NOTIFY`), core-migrate makes `notify_app` from `NOTIFY_DB_PASSWORD`, the deploy workflow publishes the image and starts the profile only with `NOTIFY_ENABLED=true` in `.env`, and `deploy/notifications/enable-notifications.sh` does the host steps. All off until the owner sets `.env` and the password file (deploy/README.md, "Turn on email for the demo"). On the demo the service runs as development (as core there: NATS and Postgres without TLS on one host); production still needs NATS TLS and `sslmode=verify-full`.
- [ ] **Product owner: email from the public demo.** The demo's admin login is published, so once email is on anyone can make the demo send an invite or reset email (fixed text, our From) to any address, within the caps: 30 links a minute and 500 invites a day per hospital, 10 messages an hour per recipient. Confirm that is acceptable, or keep `NOTIFY_CHANNELS` empty between demos, or add a demo-only allow-list of recipient domains (not built).
- [ ] **Email from our own mailbox: people items (product owner and ops, 20 Nov).** (1) The mailbox's SMTP details as a deploy secret: host, port (465 or 587), user and the password file for `NOTIFY_SMTP_PASSWORD_FILE`, plus the From and Reply-To; never in `.env` or the repo. (2) SPF, DKIM and DMARC on the sending domain for deliverability (`p=reject` once clean). (3) N6: the From name, the support Reply-To and the support contact printed in emails. Until these are done, `NOTIFY_CHANNELS` stays without `email` outside development.
- [ ] **Per-specialty reviewing** (`can_review`, `review_specialties`, `reviewers_share_specialty`): every active clinician reviews every correction. Served read-only (`can_review` follows the clinician role, `review_specialties` empty, `reviewers_share_specialty` false).
- [ ] **SSO and allowed email domains**: core has no SSO; `sso` is always `not_set_up`, `allowed_email_domains` empty. The SSO open question of frontend requirements §6 (IdP two-step for admins) stays open.
- [ ] **A specialty list**: `settings.specialties` is the active staff's specialties; there is no hospital specialty catalogue.
- [ ] **Map the new audit actions for the platform app**: since 27 Nov `staff.roles_changed`, `staff.deactivated`, `staff.reactivated` and `staff.invited` map to mhai-web's staff kinds (the person as the target, no facts) and `hospital_settings.changed` to `setting_changed` (no target). Still withheld: `staff.specialty_changed` (no kind), and the roles and fields themselves wait for facts (H6). The hospital's own Activity page shows them all.
- [x] **Self role adds refused** (ruling, 14 Nov, on security review M1 and frontend requirements §6 rule 7): a hospital admin adds no role to themselves, `clinician` included: 403 `self_change`, before step-up. Removing your own `clinician` or Analyst stays allowed (audited, `self`); dropping your own `hospital_admin` stays refused. No `self_role_change` event is emitted.
- [ ] **A failed denylist write after a deactivation** is logged at error; the sessions then end when the guard's 30-second cache expires (they are revoked in the database either way).
- [ ] **Activity reads are not audited** (the platform audit log's reads are, `audit.viewed`). Decide whether a hospital admin's Activity read should be.

mhai-web changes (core's contract wins; the BFF already passes these bodies through):

- [ ] **Step-up on every staff write**: `updateStaff` and `staffAction` (`deactivate`, `reactivate`) send the admin's `{mfa_code}` or `{backup_code}` in the body, as `removeStaff` does; 403 `mfa_required` without one, `mfa_invalid`, 429 `mfa_locked`. Refusals that need no code (`not_found`, `conflict`, `self_change`, `last_admin`, `validation_failed`) come first.
- [ ] **Step-up on a settings edit that loosens sign-in** (clinicians' two-step off, trusted devices on, a longer idle timeout): `updateSettings` sends the code then.
- [ ] **New codes**: `self_change` 403, `last_admin` 409, `analysis_off` 409, `analyst_cap` 409, `not_eligible` 422 (Analyst refusals; also `analyst` without `clinician`), `not_implemented` 501 for the gaps above.
- [ ] **Usage `alerts`** is core's guarded block `{total, by_severity, by_category, by_route, by_handling}` (each `{value, suppressed}`), not the contract's `UsageAlertsOut` (changes, series, rising, worsening, top findings and locations are not built). Null with no EMR source, `{unavailable: true}` on a failure.
- [ ] **Staff**: an invited person is `active` with `invited_at` set (no `invited` status, no `invite_expired` issue: additive contract); `issues` only `mfa_not_set_up`; `can_review` and `review_specialties` are derived and a PATCH that contradicts them is 422.
- [ ] **Activity kinds** core emits are listed in openapi `GET /hospital/activity`; `device` and `count` are always null, a consultation event carries no specialty or confidence; no event is flagged (no `self_role_change`, no `roles_added`).
- [ ] **Self role adds are refused** (403 `self_change`, ruling of 14 Nov), replacing frontend requirements §6 rule 7: the staff screen shouldn't offer an admin roles for themselves.

## Decided

- **Go alongside Python.** The core service (Go, `services/core/`) owns the API, auth, tenancy, audit and EMR plumbing. The Python services (`services/intelligence/`) keep the models and are reached only over NATS. See [ADR 0010](docs/adr/0010-api-in-go-models-in-python-over-nats.md).
- **The intelligence boundary (product owner, 28 Oct).** Core calls the Python services over NATS with a per-call Ed25519 request token; Protobuf with `buf` for the messages; a 10-minute limit on clinical questions; per-worker replay check; user-level audit plus refusals; intelligence writes results under RLS with audit facts in an outbox; `POST /queries` in the plan; a separate request-signing key; 10 questions in flight per hospital; streaming left to the performance plan; no separate NATS account yet. See the [design](docs/specs/2026-10-28-intelligence-boundary-design.md) §16 and [Plan 3](docs/plans/2026-10-28-plan-3-intelligence-boundary.md).
- **Frontend ingress over NATS (product owner, 28 Oct).** The BFF talks to core over NATS (`api.v1.<audience>`), its NATS identity replaces the `X-MHAI-Service` key, and the BFF may call intelligence operations marked `bff_direct`, which intelligence serves only after core grants them (`authz.v1.grant.<service>`). See [ADR 0011](docs/adr/0011-frontend-ingress-over-nats.md) and the design §17; built in Plan 3.
- **Plan 4: feedback and corrections, the audit log, platform operations (product owner, 3 Nov).** Built in three parts (4a, 4b and 4c, all built). Corrections are approved by a second clinician, with the rule enforced in core and in the database; approved corrections only fill a per-hospital buffer, which nothing applies to the live guardrails; the audit log is served as `/platform/audit`; platform operations (health, failed jobs, guardrail statistics) are served as `/platform/health`, `/platform/jobs` and `/platform/guardrails`. See the [design](docs/specs/2026-10-31-plan-4-feedback-audit-documents-admin-design.md) §15 and [Plan 4](docs/plans/2026-11-03-plan-4-feedback-audit-admin.md).
- **Platform statistics use finished calendar periods only (R41a, product owner, 7 Nov).** Platform statistics show only finished, non-overlapping calendar periods (the last full week, month and quarter, UTC), never rolling windows, so nothing changes day to day within a period and nothing can be subtracted to reveal a hidden small count. The newest figure can be up to a week old (accepted). It applies to Plan 7c and to `GET /platform/guardrails`, which gains `period=week|month|quarter` and deprecates `7d`, `30d` and `90d` under ADR 0012. **Refined as R41a-2 (7 Nov):** nested periods only. A week is days 1–7, 8–14, 15–21 or 22 to the month's end, so weeks sit in months and months in quarters (Monday-to-Sunday weeks let the month-edge days be solved by chaining from onboarding or from a period shown as 0). Each period is guarded with its parent as one set using the bridge check, computed once after it closes plus the grace, then frozen; late data never changes a closed period; no total spans several periods; a solver test runs over the published history, anchored at onboarding. **R41a-3 (7 Nov):** from the 7c-1 release the deprecated `7d`, `30d` and `90d` guardrail windows are served fully hidden for the whole notice (served as before they leak: the 7-day window on the 8th equals week 1, the 30-day window on 1 Dec equals November); only periods that close after the release are published; `guardrail_snapshots` is emptied so no old rolling figure sits beside a new period. **R41a-4 (7 Nov):** the calendar periods are a new route, `GET /platform/guardrails/periods`, with its own schema and enum; `/platform/guardrails` keeps its schema and enum as they were (a client checking every enum value would break on a new response value) and serves the rolling windows fully hidden with the deprecation headers. Built in 7c-1. See the [Plan 7c design](docs/specs/2026-11-07-plan-7c-platform-analytics-design.md) §2 and §6.

## Document pipeline phase 0: status and what people need to do

**Status (11 Nov 2026).** Tasks 1–25 are built, part B in its lean version (#94). The whole flow (dry run, promote, pin, lock-check, load, tamper, rollback) runs end to end on MinIO with a development key, in CI (`model-promotion-e2e`) and in `tests/modelstore/test_e2e.py`. Until D1–D3 are done nothing can be pinned in production: the committed trust policy lists no key, so the system fails closed.

- **D1, platform lead: the signing key.** Run `mhai-models keygen` on a trusted machine, put `signing-key.pem` in the repository secret `MHAI_MODELS_SIGNING_KEY`, and add the printed entry to `models/trust-policy.json` by its own PR. One key signs manifests and test splits.
- **D2, platform lead: the model store.** Any S3-compatible bucket (versioning on if the provider has it), a writer and a read-only reader with the rights in `deploy/minio/policies/` (no deletes), their keys as the repository secrets `MODEL_STORE_WRITER_*` and `MODEL_STORE_READER_*`, and the variables `MODEL_STORE_ENDPOINT`, `MODEL_STORE_BUCKET` and `MODEL_STORE_REGION`. Setting `MODEL_STORE_ENDPOINT` turns the rehearsal off. Then build the first test split (`model-testset.yml`) and commit its line in `models/testsets.lock`.
- **D3, the AI researcher and platform lead: Drive.** A service account with the Drive API, the `MHAI models` folder shared with it as Viewer only, its key as the repository secret `MODEL_DRIVE_SA_KEY`, and the folder id as the variable `MODEL_DRIVE_FOLDER_ID`. `drive_check` refuses the run if the account sees anything else or can write.
- **D4, product owner: who approves.** One reviewer's approval of a `models.lock` PR is the sign-off. Agree who may give it (clinical review for a new version), and that it is never the person who trained or promoted the model.
- **H5, product owner: synthetic set v1.1 (before the phase 1 gate).** 150 printed-and-scanned pages, 100 phone photos, and forms hand-filled by paid volunteers from invented records. The intake tool (Task 7) is ready.
- **H6, product owner: the GPU go-ahead.** Needed to evaluate any real model. When it comes, the GPU task also does:
  - **the VLM runtime handshake:** the serving engine reports its version and the hash of the weights it loaded; until then a VLM promotion is refused (`no_runtime`/`runtime_unverified`) and only a dry run is allowed;
  - **the refusal shape:** see "VLM refusals and flags" below;
  - **per-consumer readiness:** today the learning jobs (`approve_correction`) wait behind the model gate with the clinical questions; give each consumer its own readiness so jobs that need no model aren't held.

## Document pipeline phase 0: notes for later tasks

- **Files over 5 GiB: built (conditional multipart upload).** `S3Store.put_new` uploads a file over one PUT's 5 GiB in parts, completed with `If-None-Match: *`, up to 50 GiB (`files.Limits`; the run cap stays 200 GiB). It is off unless `MODEL_STORE_CONDITIONAL_MULTIPART=1`. **For the production store:** run `mhai-models store-probe-multipart` as the writer, set the repository variable `MODEL_STORE_CONDITIONAL_MULTIPART=1` only if it prints `true`, and add the lifecycle rule that aborts incomplete uploads (deploy/model-store/README.md).

- **Layout separation is by seed only (ruling D7).** An eval layout can look like a training one, so the eval score does not measure unseen template families. Held-out layout families (unseen templates) come with set v1.1.
- **File names (ruling D6).** Generated file names must keep digit runs to 5 or fewer: the scanner refuses 6 or more as `filename`. Task 8 names files and must follow this. The renderer itself generates no file names.

- **Volunteer handwriting is not machine-checked (H5).** The intake registers a filled form and records its consent id and role, but nothing reads or verifies what was written. A person must look at each filled sheet (or sign it off) before it joins set v1.1.
- **Consent ids are checked for format only (H5).** Intake accepts `CN-<base32>` and a role from a closed set; it does not look the id up in any consent register. The register itself is a human process outside this repo.
- **Scanner false positive on second-patient result lines.** On `two_patients` pages the second patient's block drops the unit from each result line and labels the MRN `Record:` rather than `MRN:`, because the scanner reads the drawn text as free text: a UCUM-style unit gives a false positive, and a line such as `TSH 156.96` reads as an id (letters, then five digits), so such lines are left out. Teach the scanner lab-line and UCUM unit shapes in drawn text, then restore the units, the left-out lines and the `MRN:` label (Task 6 minor).
- **Twin-prediction delta for hostile pages (ruling D11).** "Other fields unchanged" compares the prediction on the hostile page with the clean twin's truth. A stricter metric compares it with the extractor's own prediction on the clean twin, so only the change the hostile part caused is counted. Add it as a second hostile metric.
- **VLM refusals and flags (ruling D13).** The OpenAI-compatible extractor cannot refuse or flag today. The response contract becomes `anyOf[MODEL_OUTPUT, {refusal: {reason}}]` mapped to `extractors.Refused`, and phase 1's evaluation wraps the VLM in the pipeline's validation, flagging and confidence step. Until then a raw VLM cannot pass the hostile gate (GPU task / Task 19).
- **Printable pages need a margin of 22 mm.** Only `layouts.printable(...)` layouts carry registration marks; the blank form and record sheet are in `synth/forms.py`.
- **MinIO is test-only (Task 16 departure, ruling D21).** MinIO (server and client) is AGPL: it runs only in the `store` tests and `docker-compose.models.yml`, and is never shipped in an image or used in production. The `minio/minio` and `minio/mc` repositories are no longer published, so the pins are the last community builds still available, `bitnamilegacy/minio` 2025.7.23 and `bitnamilegacy/minio-client` 2025.7.21 (frozen in August 2025), by digest. They get no more fixes: replace them if a maintained build appears, and never expose them beyond loopback. Dependabot ignores both: their `latest` tag is an older build (2025.5.24 and 2025.5.21), so a digest update from it is a downgrade. #208 was one (the server went to 2025.5.24) and was reverted; update the pins by hand.
- **The SDK loggers are held at ERROR.** `S3Store` raises the `boto3`, `botocore`, `s3transfer` and `urllib3` loggers to ERROR, because their debug output has endpoints, keys and signed request details. Don't lower them in a service that holds store credentials.
- **A test split's version keeps five digits or fewer in all (Task 17).** The synthetic-data scanner refuses a joined digit run of 6 or more anywhere in `testset.json`, the `version` field included (`1.10.100` fails the build; `1.0.0` and `2.15.3` pass).
- **Pinnable roles are the roles with an evaluation suite (Task 20).** `lock.ROLES` is `promote.SUITES`' keys (`extract`, and `cca` with the `clinical_answer` suite and the `answer` gate, which scores the GGUF itself through llama.cpp), since only those can pass a gate. A role such as `ocr` or `nli` joins the production lock when its suite exists.
- **Eval claim (Task 17).** A build first reserves `eval/<suite>/<version>/claim.json` (conditional create), so a second build of the same version stops before it generates or uploads anything. A build that fails after the claim leaves files under a version that can never be built again: use the next version.

## Before scale: operations

The pilot's baseline (deploy/README.md, "Operations"; B-66) is lean: nightly `age`-encrypted `pg_dump` with rotation and an optional offsite copy, a weekly restore test the operator runs, and a five-minute health check that posts to one webhook. Bring these in before a second hospital, or when the trigger named comes first.

- **Metrics and dashboards:** Prometheus (core's `/metrics`, node and cAdvisor exporters), Grafana, and Alertmanager routing the alerts already named in deploy/README.md ("Cloud models": `mhai_cloud_alerts_total`, the budget, settle failures) and H5's Analysis alerts. Today nothing scrapes them. Before a second hospital.
- **Point-in-time recovery:** WAL archiving (pgBackRest or WAL-G) to the offsite bucket, so a restore loses minutes rather than up to a day. Before a second hospital, or when the pilot's data-loss tolerance is set below a day.
- **Offsite on by default, object lock and a second region:** today offsite is optional and its retention is a bucket lifecycle rule. Make it required, with compliance-mode object lock. Before real data beyond the pilot hospital.
- **Automated restore test** on a separate machine holding the private key (a scheduled job), instead of the operator by hand weekly. With the metrics stack.
- **An external uptime probe** (outside the host: the host down sends no alert today) and **paging/escalation** (on-call rota, a second contact). Before a second hospital; the uptime probe as soon as someone names the service.
- **The pipeline's health over NATS** (`pipeline.health`) in the health check; today only its container state is checked.
- **JetStream encryption at rest and backup** if `DEAD` or an EMR stream ever holds something not rebuildable (deploy/README.md, "What is backed up").
- **A shared limiter for `/me/draft`** (60 calls a minute per person, in each core copy today, like the Analysis reads), when core runs more than one copy. Draft autosave is **on for the live site by owner decision, 1 Dec 2026** (`CORE_DRAFTS=true` in the live `.env`; code default `false`).
- **Backup key custody:** the private key's holders, rotation (a new recipient, old backups re-encrypted or aged out) and the recovery drill written down by the operations owner.

## Before scale: model promotion controls left out of the lean version

The lean rewrite (11 Nov 2026, product owner: a hospital test quickly) kept the patient-safety line (the AI service refuses any model whose files, hash or signature don't match `models.lock`, and fails closed) and left these out. Each comes back at the trigger named.

- **Protected GitHub environments** (`model-eval`, `model-promotion`, `model-signoff`, main-only, required reviewers, prevent self-review) and write secrets held as environment secrets. Today the secrets are repository secrets and any workflow a writer edits can read them. Bring back before a second hospital, or as soon as anyone outside the core team can push branches.
- **The separate two-person sign-off** (`model-signoff.yml`, a signed `signoff.json` in the store, a clinical and a platform reviewer from `models/reviewers.json`, never the author, promoter or trainer, a `Clinical note:` on rollbacks, and the loader requiring the sign-off in production). Today one reviewer approving the PR is the sign-off and the loader trusts the lock it is given. Bring back before a second hospital or a second model role.
- **Branch protection (H4):** CODEOWNERS with two owners on `.github/`, `models/` and `modelstore/`, approval of the latest push, up-to-date branches, merge commits only, `lock-check` as a required check. Bring back with the sign-off.
- **lock-check running main's code and data** (D31: main's checkout, the head lock read from git at the head sha, reviewers and thresholds from main) and **a lock change travelling alone** (D35b allow-list). Today lock-check runs the PR's code; only the trust policy comes from main. Bring back with the sign-off.
- **Cloud KMS or HSM keys, one per purpose** (H1: manifests and test sets apart from sign-offs, non-exportable, reachable only by the environments' federated identities, and a trust policy that refuses a shared key). Today one Ed25519 key in a repository secret signs both; the purpose stays bound in the signed bytes. Bring back with the environments, or at once if the key may have leaked.
- **Object lock in compliance mode and the retention periods** (H2: candidate, approved and test-split retention, a cap on every lock, `s3:PutObjectRetention` limited to compliance mode, legal holds denied). Today the bucket is plain, nobody may delete, and the hashes catch any overwrite. Bring back before the first real (non-synthetic) model or when the compliance lead sets the periods.
- **Separate store roles** (promoter, eval writer, eval reader, sign-off): today a writer and a reader, and the reader also reads the locked test split. Bring back with the environments.
- **Accepted startup risk: lock-check runs the PR's own code.** A PR that edits lock-check (the CLI, `lock.py` or `model-lock.yml`) can pass itself. The safety net is the reviewer who approves the PR, and the AI service, which still verifies every pin's signature against the deployed trust policy and every file's hash before it loads anything. Restore "lock-check runs main's code" (D31, with branch protection) before a second hospital, or as soon as anyone outside the core team can open PRs.
- **Accepted startup risk: the writer key and the signing key are repository secrets.** Anyone with write access could read them through a workflow on a branch. Narrowed: only main's dispatch of `model-promote.yml` and `model-testset.yml` runs the job (a job-level `if`) and passes them; every other trigger or ref gets empty values. Until they move into a protected environment (before scale): keep write access to the repository to the core team, and rotate the signing key (a new trust-policy entry, the old one removed) and the store's writer key when anyone with write access leaves.
- **Key-less Drive access** (H3: a workload identity pool limited to this repository and the environments). Today a service account key in a repository secret. Bring back with the environments.

## Own answer model: before scale (own model PRs 3 and 4, 13-14 Nov)

The local route serves the pinned `cca` GGUF from the `llama` sidecar (profile `ownmodel`), lean and fail closed. The switch is the runbook in `deploy/pilot/README.md` ("Switch a hospital to your own model": `enable-ownmodel.sh`, `eval-local.sh`, `--provider none`, and back). Left out, each back at the trigger named (and the plan's own "Before scale" list):

- **Clinical sign-off of the `clinical_answer` set and its pass mark** (`doceval/thresholds/answer.json`), by the clinical lead, deferred for the pilot like the cloud's (H4). Before a hospital's clinicians rely on own-model answers without reviewing each one, and before a second hospital.
- **The on-host evaluation as a recorded gate**: `eval-local.sh` keeps its summary on the host (`local-eval/`) and the operator copies it to the tracker; nothing stops a switch without one but the runbook. A switch command that refuses without a recent on-host PASS for the pinned alias comes with the sign-off.
- **A published sidecar image pinned by digest** (built and pushed by a workflow for arm64 and amd64) instead of building `deploy/llama` on the host. Before a second host.
- **model-fetch's way out limited to the store's host** (its own proxy or an egress allow-list) rather than a plain network with a route out. It holds only the reader's credential and never sees a question. Before a second hospital.
- **The sidecar re-reading a new pin** by itself: today `enable-ownmodel.sh` restarts the pipeline when `models.lock` changed, and `llama` once when the pipeline reports another alias. Before pins change often.
- **The sidecar's identity proven cryptographically** (attestation or a measured image) rather than our entrypoint plus the alias. Before the sidecar runs on another host than the worker.
- **A per-generation identity check** (the completion's own model id) besides the per-job alias check. With the attestation.
- **The engine version of the running sidecar checked** at start-up (today the image is built at the pinned commit and `warmup.json`'s engine version must be that commit's; the running binary is not asked). With the published image.
- **Per-hospital choice of local model, GPU serving and concurrency**: the plan's "Before scale".

## Open items for the core service

From §11 of the [design](docs/specs/2026-10-26-go-gateway-nats-and-auth-design.md):

- **Mail provider** for invites and password resets. Sign-in is built (Plan 2) without it; invites and forgot/reset wait for it. AWS SES is the suggestion.
- **Scale assumption.** Sizing assumes up to about 50 hospitals and 5,000 staff accounts in the first year. Correct it if talks suggest more.
- **Data Protection Act check** before go-live: data processing agreements with each hospital, and where data is stored. Needs someone qualified.

## Next for the core service (after Plan 2)

- **Plan: operations baseline** — backups and tested restore, monitoring and alerts, failover — before any real patient data. Status of each area: ARCHITECTURE.md, "Operations".
- **Invite flow.** It must close first-sign-in self-enrolment: today a CLI-created account enrols its own two-step at first sign-in, so whoever has the first password owns the second factor. Invites bind enrolment to the invited person. Needs the mail provider.
- **Forgot / reset password** (contract §2.5). Needs the mail provider.
- **Turn core's HTTP API off** (`CORE_HTTP_API=off`, probes only on localhost) once mhai-web's BFF talks to core over NATS. That switch is mhai-web work (its TODO.md, "BFF over NATS"; rollout step 6 of its plan `docs/plans/2026-10-31-bff-nats-transport.md`). The same change brings mhai-web's `contract.ts` in line with Plan 3: `ClinicalResult` gains `trust_band` and `cited_chunk_ids`, and the problem codes gain 405 `method_not_allowed`, 413 `payload_too_large` (both on the NATS path) and 503 `unavailable`.
- **Citations are empty** in `GET /queries/{id}/result` until the pipeline stores citation details: today it stores only `cited_chunk_ids`. Flagged to the product owner and the intelligence lead (Plan 3 T12).
- **Patient ids in questions and tokens** (`pids`, plan departure 7): core's check, the `pids` claim and the job's patient are built (EMR PR 13, off with `CORE_EMR_ENABLED`). Retrieval still returns shared guidelines only until "Ask MHAI about this patient" adds patient-scoped retrieval (EMR follow-ups from PR 13).
- **The shared replay check** (NATS KV) when a request/reply operation first writes data (boundary design, decision 3). Today each worker copy keeps its own `jti` set, which is enough while request/reply operations only read.
- **Hospital setup flow.** `setup_incomplete` hospitals can sign in so the first admin can finish setup; revisit when the flow exists (T8 M8). Decided 1 Dec: `POST /queries` (and feedback, patient lookup) for a `setup_incomplete` hospital is 409 `hospital_not_active`, not 401 (a 401 signed the clinician out on the live site); a platform admin activates the hospital in the platform app (or `core hospitals activate`). Follow-up: a mhai-web activity kind for `hospital.activated` (withheld until then).
- **Admin unlock** for the per-login ceiling, with the staff endpoints (only a trusted device gets past it today); alert on `auth.login.ceiling` audit rows.

### Deferred minors to follow up

From the Plan 2 reviews (task ids in brackets). None blocks merge.

**Database and audit**
- **Audit tail deletion.** The hash chain can't show rows deleted from the end. Add signed checkpoints (`audit_checkpoints`) on a timer. [T4 M6]
- **A cool-down on starting audit chain checks.** One check runs at a time, but `POST /platform/audit/verify` starts a new whole-chain walk (up to 10 minutes) as soon as the last one ends, so an auditor or platform admin can keep one running all the time. Add a cool-down (for example, return the latest run if one finished in the last few minutes). [Plan 4 Task 10]
- **Keep the outcome reply out of the idempotency store.** `POST /platform/audit/verify/runs/{id}/outcome` returns the run with its note, and the Idempotency-Key middleware stores the reply for 72 hours, so the auditor's free-text note sits in `idempotency_keys` too (core-only, not a log or audit payload). Store a reply without the note, or mark the route as not storing its body. [Plan 4 Task 10]
- **Direct `audit_log` inserts.** The app roles can INSERT into `audit_log` without the chain lock. Route every append through a SECURITY DEFINER `audit_append()` and revoke INSERT. [T4 M8]
- **Lateral `SET ROLE` / `set_config`** inside a request transaction can reach `mhai_auth` or another hospital; it needs injected SQL first (RLS guards a forgotten filter, not injection). [T2 M1]
- **RLS tests:** seed every table in `TestRLSWithoutHospitalSeesNothing`; add WITH CHECK tests for UPDATE and the account tables. [T2 M3, M4]
- **Old dev volumes** (from `init.sql`) break `migrate`; document `docker compose down -v` once, or detect and hint. [T2 M5]
- **Uppercase email CHECK** in the DB: moot while `email` is `citext UNIQUE`. [T5 M8]
- **Provisioning can add roles to existing accounts.** Limit it to users made in the same transaction, or a `provision_user()` function; a DB check that a platform account has at most one role. [T5 N1]

**NATS**
- **Every NATS responder checks the reply subject** before answering. NATS lets an `allow_responses` reply go to any subject the requester named, past the allow and deny lists, JetStream API calls with core's account included (`TestReplySubjectIsTheResponderToCheck`; services/nats/README.md). Core on `api.v1.<app>` answers only `_INBOX_bff.<app>.`, and on `authz.v1.grant.<service>` only `_INBOX_worker.<service>.`; workers follow spec §17.2. The rest of the subject must be literal tokens. (Plan 3, Tasks 6, 7, 9)
- **Split NATS accounts before production** (boundary design, decision 10), and in any case before NATS is shared with anything else. This is the only server-side defence against reply-subject abuse: the BFFs and the workers each go in their own account and reach core's subjects through service exports and imports, so a responder's reply can't reach core's JetStream API or KV. It also closes the residual Plan 3 accepted: any worker credential can publish `dead.v1.>` for any hospital (per-hospital permissions or the split fix it).
- **NATS TLS for production.** Built for the split mode (tracker B-67; `docs/deploy/remote-intelligence.md`): `deploy/nats/tls.conf` (`verify: true`, `handshake_first: 300ms`) behind `COMPOSE_FILE=compose.yml:compose.split.yml`, certificates from the private CA (`deploy/tls/`), core and the worker with client certificates. Still open: the demo stays single-host with TLS off; mhai-web's BFFs need their `NATS_TLS_*` set on a split app host; a first real two-host rehearsal before a hospital uses it.
- **Demo NATS (`deploy/nats/nats.conf`):** no JetStream encryption at rest yet (turning `NATS_JS_KEY` on needs the store converted or recreated) (`NATS_BFF_NKEY` is the clinical BFF, `NATS_BFF_PLATFORM_NKEY` the platform one; the clinical name is renamed when the production config is written).
- **NATS v2 ack subjects before a NATS upgrade that turns them on.** From 2.14 the server also accepts the domain-aware ack and flow-control subjects (`$JS.ACK.<domain>.<account hash>.<stream>.<consumer>.>`, feature flag `js_ack_fc_v2`). The default is still v1 in 2.15.3 (`server/feature_flags.go`: "Enabled: TBD"), though the 2.14 upgrade guide said 2.15. Our users' permissions name `$JS.ACK.<stream>.<consumer>.>` exactly (`services/nats/nats.conf`, `emr.conf`, `documents.conf`, `deploy/nats/nats.conf`), so a server that defaults to v2 would refuse every ack. Before moving to such a version, or setting the flag, allow the v2 form for each consumer as well, and check acks end to end (boundary-smoke). #207 moves the dev compose to 2.15; the demo, the split host and the testcontainers stay on 2.10.29 / 2.10.
- **Intelligence workers on a deployed host.** On the demo as the pilot (`INTELLIGENCE_SINGLE_HOST=on`), or on their own server with the split mode (`deploy/intelligence-host/`, `docs/deploy/remote-intelligence.md`). Open there: `request-keys.json` is copied by hand after a request-key rotation.

**Database (Plan 3)**
- **Postgres TLS.** Built for the worker's remote link (tracker B-67): the split mode's server certificate, `pg_hba` admitting `intelligence_app` only over `hostssl` from the intelligence host, and `sslmode=verify-full` with `sslrootcert` required outside development. Still open: core's own `DATABASE_URL` (and the demo's) uses `sslmode=disable` on the app host's internal network; require verified TLS for core too before core and Postgres are ever on different hosts.
- **Role-level defaults on the logins** (deploy note). `core serve` (`db.CheckLoginRole`) and the pipeline refuse a login that gets a role or hospital at connect time from `ALTER ROLE ... SET` or `PGOPTIONS`. Deployments must not set either for `core_app`, `core_provision` or `intelligence_app`.

**Auth**
- **Idempotency panic after commit** re-runs the handler on retry (fails safe); store the tombstone first. [T4 N4]
- **Password pattern checks:** more pass-cases (passphrases containing 1234/qwerty/aaaa, non-ASCII). Optional sorted-blob breached list. [T5 N2, N3]
- **`MFATokens.Consume` retry** on a revision conflict (a double-submitted challenge is refused; fails safe). [T6 N1]
- **Audit `auth.login.failed`** when issuing the mfa_token fails. [T7 N1]
- **Concurrent rehash** cancels an outstanding mfa_token (fails safe). [T7 N2]
- **SelfService** is guarded by path prefix only; explicit HEAD/OPTIONS routes; the auth package is exempt from the direct-tx test. [T8 N1, N2, N3]
- **`TestNoOtherMux`** matches by identifier only (misses aliases, `new(http.ServeMux)`, `http.Handle`). On refresh, run the audience check after the usable check. [T8 M5, M10]
- **argon2 gate sizing.** `runtime.NumCPU()` counts host CPUs in a container; use `GOMAXPROCS` with the cgroup quota (Go 1.25) or a `CORE_ARGON_SLOTS` setting. [final m4]
- **`Cache-Control: no-store` on guard errors** (401/403/503 from authenticate or check on `/auth/*`); set it before `authz.Route`. [final m5]
- **`/readyz` cost.** Unauthenticated, a DB ping plus N KV calls per hit; cache the result for 1–2 s. [final m8]

**Repo and CI**
- **CODEOWNERS** entries without a space (`orchestrator.py@ojies` and two more) match nothing; fix them and add `/services/core/internal/{auth,authz,db,httpx}/` and `/services/nats/`. [final m6]

## Plan 4a follow-ups (built 3 Nov)

- **`run_query`'s lifetime attempts cap blocks a platform retry of a failed question.** `clinical_queries` has no `retry_count` (jobs has), so a retried question runs out of attempts. Decide in Task 12 (the platform retry).
- **`deploy/nats/nats.conf` needs the pipeline user's learning subjects** (`$JS.API.CONSUMER.INFO.JOBS.pipeline_learning`, `$JS.API.CONSUMER.MSG.NEXT.JOBS.pipeline_learning`, `$JS.ACK.JOBS.pipeline_learning.>`) when the pipeline is deployed. `services/nats/nats.conf` (dev, smoke) has them.
- **Refusal audit rows are unthrottled** (`correction.decision_refused`): a signed-in clinician can write one per request. Residual risk, accepted for 4a; the request rate limits bound it.
- **`auth.terms.accepted.version` is user text in a closed schema.** The version string the client sends is stored in the audit payload; pin it to a known list of terms versions.
- **4a: an approved correction whose `approve_correction` job fails or expires has no recovery until 4b's platform retry (Task 12).** The decision stands; on the demo, with no pipeline deployed, every approval ends `job.dead_lettered`/`deadline_exceeded`.
- **`deploy/nats/nats.conf` lacks the pipeline user's learning subjects.** Without them the worker can bind neither durable, so `run_query` stops too. Add them when the pipeline is deployed.
- **The idempotency store keeps a plain SHA-256 of the request body** (for `POST /feedback` this includes free text); key it with an HMAC.

## Deferred from Plan 4 (decided 3 Nov)

- **Document upload and the `ingest_document` job:** moved to the document pipeline plan, with the documents service, object storage and the scanner (Plan 4 design §7). Nothing is uploaded before files can be scanned and read. Plan 4's generic `jobs` table is ready for `ingest_document` and `finalise_document`.
- **`POST /triage` (QDA):** deferred until QDA passes its evaluation and has clinical sign-off. Integrated accuracy is about 30% (tracker KI-2). It will be a `run_triage` job behind the platform's triage switch (design §8).
- **`GET /kb/search`:** deferred until a screen needs it; then a core-initiated, read-only request/reply operation, shared guidelines only until patient ids exist (design §8).
- **Reset the feedback buffer** (tracker B-23, KI-5): moved to the platform settings plan, with `GET /platform/settings`. Buffer rows carry `model_versions`, `cleared_at` and `reset_id`, so the reset is one function plus the route (design §8).
- **Applying corrections to live behaviour:** a CMA-ES run produces only a *proposed* weight set, under clinical change control. The persona vector waits for the pipeline to capture model activations (the intelligence lead's work). KB enrichment waits for patient ids (design §4.8, decisions 3 and 4).
- **The rest of the audit log:** exports, the named-access list and the legal path are built behind `CORE_AUDIT_EXPORTS` (Analysis PR 9, off by default); turning them on needs H3's sign-off on the legal path (design §8.9), mhai-web's kinds for `legal_reference.created` and `analysis.legal_resolved` and its named-view facts (H6), and live letter copies from the documents service (H5; until then a named export citing a non-demo letter is 503). The bell and email on a broken chain wait for the notifications service.
- **mhai-web dependency:** six audit event kinds (`answer_agreed`, `review_withdrawn`, `review_refused`, `learning_recorded`, `audit_check_started`, `audit_check_finished`) ship with mhai-web PR #129; `testdata/web-audit-vocabulary.json` takes them as shipped (27 Nov, `pending_in_web` empty). Until #129 is merged and deployed, those entries still show as "can't be displayed". mhai-web must also accept a health reading without the `documents` and `clean_up` parts (decision 7).
- **mhai-web: approved and rejected on `review_submitted`.** Core sends no `facts.state` on a review entry, because mhai-web's `state` takes only `running`, `intact`, `broken` and `error`. Until mhai-web adds `approved` and `rejected` (and core sends them), the audit list does not show how a correction was decided (Plan 4 ruling R22).
- **mhai-web: kinds for the 17 Plan 2 and 3 actions that have none** (for example `intelligence.granted`, `query.completed`, `auth.mfa.verified`), and for the per-job `job.retried` and `job.cancelled` rows. Core sends each as a withheld row, the bare undisplayable entry, so nothing leaks; the audit list is noisy until mhai-web adds the kinds (Plan 4 rulings R21 and R24).
- **mhai-web: `searched_kind` values `person`, `hospital` and `run`.** Core records a person-picker search, a read of the audit hospitals list and a read of the chain checks (the runs list, a run, the integrity status) as `audit.searched` with `searched_kind` `person`, `hospital` or `run` (Plan 4 Tasks 9 and 10). mhai-web's `facts.searched_kind` takes only `event`, `request`, `export`, `clearance` and `pseudonym`, so the catalogue gates those rows out (`searchedInWeb`) and they show as "can't be displayed". When mhai-web takes the values, widen `searchedInWeb` and the reader's `audit.searched` gate in `services/core/internal/audit/`, and refresh `testdata/web-audit-vocabulary.json`.
- **mhai-web: an `analyst` actor role.** mhai-web's `ActorRole` has no `analyst`, so an audit entry whose actor is an analyst and nothing else is sent as the bare entry ("can't be displayed"), and the person picker (`GET /platform/audit/people`) leaves analyst-only accounts out (Plan 4 Task 9 ruling). When mhai-web adds the role, add it to `actorRoles` in `services/core/internal/audit/reader.go` and to `AuditPerson`/`AuditEvent` in `openapi.yaml`.

## Plan 4b follow-ups (final review)

- **Audit list filters still see attributes of rows sent bare.** A filter (`person`, `hospital`, `type`, `outcome`, `flagged`, `from`, `to`) matches on a row's real attributes even when the row is sent as the bare entry, so a filtered result can tell a platform admin or auditor something about a withheld row. Metadata only, no payload or free text (final review M2).
- **A user name that can't be shown makes the integrity page 500.** A run's `by` or note author whose name fails the display rules fails the whole read. Validate names at provisioning so none can be stored (M4).
- **The contact name is counted in runes in core and in UTF-16 units in mhai-web, and U+FFFD is not refused.** A name of 120 runes with characters outside the basic plane can pass core and fail mhai-web. Count UTF-16 units in `SecurityContactOK` and refuse U+FFFD, in `deploy/setup-host.sh` too (M7).
- **The `audit_chain_broken` gauge is stale on the copy walking the scheduled check.** The copy that is walking the scheduled check does not refresh its gauge until the walk ends, so it can show an old value for up to the 10-minute budget (M8).

## Plan 4c follow-ups (Task 11 review)

- **The non-superuser migrate path for 00015, 00016 and 00017.** On a CREATEROLE (not superuser) migration login, 00015's `ALTER FUNCTION ... OWNER TO mhai_health_reader` needs the new owner to hold CREATE on schema `public`, which it doesn't (it has USAGE only); 00016 and 00017 hand functions and tables to their reader roles the same way. On PG16 a CREATEROLE runner also gets ADMIN membership of roles it creates automatically, which the hand-over and the temp-grant path must account for. Grant for the hand-over and revoke after, or run these steps as a superuser. The demo migrates as a superuser, so it isn't affected.
- **Bound the health failures scan with retention.** `mhai_health_failures()` counts every failed question and job, however old (partial indexes on failed rows keep it to those rows). Once the retention plan purges old jobs and questions, the scan is bounded by it; until then it grows with the failed rows kept.

## Plan 4c follow-ups (Task 12 review)

- **mhai-web: map `validation_failed` on the failed jobs writes.** Core answers a bad id list, reason or note on `POST /platform/jobs/retry` and `/cancel` with 422 `validation_failed`, the code every core route uses; contract §14.8.3 says 422 `invalid`. mhai-web must map `validation_failed` there (recorded in spec §16, 4c).
- **mhai-web: a facts key for the cancel reason.** The `jobs_cancelled` audit entry sends `facts.job_count` only: the batch row stores the reason (`no_longer_needed`, `cant_succeed`, `other`), but mhai-web has no facts key for it, so Activity can't show the reason in words as §14.8.3 asks. When mhai-web adds one, map `reason` in the `job.cancelled` catalogue row (`services/core/internal/audit/catalogue.go`) and refresh `testdata/web-audit-vocabulary.json`.
- **Deploy order for 00016.** The `run_query` worker's claim reads `clinical_queries.retry_count` (00016): migrate before deploying the worker (the usual order).

## Plan 4c follow-ups (Task 13 review)

- **Guardrail statistics: bound-based narrowing is residual risk.** The rules and the property test prove that no hidden cell can be solved for exactly (linear elimination over every row, column and total). They don't check bounds: someone using non-negativity, and knowing that a first-hidden cell is 1 to 4, can sometimes narrow a hidden cell to a range (a full check needs linear programming over the bounds). Plan 7c adds the time dimension (weeks, months and quarters of one quarter, with shown zeros and onboarding as known), which gives more bounds to narrow with; the same residual covers it, and distinct counts and medians over nested periods (bounds only).
- **Analytics: hidden members of a set (fixed in 7c-1, R41a-5; for the privacy lead with Q4/H1).** A union or other combination of hidden cells short of a published set can be solved by linear algebra on the JSON; the first build measured 10 of 91,380 unions exposed at 1 to 4. The guard now checks every set whole by rank: nothing about its hidden members may become determined but their full sum. Measured after the fix: **0 of 38,469** published sets with two or more hidden members (1,234 with 11 or more, crowded histories of 15 to 20 hospitals) violate it, by the JSON-side exact check (`TestHistorySetsFromRouteJSON`). Residual: combinations across different sets that aren't any set's (e.g. a week of one hospital with a month of another) are covered only by the cell and set-sum checks, and bound-based narrowing stays as below. The guard's quarter at 50 hospitals takes 39 to 57 s of its 60 s budget on the build host: watch it as hospitals grow (a period past the budget is retried, then stored unavailable).
- **Guardrail statistics: snapshot retention.** `guardrail_snapshots` keeps three rows a day (one per period) and nothing deletes them (`mhai_platform` holds SELECT and INSERT only). Add a sweep with the retention plan; the rows hold guarded figures only. Concurrent first requests on several core copies may each compute the day once (only one row is kept and served). Plan 7c's `analytics_snapshots`, `analytics_period_counts` and `analytics_frozen_periods` need the same sweep (keep at least 12 weeks, 12 months and 8 quarters), and `analytics_changes`, `analytics_follow_ups` and `analytics_change_runs` keep 13 months (spec §12); `guardrail_snapshots` can go once the rolling windows pass their sunset.

## Plan 4c follow-ups (final)

- **mhai-web: `HealthOut` must accept `clean_up` and `documents` missing** (decision 7); core does not send them until those services exist.
- **Health `versions` and the evidence part.** `HealthResponse` carries no NLI flag or model versions, so `versions` is `[]` and `evidence` is ok only when `models_ready` (R33). Extend the intelligence boundary's health reply.
- **Smoke: no check that a retried dead letter completes.** The forced dead letter has no stored patient data, so the pipeline may fail it again; the smoke test checks only that the retry is accepted.

- **Tag dead letters with their retry generation.** A `deadline_exceeded` letter for a retried row is ignored because the row's own deadline hasn't passed (final review fix 1), but a stale letter with another code (`unavailable`, `internal`) can still fail a freshly retried row. Put the row's `retry_count` in the job message and the letter, and ignore a letter whose generation isn't the row's.
- **Health `overall` timing includes the time before a retry.** A retried question's timings run from its first creation (M2).
- **One bad row aborts the whole retry batch.** Use a savepoint per row, so one failing row is skipped, not the call (M4).
- **The two `job.cancelled` shapes accept each other's reasons.** The platform's cancel batch (`job_count`, `reason`) and the system's per-job rows share an action name and validation; separate them (M6).
- **Test-only mutable globals in production code:** `guardClock`, `skipBridge` (smallgroup) and `jobsTableFault` can be set by any code in the package; move them behind build-tagged files or constructor options (M7).

## Test follow-ups

- **Interop test of the health probe against the real Python worker.** The sampler's `pipeline.health` token (svc:core, no roles, the fixed probe hospital id) is tested only against a Go fake. Add a test, in the smoke run or the boundary tests, that the Python `pipeline.health` handler accepts it and answers `models_ready` and `database_ready`.

## Under consideration

- **Fast intelligence service (parked 27 Oct, product owner).** Serve the models on a rented cloud GPU, aiming for millisecond steps and a checked answer in about 3 s instead of 8–30 s. The approach: vLLM, compiled small models, streaming, FP8 and speculative decoding. The draft design, with the questions to answer first, is in `docs/specs/2026-10-27-intelligence-performance-design.md`. It needs the Python-over-NATS boundary in place, plus a GPU budget (about $1,400 a month for one L40S) and clinical sign-off for FP8 and streaming.

## Backend contracts the frontend uses on sample data

mhai-web has built these screens against contracts that are marked **Assumed** or proposed. Each needs building here, or confirming as built:

- §10 Analysis (Plan 6), and the hospital side of clearance letters (Plan 11a).
- §14.10 platform clearances and the named-access switch (Plan 11b), including the `today` fields and revoke refusals (`same_person`, `same_side`).
- Named access in Analysis (Plan 11c): `POST /analysis/patients/named` and `clearance/me` with `reason`.
- §14.11 record connections (platform admin) and §12 EMR alert settings, routing and evidence (hospital side) (Plan 13).
- §14.8 platform analysis across hospitals (Plan 12, designed only).

- **Notifications service** (designed, `services/notifications/`): delivers what core decides, by email first (SMS and WhatsApp later); the in-app inbox and the clinician bell stay in core. See the [design](docs/designs/2026-11-19-notifications-service.md) and ADR 0018.

- **EMR integration service** (`services/emr/`): connectors per EMR type, mapping, normalisation, patient index (ADR 0009, ADR 0014). Its own service, isolated from core because it holds outside credentials. Designed and planned (see "What's left").
- **Documents service** (`services/documents/`, being built): uploads, letters, virus scanning, encrypted object storage, page images, the review routes. Designed in [docs/designs/2026-11-14-documents-service.md](docs/designs/2026-11-14-documents-service.md) (ADR 0016); exports and signed links aren't in it.
- **Model serving** (planned): GPU model hosts, from the parked performance plan.

- **Document structuring pipeline** (designed 28 Oct, product owner approved the design work): scanned documents and records (PDF or image, later handwriting) become reviewed, normalised clinical records. Upload through the documents service (virus scan, sandboxed rasterising, per-hospital object storage), the `ingest_document` job, OCR and layout, vision-language extraction into a versioned schema with per-field confidence and page location, normalisation to the ADR 0009 canonical model, validation, a review queue (patient match always by a person), `finalise_document`, then events into EMR abnormality screening. Self-hosted open-weight models only; the model is chosen by an evaluation on a synthetic set. Phase 1 is typed lab reports. Open questions in §11. See the [design](docs/specs/2026-10-28-document-pipeline-and-model-promotion-design.md) §3–§6 and §10.
- **Model promotion flow (notebooks → model store → production):** notebooks save weights to Google Drive (synthetic or approved de-identified data only); a CI workflow runs `mhai-models promote` with a read-only, one-folder Drive account; safetensors only; SHA-256, our own evaluation, model card, data statement; an immutable, signed version in the model store (object storage with object lock); production pins it in `models.lock` through a `clinical-review` PR, verifies every hash at load, and rolls back by pinning the previous approved version. `model_versions()` is recorded with every result. See the [design](docs/specs/2026-10-28-document-pipeline-and-model-promotion-design.md) §7–§8.
