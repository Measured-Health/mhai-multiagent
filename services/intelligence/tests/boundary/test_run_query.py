"""The run_query job against live NATS 2.10 (JetStream, the real nats.conf)
and Postgres 16 migrated by core (spec §8.2, §9.2-9.4, §12). Marked
`boundary`: needs Docker. Models are the stub client: no weights load.

Core is played by a gateway connection: it makes the JOBS and DEAD streams
and their consumers as bus.EnsureStreams does (ack_wait shortened where a
test waits for a redelivery), publishes jobs with the test-only signer's
tokens, and reads dead letters through core_dead. Every id, question and
password here is synthetic.
"""

from __future__ import annotations

import asyncio
import json
import logging
import re
import threading
import time
import uuid
from collections.abc import AsyncIterator, Awaitable, Callable
from dataclasses import dataclass, field, replace
from pathlib import Path
from typing import Any

import nats
import psycopg
import pytest
from nats.aio.client import Client
from nats.js import api

from intelligence.boundary import envelope, jobs_repo
from intelligence.boundary.cloud import vocab
from intelligence.boundary.cloud.apikey import ApiKey
from intelligence.boundary.cloud.client import CloudModelClient
from intelligence.boundary.cloud.settings import ProviderSettings
from intelligence.boundary.config import WorkerSettings
from intelligence.boundary.db import Database, DatabaseError
from intelligence.boundary.jobs.run_query import JobSettings, RunQuery
from intelligence.boundary.keys import TrustedKeys
from intelligence.boundary.models import (
    Generation,
    ModelClient,
    ModelRouter,
    StubModelClient,
    Verification,
    stub_parts,
)
from intelligence.boundary.operations import Operations
from intelligence.boundary.pb import envelope_pb2, pipeline_pb2
from intelligence.boundary.replay import JtiSet
from intelligence.boundary.services import pipeline
from intelligence.boundary.verify import Verifier
from intelligence.boundary.worker import Worker
from intelligence.utils import progress as live
from tests.boundary.cloud.conftest import (
    BASE_URL,
    FAKE_KEY,
    MODEL,
    CapturingTransport,
    FakeAdapter,
)
from tests.boundary.conftest import (
    INTELLIGENCE_DB_PASSWORD,
    INTELLIGENCE_DB_USER,
    NatsServer,
    Postgres,
)
from tests.boundary.tokens import JOB_SCHEMA, RID, Signer

pytestmark = pytest.mark.boundary

HOSPITAL_A = "a11a11a1-0000-4000-8000-0000000000a1"
HOSPITAL_B = "b11b11b1-0000-4000-8000-0000000000b1"
HOSPITAL_C = "c11c11c1-0000-4000-8000-0000000000c1"  # deactivated
MARKER = "SYNTHETIC-PHI-MARKER-7f3a"
FAST_NAKS = (0.2, 0.2, 0.2, 0.2)


# --- core's side, played by the test ----------------------------------------------


async def _connect(server: NatsServer, user: str, inbox: str) -> Client:
    return await nats.connect(
        server.url(user), inbox_prefix=inbox, allow_reconnect=False, connect_timeout=5
    )


async def ensure_streams(js: Any, ack_wait: float, max_deliver: int = 5) -> None:
    """bus.EnsureStreams' JOBS, DEAD, pipeline, pipeline_learning and
    core_dead (values from streams.go), with ack_wait as the test needs."""
    await js.add_stream(
        api.StreamConfig(
            name="JOBS",
            subjects=["jobs.v1.>"],
            storage=api.StorageType.FILE,
            retention=api.RetentionPolicy.WORK_QUEUE,
            discard=api.DiscardPolicy.NEW,
            max_msgs_per_subject=200,
            max_msg_size=72 << 10,
            max_bytes=256 << 20,
            duplicate_window=120,
        )
    )
    await js.add_stream(
        api.StreamConfig(
            name="DEAD",
            subjects=["dead.v1.>"],
            storage=api.StorageType.FILE,
            retention=api.RetentionPolicy.LIMITS,
            discard=api.DiscardPolicy.OLD,
            max_msgs_per_subject=10000,
            max_msg_size=4 << 10,
            max_bytes=64 << 20,
        )
    )
    await js.add_consumer(
        "JOBS",
        api.ConsumerConfig(
            durable_name="pipeline",
            filter_subject="jobs.v1.*.run_query",
            ack_policy=api.AckPolicy.EXPLICIT,
            ack_wait=ack_wait,
            max_deliver=max_deliver,
            max_ack_pending=8,
        ),
    )
    await js.add_consumer(
        "JOBS",
        api.ConsumerConfig(
            durable_name="pipeline_learning",
            filter_subject="jobs.v1.*.approve_correction",
            ack_policy=api.AckPolicy.EXPLICIT,
            ack_wait=ack_wait,
            max_deliver=max_deliver,
            max_ack_pending=4,
        ),
    )
    await js.add_consumer(
        "DEAD",
        api.ConsumerConfig(
            durable_name="core_dead", ack_policy=api.AckPolicy.EXPLICIT, ack_wait=30
        ),
    )


@dataclass
class Env:
    server: NatsServer
    postgres: Postgres
    core: Client
    js: Any
    keys_file: Path
    signer: Signer
    db: Database
    workers: list[Worker] = field(default_factory=list)
    gates: list[threading.Event] = field(default_factory=list)
    _dead: Any = None

    # jobs

    def job(
        self, qid: str, hid: str = HOSPITAL_A, *, ttl: int = 600, iat: int | None = None
    ) -> tuple[str, dict[str, str], bytes]:
        body = pipeline_pb2.RunQueryJob(query_id=qid).SerializeToString(deterministic=True)
        subject = f"jobs.v1.{hid}.run_query"
        tok = self.signer.mint_job(
            body,
            hid=hid,
            nsub=subject,
            jti=uuid.uuid4().hex,
            iat=int(time.time()) if iat is None else iat,
            ttl=ttl,
        )
        headers = {envelope.TOKEN: tok, envelope.SCHEMA: JOB_SCHEMA, envelope.REQUEST_ID: RID}
        return subject, headers, body

    async def publish(
        self, qid: str, hid: str = HOSPITAL_A, *, msg_id: str | None = None, **kw: Any
    ) -> tuple[str, dict[str, str], bytes]:
        subject, headers, body = self.job(qid, hid, **kw)
        await self.send(subject, headers, body, msg_id=msg_id if msg_id is not None else qid)
        return subject, headers, body

    async def send(
        self, subject: str, headers: dict[str, str], body: bytes, *, msg_id: str | None = None
    ) -> None:
        h = dict(headers)
        if msg_id:
            h["Nats-Msg-Id"] = msg_id
        await self.js.publish(subject, body, headers=h, stream="JOBS")

    async def dead_letters(self, want: int = 1, timeout: float = 10.0) -> list[Any]:
        if self._dead is None:
            self._dead = await self.js.pull_subscribe_bind(durable="core_dead", stream="DEAD")
        out: list[Any] = []
        end = time.monotonic() + timeout
        while len(out) < want and time.monotonic() < end:
            try:
                msgs = await self._dead.fetch(want - len(out), timeout=0.5)
            except nats.errors.TimeoutError:
                continue
            for m in msgs:
                d = envelope_pb2.DeadLetter()
                d.ParseFromString(m.data)
                out.append((m.subject, d))
                await m.ack()
        return out

    async def consumer(self) -> Any:
        return await self.js.consumer_info("JOBS", "pipeline")

    async def settled(self, timeout: float = 10.0) -> bool:
        """The job left the queue: nothing pending, nothing unacked."""
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            ci = await self.consumer()
            if ci.num_ack_pending == 0 and ci.num_pending == 0:
                return True
            await asyncio.sleep(0.1)
        return False

    # workers

    async def start(
        self,
        models: ModelClient | ModelRouter,
        *,
        settings: JobSettings | None = None,
        max_concurrency: int = 2,
        after_commit: Callable[[], None] | None = None,
        wip_clock: Callable[[], float] | None = None,
        database: Database | None | bool = True,
    ) -> tuple[Worker, RunQuery]:
        ws = WorkerSettings(
            service="pipeline",
            nats_url=self.server.url("pipeline"),
            trusted_keys_path=str(self.keys_file),
            max_concurrency=max_concurrency,
            development=True,
        )
        verifier = Verifier(
            TrustedKeys.from_encoded(self.signer.encoded_keys()),
            "pipeline",
            Operations.load(development=True),
            JtiSet(time.time),
            time.time,
        )
        db = self.db if database is True else (database or None)
        kw: dict[str, Any] = {}
        if wip_clock is not None:
            kw["wip_clock"] = wip_clock
        runner = RunQuery(
            db,
            models,
            settings or JobSettings(tick=0.05, nak_delays=FAST_NAKS),
            clock=time.time,
            after_commit=after_commit,
            max_concurrency=max_concurrency,
            **kw,
        )
        w = Worker(
            ws,
            pipeline.handlers(),
            verifier,
            jobs={"run_query": runner.handle},
            jobs_ready=runner.ready,
        )
        w.fetch_timeout = 0.5
        await w.start()
        self.workers.append(w)
        return w, runner

    def gate(self) -> threading.Event:
        g = threading.Event()
        self.gates.append(g)
        return g


@pytest.fixture
async def database(postgres: Postgres) -> AsyncIterator[Database]:
    db = Database(
        postgres.intelligence_url,
        user=INTELLIGENCE_DB_USER,
        password=INTELLIGENCE_DB_PASSWORD,
        max_size=6,
    )
    await db.open()
    try:
        yield db
    finally:
        await db.close()


@pytest.fixture
def keys_file(tmp_path: Path, signer: Signer) -> Path:
    p = tmp_path / "trusted.json"
    p.write_text(json.dumps({"keys": signer.encoded_keys()}))
    return p


MakeEnv = Callable[..., Awaitable[Env]]


@pytest.fixture
async def make_env(
    fresh_nats: NatsServer,
    postgres: Postgres,
    database: Database,
    keys_file: Path,
    signer: Signer,
) -> AsyncIterator[MakeEnv]:
    envs: list[Env] = []

    async def make(ack_wait: float = 30.0, max_deliver: int = 5) -> Env:
        core = await _connect(fresh_nats, "gateway", "_INBOX_gateway")
        js = core.jetstream()
        await ensure_streams(js, ack_wait, max_deliver)
        e = Env(fresh_nats, postgres, core, js, keys_file, signer, database)
        envs.append(e)
        return e

    yield make
    for e in envs:
        for g in e.gates:
            g.set()  # free any stub thread still blocked
        for w in e.workers:
            await w.abort()
        await e.core.close()


# --- Postgres, as the superuser (test-only) ------------------------------------------


async def su(pg: Postgres) -> psycopg.AsyncConnection[Any]:
    return await psycopg.AsyncConnection.connect(pg.url, autocommit=True)


async def set_policy(conn: Any, hid: str, provider: str | None) -> None:
    """The hospital's model policy, as the platform admin sets it (core's
    routes; here the superuser): provider None is no policy (local)."""
    if provider is None:
        await conn.execute("DELETE FROM hospital_model_policy WHERE hospital_id = %s", (hid,))
        return
    await conn.execute(
        "INSERT INTO hospital_model_policy (hospital_id, cloud_provider, agreement_ref) "
        "VALUES (%s, %s, 'DEMO-SYNTHETIC') ON CONFLICT (hospital_id) DO UPDATE "
        "SET cloud_provider = EXCLUDED.cloud_provider, agreement_ref = EXCLUDED.agreement_ref",
        (hid, provider),
    )


async def seed_query(
    pg: Postgres,
    hid: str = HOSPITAL_A,
    question: str = "",
    provider: str | None = None,
    patient: dict[str, Any] | None = None,
    interactive: str | None = None,
) -> str:
    """A queued question. The hospital's policy is set first (provider None:
    none), so core's trigger routes the row: local, or cloud:<provider>.
    interactive is the position core asks for (00069's trigger stores the
    lowest of it and the hospital's; None: off, as before)."""
    qid = str(uuid.uuid4())
    async with await su(pg) as conn:
        for h, code in ((HOSPITAL_A, "T11A"), (HOSPITAL_B, "T11B")):
            await conn.execute(
                "INSERT INTO hospitals (id, name, short_code, status, time_zone) "
                "VALUES (%s, %s, %s, 'active', 'UTC') ON CONFLICT (id) DO NOTHING",
                (h, "Synthetic Hospital " + code, code),
            )
        await set_policy(conn, hid, provider)
        await conn.execute(
            "INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type) "
            "VALUES ('KB#0001', NULL, 'Synthetic shared guideline.', 'guideline') "
            "ON CONFLICT DO NOTHING"
        )
        # Chunks no question here may use: a patient's own record (no patient
        # id yet, departure 7), a hospital row posing as reference, and
        # another hospital's guideline (RLS).
        for chunk_id, h, ctype, source in (
            ("KB#A-PAT", HOSPITAL_A, "lab", "P-SYN-1"),
            ("KB#A-REF", HOSPITAL_A, "guideline", "reference"),
            ("KB#B-GUIDE", HOSPITAL_B, "guideline", None),
        ):
            await conn.execute(
                "INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type, "
                "source_patient_id) VALUES (%s, %s, 'Synthetic chunk.', %s, %s) "
                "ON CONFLICT DO NOTHING",
                (chunk_id, h, ctype, source),
            )
        await conn.execute(
            "INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, "
            "patient_data_json, request_id, interactive) VALUES (%s, %s, %s, 'routine', %s, %s, %s)",
            (
                qid,
                hid,
                question or "Synthetic question for a synthetic patient",
                json.dumps(
                    patient if patient is not None else {"note": "synthetic", "marker": MARKER}
                ),
                RID,
                interactive,
            ),
        )
    return qid


async def row(pg: Postgres, qid: str) -> dict[str, Any]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT status, error, attempts, started_at, completed_at, progress, current_stage, "
            "lease_until FROM clinical_queries WHERE id = %s",
            (qid,),
        )
        r = await cur.fetchone()
        assert r is not None
        keys = (
            "status",
            "error",
            "attempts",
            "started_at",
            "completed_at",
            "progress",
            "current_stage",
            "lease_until",
        )
        return dict(zip(keys, r, strict=True))


async def count(pg: Postgres, table: str, qid: str, action: str | None = None) -> int:
    q = {
        "decisions": "SELECT count(*) FROM clinical_decisions WHERE query_id = %s",
        "hga": "SELECT count(*) FROM hga_evaluations WHERE query_id = %s",
        "outbox": "SELECT count(*) FROM intelligence_audit_outbox WHERE query_id = %s",
    }[table]
    params: tuple[Any, ...] = (qid,)
    if action is not None:
        q += " AND action = %s"
        params = (qid, action)
    async with await su(pg) as conn:
        cur = await conn.execute(q, params)
        r = await cur.fetchone()
        assert r is not None
        return int(r[0])


async def outbox(pg: Postgres, qid: str) -> list[tuple[str, str, dict[str, Any]]]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT action, hospital_id::text, payload FROM intelligence_audit_outbox "
            "WHERE query_id = %s ORDER BY id",
            (qid,),
        )
        return [(a, h, p) for a, h, p in await cur.fetchall()]


async def until(pred: Callable[[], Awaitable[bool]], timeout: float = 15.0) -> bool:
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if await pred():
            return True
        await asyncio.sleep(0.05)
    return await pred()


async def status_is(pg: Postgres, qid: str, *want: str) -> bool:
    return (await row(pg, qid))["status"] in want


def started(stub: StubModelClient, stage: str) -> Callable[[], Awaitable[bool]]:
    async def p() -> bool:
        return stub.started[stage].is_set()

    return p


# --- the two client kinds (plan Task 10, design section 12) ---------------------------

KINDS = ("stub", "cloud_fake")
PROVIDER = {"stub": None, "cloud_fake": "anthropic"}


class Controlled:
    """A client with the stub's stage controls (fail, raises, block,
    started, calls) in front of it, so the job tests run unchanged on the
    cloud path."""

    def __init__(self, inner: Any, controls: StubModelClient) -> None:
        self.inner = inner
        self.controls = controls

    def mask(self, text: str) -> str:
        self.controls._enter("mask")
        return self.inner.mask(text)  # type: ignore[no-any-return]

    def generate(self, *args: Any, **kw: Any) -> Generation:
        self.controls._enter("generate")
        return self.inner.generate(*args, **kw)  # type: ignore[no-any-return]

    def verify(self, generation: Generation) -> Verification:
        self.controls._enter("verify")
        return self.inner.verify(generation)  # type: ignore[no-any-return]

    def model_versions(self) -> dict[str, str]:
        return self.inner.model_versions()  # type: ignore[no-any-return]


@dataclass
class CloudFake:
    """cloud_fake: a ModelRouter whose anthropic client is a CloudModelClient
    over FakeAdapter and the stub's local parts (no models), every request
    captured, nothing sent anywhere."""

    router: ModelRouter
    cloud: CloudModelClient
    adapter: FakeAdapter
    transport: CapturingTransport
    controls: StubModelClient


def cloud_fake(
    adapter: Any = None,
    *,
    provider: str = "anthropic",
    transport: CapturingTransport | None = None,
    **controls: Any,
) -> CloudFake:
    """FakeAdapter by default; a real adapter (PR D) with the transport
    that answers for it."""
    build, versions = stub_parts()
    adapter = adapter or FakeAdapter()
    transport = transport or CapturingTransport()
    base = BASE_URL if provider == "anthropic" else vocab.BASE_URLS[provider]
    settings = ProviderSettings(provider, MODEL, ApiKey(FAKE_KEY), None, base)
    cloud = CloudModelClient(settings, adapter, build, versions, transport, sleep=lambda s: None)
    ctl = StubModelClient(**controls)
    router = ModelRouter(StubModelClient(), {provider: Controlled(cloud, ctl)})
    return CloudFake(router, cloud, adapter, transport, ctl)


def models_for(kind: str, **controls: Any) -> tuple[Any, StubModelClient]:
    """(what the worker runs, the stub whose controls and counters the test
    reads) for a client kind."""
    if kind == "stub":
        stub = StubModelClient(**controls)
        return stub, stub
    f = cloud_fake(**controls)
    return f.router, f.controls


# --- the tests ---------------------------------------------------------------------


async def test_job_runs_to_completed(
    make_env: MakeEnv, postgres: Postgres, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    env = await make_env()
    qid = await seed_query(postgres, question=f"Synthetic question {MARKER}")
    stub = StubModelClient()
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    r = await row(postgres, qid)
    assert r["attempts"] == 1 and r["progress"] == pytest.approx(1.0)
    assert r["completed_at"] is not None and r["error"] is None
    assert await count(postgres, "decisions", qid) == 1
    assert await count(postgres, "hga", qid) == 1
    facts = await outbox(postgres, qid)
    assert len(facts) == 1
    action, hid, payload = facts[0]
    assert (action, hid) == ("query.completed", HOSPITAL_A)
    assert set(payload) == {
        "query_id",
        "decision",
        "trust_band",
        "chunk_ids",
        "model_versions",
        "attempts",
        "egress",
        "turn_kind",
        "turn_no",
    }
    assert (payload["turn_kind"], payload["turn_no"]) == ("question", 0)
    assert payload["egress"] == "none"  # no cloud_outcome on the local route
    assert payload["query_id"] == qid and payload["decision"] == "PASS"
    assert payload["attempts"] == 1
    # Retrieval saw shared guidelines only, and the cited id is one of them.
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "SELECT chunk_id FROM kb_chunks WHERE hospital_id IS NULL AND chunk_type = 'guideline'"
        )
        shared = {r[0] for r in await cur.fetchall()}
    (seen,) = stub.seen_chunk_ids
    assert "KB#0001" in seen and set(seen) <= shared
    assert not {"KB#A-PAT", "KB#A-REF", "KB#B-GUIDE"} & set(seen)
    assert len(payload["chunk_ids"]) == 1 and set(payload["chunk_ids"]) <= shared
    assert payload["model_versions"] == {"stub": "1", "cca_route": "local"}
    assert await env.settled()
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "SELECT hga_decision, verified, degraded, trust_band, model_versions, "
            "hospital_id::text FROM clinical_decisions WHERE query_id = %s",
            (qid,),
        )
        assert await cur.fetchone() == (
            "PASS",
            True,
            False,
            "high",
            {"stub": "1", "cca_route": "local"},
            HOSPITAL_A,
        )
    # The question went to the models masked (the stub's mask replaces it).
    assert stub.seen_questions == [StubModelClient.MASKED]
    # No question text, patient data or answer in any log line (spec §10.3).
    assert MARKER not in caplog.text
    assert StubModelClient.ANSWER not in caplog.text


async def test_masked_question_picks_reference_library_candidates(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """Migration 00040: the job reads a reference library's rows matching
    the masked question (never the raw one), as shared guidelines."""
    raw_word = "zyxquorbital"
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "INSERT INTO reference_libraries (name, version, sha256, licence, attribution, "
            "embedder, chunk_count, active) VALUES ('synthetic-run-query', '1.0.0', "
            "repeat('cd', 32), 'CC0-1.0 (synthetic)', 'Synthetic.', 'synthetic', 2, true) "
            "RETURNING id"
        )
        found = await cur.fetchone()
        assert found is not None
        lib = found[0]
        await conn.execute(
            "INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type, library_id) "
            "VALUES ('KB#1800001', NULL, 'Synthetic masked reference row.', 'guideline', %s), "
            "('KB#1800002', NULL, %s, 'guideline', %s)",
            (lib, f"{raw_word.capitalize()} orbit.", lib),
        )
    try:
        env = await make_env()
        qid = await seed_query(postgres, question=f"Synthetic {raw_word} question {MARKER}")
        stub = StubModelClient()
        await env.start(stub)
        await env.publish(qid)
        assert await until(lambda: status_is(postgres, qid, "completed"))
        (seen,) = stub.seen_chunk_ids
        assert "KB#1800001" in seen  # matches the masked question
        assert "KB#1800002" not in seen  # matches only the raw one
    finally:
        async with await su(postgres) as conn:
            await conn.execute("DELETE FROM kb_chunks WHERE library_id = %s", (lib,))
            await conn.execute("DELETE FROM reference_libraries WHERE id = %s", (lib,))


class CitingStub(StubModelClient):
    """The stub, citing the reference library's row it was given."""

    def generate(self, question: str, *args: Any, **kwargs: Any) -> Any:
        g = super().generate(question, *args, **kwargs)
        library = tuple(c for c in g.retrieved_chunk_ids if c.startswith("KB#17"))
        return replace(g, cited_chunk_ids=library[:1] + ("KB#0001",))


async def test_decision_keeps_cited_sources(make_env: MakeEnv, postgres: Postgres) -> None:
    """Reference library PR 3 (00041): the decision stores the title, link
    and source credit of each cited reference library row; a cited seeded
    guideline (no title) gives none."""
    meta = {
        "kind": "drug_label",
        "title": "synthetamol (Boxed warning)",
        "url": "https://dailymed.nlm.nih.gov/dailymed/lookup.cfm?setid=synthetic",
        "source": "openFDA",
        "attribution": "Data provided by the U.S. Food and Drug Administration (open.fda.gov).",
    }
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "INSERT INTO reference_libraries (name, version, sha256, licence, attribution, "
            "embedder, chunk_count, active) VALUES ('synthetic-cited', '1.0.0', "
            "repeat('ef', 32), 'CC0-1.0 (synthetic)', 'Synthetic.', 'synthetic', 1, true) "
            "RETURNING id"
        )
        found = await cur.fetchone()
        assert found is not None
        lib = found[0]
        await conn.execute(
            "INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type, metadata_json, "
            "library_id) VALUES ('KB#1700001', NULL, 'Synthetic masked boxed warning.', "
            "'guideline', %s, %s)",
            (json.dumps(meta), lib),
        )
    try:
        env = await make_env()
        qid = await seed_query(postgres)
        await env.start(CitingStub())
        await env.publish(qid)
        assert await until(lambda: status_is(postgres, qid, "completed"))
        async with await su(postgres) as conn:
            cur = await conn.execute(
                "SELECT citations_json, cited_sources_json FROM clinical_decisions "
                "WHERE query_id = %s",
                (qid,),
            )
            stored = await cur.fetchone()
        assert stored is not None
        assert stored[0] == ["KB#1700001", "KB#0001"]
        assert stored[1] == [
            {
                "chunk_id": "KB#1700001",
                "title": meta["title"],
                "url": meta["url"],
                "source": "openFDA",
                "attribution": meta["attribution"],
            }
        ]
    finally:
        async with await su(postgres) as conn:
            await conn.execute("DELETE FROM kb_chunks WHERE library_id = %s", (lib,))
            await conn.execute("DELETE FROM reference_libraries WHERE id = %s", (lib,))


async def test_run_query_writes_masked_copy_and_timings(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """Plan 4 spec §4.4, §6.3: the completion stores what a reviewer may
    read (the question and patient data as masked before generation, never
    the raw text) and the step timings, under closed keys."""
    env = await make_env()
    qid = await seed_query(postgres, question=f"Synthetic question {MARKER}")
    stub = StubModelClient()
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "SELECT masked_question, masked_patient_json, timings_ms FROM clinical_decisions "
            "WHERE query_id = %s",
            (qid,),
        )
        r = await cur.fetchone()
    assert r is not None
    masked_q, masked_p, timings = r
    assert masked_q == StubModelClient.MASKED
    assert MARKER not in masked_q and MARKER not in json.dumps(masked_p)
    # The patient data's shape, every string masked.
    assert masked_p == {"note": StubModelClient.MASKED, "marker": StubModelClient.MASKED}
    assert set(timings) == {"privacy", "guidelines", "answer", "evidence"}
    assert all(isinstance(v, int) and v >= 0 for v in timings.values())


@pytest.mark.parametrize("kind", KINDS)
async def test_redelivery_after_completion_acks_without_second_decision(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """A4: the same message again after completion is acked; still one
    decision and one outbox fact."""
    env = await make_env()
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    models, stub = models_for(kind)
    await env.start(models)
    subject, headers, body = await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await env.settled()
    await env.send(subject, headers, body, msg_id=None)  # past the dedupe: a new delivery
    assert await env.settled()
    await asyncio.sleep(0.3)
    assert stub.calls["generate"] == 1
    assert await count(postgres, "decisions", qid) == 1
    assert await count(postgres, "outbox", qid, "query.completed") == 1
    assert (await row(postgres, qid))["attempts"] == 1


@pytest.mark.parametrize("kind", KINDS)
async def test_killed_worker_job_redelivered_to_other_copy(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """Two copies on the one durable consumer. The first is killed mid-job
    with no ack; after ack_wait JetStream redelivers to the other, which
    finds the dead copy's lease still live, Naks until it ends (F1), then
    claims and completes. Nothing is lost: one decision."""
    env = await make_env(ack_wait=2)
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    gate = env.gate()
    dying_models, dying = models_for(kind, block={"generate": gate})
    settings = JobSettings(lease_s=4, tick=0.05, nak_delays=FAST_NAKS)
    w1, _ = await env.start(dying_models, settings=settings)
    await env.publish(qid)
    assert await until(started(dying, "generate"))
    assert (await row(postgres, qid))["attempts"] == 1
    await w1.abort()  # killed: no ack, no Nak, no further write
    survivor_models, survivor = models_for(kind)
    await env.start(survivor_models, settings=settings)
    assert await until(lambda: status_is(postgres, qid, "completed"), timeout=30)
    r = await row(postgres, qid)
    assert r["attempts"] == 2
    assert survivor.calls["generate"] == 1
    assert await count(postgres, "decisions", qid) == 1
    assert await count(postgres, "outbox", qid, "query.completed") == 1
    assert await env.settled()
    gate.set()  # the dead copy's thread ends: it must write nothing
    await asyncio.sleep(0.5)
    assert await count(postgres, "decisions", qid) == 1


@pytest.mark.parametrize("kind", KINDS)
async def test_two_workers_race_one_decision(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """Two workers hold the same message at once (the first one's lease
    expired, so the redelivery re-claims). Both finish their models; only
    the claim holder writes. Exactly one decision and one fact."""
    env = await make_env(ack_wait=2)
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    gate_a, gate_b = env.gate(), env.gate()
    a_models, a = models_for(kind, block={"verify": gate_a})
    b_models, b = models_for(kind, block={"verify": gate_b})
    settings = JobSettings(tick=0.05, nak_delays=FAST_NAKS)
    # One slot: A can't take its own redelivery while it holds the job.
    await env.start(a_models, settings=settings, max_concurrency=1)
    await env.publish(qid)
    assert await until(started(a, "verify"))
    async with await su(postgres) as conn:  # A's lease runs out
        await conn.execute(
            "UPDATE clinical_queries SET lease_until = now() - interval '1 s' WHERE id = %s",
            (qid,),
        )
    await env.start(b_models, settings=settings)
    assert await until(started(b, "verify"), timeout=20)
    assert (await row(postgres, qid))["attempts"] == 2
    gate_a.set()
    gate_b.set()  # both race to complete
    assert await until(lambda: status_is(postgres, qid, "completed"))
    await asyncio.sleep(1.0)
    assert await count(postgres, "decisions", qid) == 1
    assert await count(postgres, "outbox", qid, "query.completed") == 1
    assert (await outbox(postgres, qid))[0][2]["attempts"] == 2
    assert await env.settled()


async def test_deactivated_hospital_is_never_claimed(make_env: MakeEnv, postgres: Postgres) -> None:
    """Final review I-3: a question whose row committed after its hospital's
    deactivation trigger ran (00009 couldn't see the row, so couldn't cancel
    it) is never claimed. The row stays queued (core's dead-letter consumer
    or deadline sweep ends it), no model runs, nothing is written; the last
    delivery dead-letters it."""
    env = await make_env(max_deliver=1)
    async with await su(postgres) as conn:
        await conn.execute(
            "INSERT INTO hospitals (id, name, short_code, status, time_zone) "
            "VALUES (%s, 'Synthetic Hospital T11C', 'T11C', 'deactivated', 'UTC') "
            "ON CONFLICT (id) DO NOTHING",
            (HOSPITAL_C,),
        )
    qid = await seed_query(postgres, hid=HOSPITAL_C)
    stub = StubModelClient()
    await env.start(stub, settings=LAST)
    await env.publish(qid, hid=HOSPITAL_C)
    dead = await env.dead_letters(1)
    assert len(dead) == 1 and dead[0][1].job_id == qid
    r = await row(postgres, qid)
    assert (r["status"], r["attempts"], r["started_at"]) == ("queued", 0, None)
    assert stub.calls == {}
    assert await count(postgres, "decisions", qid) == 0
    assert await count(postgres, "outbox", qid) == 0
    assert await env.settled()


async def test_foreign_query_id_is_not_found_and_reads_nothing(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """A9 (F27): a job for hospital A naming B's query: no claim, nothing
    written to B's row, Term and one dead letter not_found. Postgres logs
    only the claim and the status read for that id, as mhai_worker with
    hospital A."""
    env = await make_env()
    qb = await seed_query(postgres, hid=HOSPITAL_B)
    before = await row(postgres, qb)
    stub = StubModelClient()
    async with await su(postgres) as conn:
        await conn.execute("ALTER SYSTEM SET log_statement = 'all'")
        await conn.execute("ALTER SYSTEM SET log_line_prefix = 'pid=%p '")
        await conn.execute("SELECT pg_reload_conf()")
    await asyncio.sleep(0.5)
    mark = len(_pg_log(postgres))
    try:
        await env.start(stub)
        await env.publish(qb, hid=HOSPITAL_A)
        dead = await env.dead_letters(1)
        await asyncio.sleep(0.3)
    finally:
        async with await su(postgres) as conn:
            await conn.execute("ALTER SYSTEM RESET log_statement")
            await conn.execute("ALTER SYSTEM RESET log_line_prefix")
            await conn.execute("SELECT pg_reload_conf()")
    assert len(dead) == 1
    subject, d = dead[0]
    assert subject == f"dead.v1.{HOSPITAL_A}.run_query"
    assert (d.job_id, d.type, d.code, d.subject_hospital) == (
        qb,
        "run_query",
        "not_found",
        HOSPITAL_A,
    )
    assert d.attempts == 1
    assert await row(postgres, qb) == before  # status, attempts, started_at unchanged
    assert await count(postgres, "outbox", qb) == 0
    assert stub.calls == {}
    assert await env.settled()

    entries = _statements(_pg_log(postgres)[mark:])
    touching = [e for e in entries if qb in e.params]
    assert touching, "the claim was never logged"
    for e in touching:
        assert e.sql.startswith(
            ("UPDATE clinical_queries SET status = 'running'", "SELECT status")
        ), e.sql
        assert e.hospital == HOSPITAL_A and e.role_set, e
    assert any(e.sql.startswith("UPDATE") for e in touching)
    assert not any(qb in e.sql for e in entries)  # parameters only, never in the SQL


@pytest.mark.parametrize("kind", KINDS)
async def test_completion_commit_writes_outbox_atomically(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """A13 (worker side): the worker dies right after the commit, before
    the ack. The outbox fact is there; the redelivery acks without a
    second decision."""
    env = await make_env(ack_wait=2)
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    crashed: list[int] = []

    def crash() -> None:
        if not crashed:
            crashed.append(1)
            raise RuntimeError("synthetic crash between commit and ack")

    models, stub = models_for(kind)
    await env.start(models, after_commit=crash)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await count(postgres, "outbox", qid, "query.completed") == 1
    assert crashed == [1]
    assert await env.settled(timeout=15)  # the redelivery is acked
    ci = await env.consumer()
    assert ci.num_redelivered >= 1 or ci.delivered.consumer_seq >= 2
    assert stub.calls["generate"] == 1
    assert await count(postgres, "decisions", qid) == 1
    assert await count(postgres, "outbox", qid) == 1


@pytest.mark.parametrize("kind", KINDS)
async def test_poison_job_dead_letters_after_five_deliveries(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """A20: a model that is always unavailable: five deliveries (the Nak
    delays shortened), then Term, one dead letter, failed, query.failed."""
    env = await make_env()
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    models, stub = models_for(kind, fail={"generate": "unavailable"})
    await env.start(models)
    await env.publish(qid)
    dead = await env.dead_letters(1, timeout=20)
    assert len(dead) == 1
    _, d = dead[0]
    assert (d.job_id, d.code, d.attempts) == (qid, "unavailable", 5)
    assert stub.calls["generate"] == 5
    r = await row(postgres, qid)
    assert (r["status"], r["error"], r["attempts"]) == ("failed", "unavailable", 5)
    facts = await outbox(postgres, qid)
    assert [(a, p) for a, _, p in facts] == [
        ("query.failed", {"query_id": qid, "error": "unavailable", "attempts": 5})
    ]
    assert await count(postgres, "decisions", qid) == 0
    assert await env.settled()
    await asyncio.sleep(0.5)
    assert stub.calls["generate"] == 5
    assert len(await env.dead_letters(1, timeout=1)) == 0


@pytest.mark.parametrize("kind", KINDS)
async def test_retried_question_after_five_attempts_completes(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """Plan 4 Task 12: attempts never goes down, so the cap is per platform
    retry (retry_count, 00016), as approve_correction's. A question failed
    after five attempts, re-queued as the platform's retry does (queued,
    retry_count + 1, a new deadline), is claimed (attempts 6, within its
    second budget) and completes, instead of failing at once on the old
    lifetime cap."""
    env = await make_env()
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    models, stub = models_for(kind, fail={"generate": "unavailable"})
    await env.start(models)
    await env.publish(qid)
    dead = await env.dead_letters(1, timeout=20)
    assert [(d.code, d.attempts) for _, d in dead] == [("unavailable", 5)]
    assert await env.settled()
    stub._fail.clear()
    async with await su(postgres) as conn:
        await conn.execute(
            "UPDATE clinical_queries SET status = 'queued', retry_count = retry_count + 1, "
            "error = NULL, completed_at = NULL, deadline_at = now() + interval '10 minutes' "
            "WHERE id = %s",
            (qid,),
        )
    await env.publish(qid, msg_id=f"{qid}.p1")
    assert await until(lambda: status_is(postgres, qid, "completed", "failed"))
    r = await row(postgres, qid)
    assert (r["status"], r["attempts"], r["error"]) == ("completed", 6, None)
    assert await count(postgres, "decisions", qid) == 1
    assert [a for a, _, _ in await outbox(postgres, qid)] == ["query.failed", "query.completed"]
    assert await env.settled()


@pytest.mark.parametrize("kind", KINDS)
async def test_cancelled_between_stages_stops(
    kind: str, make_env: MakeEnv, postgres: Postgres
) -> None:
    """A21 (worker side): cancelled while generation runs: no decision, no
    query.completed, the message acked."""
    env = await make_env()
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    gate = env.gate()
    models, stub = models_for(kind, block={"generate": gate})
    await env.start(models)
    await env.publish(qid)
    assert await until(started(stub, "generate"))
    async with await su(postgres) as conn:
        await conn.execute(
            "UPDATE clinical_queries SET status = 'cancelled', cancel_reason = 'user' WHERE id = %s",
            (qid,),
        )
    gate.set()
    assert await env.settled()
    await asyncio.sleep(0.3)
    assert stub.calls["verify"] == 0
    assert (await row(postgres, qid))["status"] == "cancelled"
    assert await count(postgres, "decisions", qid) == 0
    assert await count(postgres, "outbox", qid) == 0


async def progress_of(pg: Postgres, qid: str) -> tuple[Any, ...]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT progress_step, progress_done, progress_total FROM clinical_queries "
            "WHERE id = %s",
            (qid,),
        )
        r = await cur.fetchone()
        assert r is not None
        return tuple(r)


class ReportingStub(StubModelClient):
    """The stub, with verify reporting claim counts as the HGA's loop does,
    then waiting on a gate so the test can read the row mid-check."""

    def __init__(self, gate: threading.Event, **kw: Any) -> None:
        super().__init__(**kw)
        self.gate = gate

    def verify(self, generation: Generation) -> Verification:
        live.report(live.CHECKING_CLAIMS, 4, 9)
        self.gate.wait(30)
        return super().verify(generation)


async def test_live_progress_steps_and_counts(make_env: MakeEnv, postgres: Postgres) -> None:
    """Migration 00068: while the job runs, the row carries its step and,
    while claims are checked, done of total (never text); the completion
    clears them."""
    env = await make_env()
    qid = await seed_query(postgres)
    gen_gate, verify_gate = env.gate(), env.gate()
    stub = ReportingStub(verify_gate, block={"generate": gen_gate})
    await env.start(stub)
    await env.publish(qid)
    assert await until(started(stub, "generate"))

    async def step_is(want: tuple[Any, ...]) -> bool:
        return await progress_of(postgres, qid) == want

    assert await until(lambda: step_is(("writing", None, None)))
    gen_gate.set()
    assert await until(lambda: step_is(("checking_claims", 4, 9)))
    verify_gate.set()
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await progress_of(postgres, qid) == (None, None, None)
    assert await env.settled()


class CountingDatabase:
    """A Database stand-in that counts every use (a refused job must make none)."""

    def __init__(self, inner: Database) -> None:
        self.inner = inner
        self.uses = 0
        self.ready_checks = 0

    def with_hospital(self, v: Any) -> Any:
        self.uses += 1
        return self.inner.with_hospital(v)

    async def ready(self) -> bool:
        self.ready_checks += 1  # answered here, so the pool stays untouched
        return True


async def test_refused_job_touches_no_database(
    make_env: MakeEnv, postgres: Postgres, database: Database
) -> None:
    """Departure 5: a tampered token is Termed with one dead letter carrying
    the reason, and no connection is checked out."""
    env = await make_env()
    qid = await seed_query(postgres)
    counting = CountingDatabase(database)
    stub = StubModelClient()
    await env.start(stub, database=counting)  # type: ignore[arg-type]
    stats_before = database._pool.get_stats().get("requests_num", 0)
    subject, headers, body = env.job(qid)
    tok = headers[envelope.TOKEN]
    head, payload, sig = tok.split(".")
    # A middle character: the last one carries only partial bits, and changing
    # it can make the segment non-canonical ("malformed", not "signature").
    mid = len(sig) // 2
    bad = sig[:mid] + ("A" if sig[mid] != "A" else "B") + sig[mid + 1 :]
    headers[envelope.TOKEN] = ".".join((head, payload, bad))
    await env.send(subject, headers, body, msg_id=qid)
    dead = await env.dead_letters(1)
    assert len(dead) == 1
    dsubject, d = dead[0]
    assert dsubject == f"dead.v1.{HOSPITAL_A}.run_query"
    assert (d.code, d.reason, d.type, d.subject_hospital) == (
        "unauthorized",
        "signature",
        "run_query",
        HOSPITAL_A,
    )
    assert d.job_id == qid and d.attempts == 1
    assert await env.settled()
    assert counting.uses == 0 and counting.ready_checks >= 1
    # requests_num counts every pool checkout.
    assert database._pool.get_stats().get("requests_num", 0) == stats_before
    assert stub.calls == {}
    assert (await row(postgres, qid))["status"] == "queued"


@pytest.mark.parametrize("kind", KINDS)
async def test_deadline_marks_failed(
    kind: str, make_env: MakeEnv, postgres: Postgres, caplog: pytest.LogCaptureFixture
) -> None:
    """F6, both ways. A job token that expired in the queue: Term and a
    dead letter deadline_exceeded with no alert and no database (core marks
    the row). A deadline that passes mid-run: failed / deadline_exceeded,
    query.failed, Term, and the model thread keeps the slot until it ends."""
    caplog.set_level(logging.INFO)
    env = await make_env()
    # 1. Expired in the queue.
    q1 = await seed_query(postgres, provider=PROVIDER[kind])
    models1, stub1 = models_for(kind)
    w, _ = await env.start(models1, max_concurrency=1)
    now = int(time.time())
    await env.publish(q1, ttl=60, iat=now - 120)
    dead = await env.dead_letters(1)
    assert len(dead) == 1
    _, d = dead[0]
    assert (d.job_id, d.code, d.reason) == (q1, "deadline_exceeded", "expired")
    assert stub1.calls == {}
    assert (await row(postgres, q1))["status"] == "queued"
    assert not [
        r for r in caplog.records if r.levelno >= logging.WARNING and "expired" in r.getMessage()
    ]
    assert await env.settled()
    await w.abort()

    # 2. Past exp mid-run.
    q2 = await seed_query(postgres, provider=PROVIDER[kind])
    gate = env.gate()
    models2, stub2 = models_for(kind, block={"generate": gate})
    w2, _ = await env.start(models2, max_concurrency=1)
    await env.publish(q2, ttl=3)
    assert await until(started(stub2, "generate"))
    assert await until(lambda: status_is(postgres, q2, "failed"), timeout=10)
    r = await row(postgres, q2)
    assert r["error"] == "deadline_exceeded"
    facts = await outbox(postgres, q2)
    assert [(a, p["error"]) for a, _, p in facts] == [("query.failed", "deadline_exceeded")]
    assert await env.settled()
    assert await count(postgres, "decisions", q2) == 0
    # The abandoned thread still holds the only slot (T9 minor): the next
    # job waits in the queue ...
    q3 = await seed_query(postgres, provider=PROVIDER[kind])
    await env.publish(q3)
    await asyncio.sleep(1.5)
    assert (await row(postgres, q3))["status"] == "queued"
    assert stub2.calls["generate"] == 1  # q2's alone: q3 never started
    gate.set()
    # ... until the thread really ends. The abandoned result is never written.
    assert await until(lambda: status_is(postgres, q3, "completed"))
    assert await count(postgres, "decisions", q2) == 0
    assert (await row(postgres, q2))["status"] == "failed"
    assert stub2.calls["verify"] == 1  # q3's only


class FakeClock:
    def __init__(self) -> None:
        self.t = 1000.0

    def __call__(self) -> float:
        return self.t


@pytest.mark.parametrize("kind", KINDS)
async def test_wip_sent_on_long_stage(
    kind: str, make_env: MakeEnv, postgres: Postgres, monkeypatch: pytest.MonkeyPatch
) -> None:
    """A 25 s stage (on a test clock) sends +WIP, so JetStream doesn't
    redeliver a job that is still running, and then renews the lease. The
    renewal is its own transaction after the +WIP goes out (a +WIP JetStream
    didn't hear must not renew it), so the test waits for the row to change:
    read as soon as the +WIP is seen, it can still hold the claim's lease."""
    env = await make_env()
    qid = await seed_query(postgres, provider=PROVIDER[kind])
    gate = env.gate()
    models, stub = models_for(kind, block={"generate": gate})
    clock = FakeClock()
    w, _ = await env.start(models, wip_clock=clock)
    sent: list[tuple[str, bytes]] = []
    order: list[str] = []  # +WIP and lease renewals, in the order they happen
    nc = w.connection
    real = nc.publish
    real_extend = jobs_repo.extend_lease

    async def rec(subject: str, payload: bytes = b"", reply: str = "", headers: Any = None) -> None:
        sent.append((subject, payload))
        await real(subject, payload, reply=reply, headers=headers)
        if payload == b"+WPI":
            order.append("+WIP")

    async def extend(*args: Any, **kw: Any) -> bool:
        ours = await real_extend(*args, **kw)
        order.append("lease" if ours else "lease lost")
        return ours

    nc.publish = rec  # type: ignore[method-assign]
    monkeypatch.setattr(jobs_repo, "extend_lease", extend)
    await env.publish(qid)
    assert await until(started(stub, "generate"))
    await asyncio.sleep(0.3)
    assert order == []  # no +WIP or renewal before the clock moves
    lease_before = (await row(postgres, qid))["lease_until"]
    clock.t += 25

    async def renewed() -> bool:
        return (await row(postgres, qid))["lease_until"] > lease_before

    assert await until(renewed, timeout=5)  # claimed 0.3 s or more earlier: strictly later
    assert order == ["+WIP", "lease"]  # one heartbeat: +WIP heard first, then the lease
    wips = [s for s, p in sent if p == b"+WPI"]
    assert len(wips) == 1 and wips[0].startswith("$JS.ACK.JOBS.pipeline.")
    gate.set()
    assert await until(lambda: status_is(postgres, qid, "completed"))


async def test_no_database_runs_nothing(make_env: MakeEnv, postgres: Postgres) -> None:
    """T10 note: without a database the worker takes no job (fails closed);
    the message waits in the queue."""
    env = await make_env()
    qid = await seed_query(postgres)
    stub = StubModelClient()
    await env.start(stub, database=None)
    await env.publish(qid)
    await asyncio.sleep(1.5)
    ci = await env.consumer()
    assert ci.num_pending == 1 and ci.num_ack_pending == 0
    assert stub.calls == {}
    assert (await row(postgres, qid))["status"] == "queued"


async def test_permanent_bad_query_id_dead_letters_without_database(
    make_env: MakeEnv, postgres: Postgres, database: Database
) -> None:
    """A verified job whose query_id is not a UUID: invalid_request, Term
    and a dead letter, and no query runs."""
    env = await make_env()
    counting = CountingDatabase(database)
    await env.start(StubModelClient(), database=counting)  # type: ignore[arg-type]
    await env.publish("not-a-uuid", msg_id="bad-id-1")
    dead = await env.dead_letters(1)
    assert len(dead) == 1
    assert (dead[0][1].code, dead[0][1].job_id) == ("invalid_request", "")
    assert counting.uses == 0
    assert await env.settled()


# --- Postgres statement log ------------------------------------------------------------


def _pg_log(pg: Postgres) -> list[str]:
    out, err = pg.container.get_logs()
    return (bytes(out) + bytes(err)).decode(errors="replace").splitlines()


@dataclass
class Stmt:
    pid: str
    sql: str
    params: str = ""
    hospital: str = ""
    role_set: bool = False


_LINE = re.compile(r"pid=(\d+) (?:\S+ )?(LOG|DETAIL):\s+(.*)$")


def _statements(lines: list[str]) -> list[Stmt]:
    """Each logged statement with its parameters, and the hospital and role
    its transaction set before it (per backend pid)."""
    out: list[Stmt] = []
    last: dict[str, Stmt] = {}
    hospital: dict[str, str] = {}
    role: dict[str, bool] = {}
    for line in lines:
        m = _LINE.search(line)
        if m is None:
            continue
        pid, kind, text = m.groups()
        if kind == "LOG":
            sm = re.match(r"(?:statement|execute [^:]*): (.*)$", text)
            if sm is None:
                continue
            sql = sm.group(1).strip()
            if sql.upper().startswith("BEGIN"):
                hospital[pid], role[pid] = "", False
            if "SET LOCAL ROLE mhai_worker" in sql:
                role[pid] = True
            s = Stmt(pid, sql, hospital=hospital.get(pid, ""), role_set=role.get(pid, False))
            out.append(s)
            last[pid] = s
        elif kind == "DETAIL" and pid in last:
            s = last[pid]
            s.params = text
            if "set_config('mhai.hospital_id'" in s.sql:
                hm = re.search(r"\$1 = '([0-9a-f-]{36})'", text)
                hospital[pid] = hm.group(1) if hm else ""
                s.hospital = hospital[pid]
    return out


# --- fix round 1: the last delivery is never Nak'd; heartbeats -----------------------


def spy_publishes(w: Worker, fail: bytes | None = None) -> list[tuple[str, bytes]]:
    """Every (subject, payload) the worker publishes; payloads starting with
    fail raise instead of going out (a lost +WIP, say)."""
    sent: list[tuple[str, bytes]] = []
    nc = w.connection
    real = nc.publish

    async def rec(subject: str, payload: bytes = b"", reply: str = "", headers: Any = None) -> None:
        sent.append((subject, payload))
        if fail is not None and payload.startswith(fail):
            raise ConnectionError("synthetic publish failure")
        await real(subject, payload, reply=reply, headers=headers)

    nc.publish = rec  # type: ignore[method-assign]
    return sent


def naks(sent: list[tuple[str, bytes]]) -> list[bytes]:
    return [p for _, p in sent if p.startswith(b"-NAK")]


LAST = JobSettings(max_deliver=1, tick=0.05, wip_every=1.0, nak_delays=FAST_NAKS)


async def hold_lease(pg: Postgres, qid: str, seconds: int) -> None:
    """A dead copy's claim: running, attempts 1, a lease still live."""
    async with await su(pg) as conn:
        await conn.execute(
            "UPDATE clinical_queries SET status = 'running', attempts = 1, started_at = now(), "
            "lease_until = now() + make_interval(secs => %s) WHERE id = %s",
            (seconds, qid),
        )


async def test_last_delivery_waits_out_a_live_lease_then_claims(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """On the last delivery a live lease is waited out here (with +WIP),
    never Nak'd: then the claim is retried and the job completes."""
    env = await make_env(max_deliver=1)
    qid = await seed_query(postgres)
    await hold_lease(postgres, qid, 3)
    stub = StubModelClient()
    w, _ = await env.start(stub, settings=LAST)
    sent = spy_publishes(w)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"), timeout=20)
    assert (await row(postgres, qid))["attempts"] == 2
    assert naks(sent) == []
    assert [p for _, p in sent if p == b"+WPI"], "the wait sent no +WIP"
    assert await count(postgres, "decisions", qid) == 1
    assert await env.settled()


async def test_last_delivery_lease_past_exp_dead_letters(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """A live lease that outlasts the token on the last delivery: a dead
    letter unavailable and Term at once, never a Nak; the holder's row is
    left alone."""
    env = await make_env(max_deliver=1)
    qid = await seed_query(postgres)
    await hold_lease(postgres, qid, 120)
    stub = StubModelClient()
    w, _ = await env.start(stub, settings=LAST)
    sent = spy_publishes(w)
    await env.publish(qid, ttl=10)
    dead = await env.dead_letters(1)
    assert [(d.job_id, d.code) for _, d in dead] == [(qid, "unavailable")]
    assert naks(sent) == []
    assert await env.settled()
    r = await row(postgres, qid)
    assert (r["status"], r["attempts"]) == ("running", 1)
    assert stub.calls == {}
    assert await count(postgres, "outbox", qid) == 0


async def test_last_delivery_queued_race_is_claimed(
    make_env: MakeEnv, postgres: Postgres, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The last delivery's claim loses a race on a queued row: it claims
    again at once instead of Nak'ing."""
    env = await make_env(max_deliver=1)
    qid = await seed_query(postgres)
    real = jobs_repo.claim
    calls: list[int] = []

    async def racing(cur: Any, query_id: str, lease_s: float) -> Any:
        calls.append(1)
        if len(calls) == 1:
            return None  # as if another claim had the row for a moment
        return await real(cur, query_id, lease_s)

    monkeypatch.setattr(jobs_repo, "claim", racing)
    stub = StubModelClient()
    w, _ = await env.start(stub, settings=LAST)
    sent = spy_publishes(w)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert len(calls) == 2 and naks(sent) == []
    assert await env.settled()


async def test_last_delivery_database_error_dead_letters(
    make_env: MakeEnv, postgres: Postgres, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The claim is lost and the database can't say whose the row is, on
    the last delivery: a dead letter unavailable and Term, not silence."""
    env = await make_env(max_deliver=1)
    qid = await seed_query(postgres)

    async def not_ours(*_args: Any, **_kw: Any) -> bool:
        return False

    async def down(*_args: Any, **_kw: Any) -> Any:
        raise DatabaseError("synthetic: database unavailable")

    monkeypatch.setattr(jobs_repo, "checkpoint", not_ours)
    monkeypatch.setattr(jobs_repo, "state", down)
    stub = StubModelClient()
    w, _ = await env.start(stub, settings=LAST)
    sent = spy_publishes(w)
    await env.publish(qid)
    dead = await env.dead_letters(1)
    assert [(d.job_id, d.code) for _, d in dead] == [(qid, "unavailable")]
    assert naks(sent) == []
    assert await env.settled()
    assert stub.calls["generate"] == 0
    assert await count(postgres, "decisions", qid) == 0


async def test_failed_heartbeats_stop_the_job(make_env: MakeEnv, postgres: Postgres) -> None:
    """A +WIP that can't be sent doesn't renew the lease (so a redelivery
    can re-claim), and three in a row end the job, writing nothing."""
    env = await make_env()
    qid = await seed_query(postgres)
    gate = env.gate()
    stub = StubModelClient(block={"generate": gate})
    clock = FakeClock()
    w, _ = await env.start(stub, wip_clock=clock)
    sent = spy_publishes(w, fail=b"+WPI")
    await env.publish(qid)
    assert await until(started(stub, "generate"))
    lease = (await row(postgres, qid))["lease_until"]

    def wips() -> int:
        return len([p for _, p in sent if p == b"+WPI"])

    for i in range(3):
        clock.t += 25
        end = time.monotonic() + 5
        while wips() < i + 1 and time.monotonic() < end:
            await asyncio.sleep(0.05)
        assert wips() == i + 1
        await asyncio.sleep(0.2)
        assert (await row(postgres, qid))["lease_until"] == lease  # never renewed
    gate.set()
    await asyncio.sleep(1.0)
    assert stub.calls["verify"] == 0
    r = await row(postgres, qid)
    assert (r["status"], r["attempts"]) == ("running", 1)  # left to a re-claim
    assert await count(postgres, "decisions", qid) == 0
    ci = await env.consumer()
    assert ci.num_ack_pending == 1  # not acked, Nak'd or Termed: redelivered later
    assert naks(sent) == []


# --- the demo's sample answers (boundary.sample) -------------------------------------------


async def test_sample_worker_answers_its_demo_hospital(
    make_env: MakeEnv, postgres: Postgres, caplog: pytest.LogCaptureFixture
) -> None:
    """The sample client runs the whole job: claim, the labelled answer with
    its cited guideline, the decision and the audit fact."""
    from intelligence.boundary.sample import LABEL, SampleModelClient

    caplog.set_level(logging.DEBUG)
    env = await make_env()
    qid = await seed_query(postgres, question=f"Which synthetic shared guideline applies? {MARKER}")
    await env.start(ModelRouter(SampleModelClient(), {}, frozenset({HOSPITAL_A})))
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    async with await su(postgres) as conn:
        cur = await conn.execute(
            "SELECT response_text, citations_json, model_versions FROM clinical_decisions "
            "WHERE query_id = %s",
            (qid,),
        )
        found = await cur.fetchone()
    assert found is not None
    text, citations, versions = found
    # Other tests share the database: other shared rows may match too.
    assert text.startswith(LABEL) and "KB#0001" in citations
    assert versions["sample"] == "1" and versions["cca_route"] == "local"
    assert MARKER not in caplog.text and LABEL not in caplog.text


async def test_sample_worker_refuses_other_hospitals_before_the_claim(
    make_env: MakeEnv, postgres: Postgres, database: Database
) -> None:
    """A job of a hospital the sample worker doesn't list is Termed with a
    forbidden dead letter; nothing is read or written for it."""
    from intelligence.boundary.sample import SampleModelClient

    env = await make_env()
    qid = await seed_query(postgres)
    counting = CountingDatabase(database)
    await env.start(
        ModelRouter(SampleModelClient(), {}, frozenset({HOSPITAL_B})),
        database=counting,  # type: ignore[arg-type]
    )
    await env.publish(qid)
    dead = await env.dead_letters(1)
    assert len(dead) == 1
    _, d = dead[0]
    assert (d.code, d.type, d.subject_hospital, d.job_id) == (
        "forbidden",
        "run_query",
        HOSPITAL_A,
        qid,
    )
    assert await env.settled()
    assert counting.uses == 0
    r = await row(postgres, qid)
    assert r["status"] == "queued" and r["attempts"] == 0
    assert await count(postgres, "decisions", qid) == 0


# --- interactive consultations, the worker's part 1 (design 2026-12-01 §7) -------------

CHILD = {"age": 2, "sex": "male", "symptoms": ["cough"]}
CHILD_DOSE = "Which antibiotic dose for this child's pneumonia?"


class PlainStub(StubModelClient):
    """The stub, masking nothing (every text here is synthetic), so the escalation
    guard's pre-check reads the words."""

    def mask(self, text: str) -> str:
        self._enter("mask")
        return text


async def seed_thread(
    pg: Postgres,
    earlier: list[dict[str, Any]],
    claimed: dict[str, Any],
    *,
    hid: str = HOSPITAL_A,
    interactive: str = "clarify_and_follow_ups",
    rounds: int = 2,
    items: int = 3,
    route: str = "local",
) -> list[str]:
    """A consultation as core would leave it: completed earlier turns (each with its
    decision or clarification) and the claimed turn queued. Written as the superuser
    with the triggers off, so a test can also write a thread core never would (a gap).
    Returns the turn ids, root first."""
    ids = [str(uuid.uuid4()) for _ in range(len(earlier) + 1)]
    async with await su(pg) as conn:
        for h, code in ((HOSPITAL_A, "T11A"), (HOSPITAL_B, "T11B")):
            await conn.execute(
                "INSERT INTO hospitals (id, name, short_code, status, time_zone) "
                "VALUES (%s, %s, %s, 'active', 'UTC') ON CONFLICT (id) DO NOTHING",
                (h, "Synthetic Hospital " + code, code),
            )
        await set_policy(conn, hid, route.removeprefix("cloud:") if route != "local" else None)
        await conn.execute(
            "INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type) "
            "VALUES ('KB#0001', NULL, 'Synthetic shared guideline.', 'guideline') "
            "ON CONFLICT DO NOTHING"
        )
        uid = str(uuid.uuid4())
        await conn.execute(
            "INSERT INTO users (id, hospital_id, email, display_name) VALUES (%s, %s, %s, %s)",
            (uid, hid, f"syn-{uid}@example.test", "Synthetic Clinician"),
        )
        async with conn.transaction():
            await conn.execute("SET LOCAL session_replication_role = replica")
            turns = [*earlier, claimed]
            for n, t in enumerate(turns):
                last = n == len(turns) - 1
                no = t.get("turn_no", n)
                codes = t.get("codes")
                await conn.execute(
                    "INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, "
                    "patient_data_json, request_id, status, created_by, thread_id, turn_no, "
                    "parent_id, turn_kind, interactive, ic_clarify_rounds, ic_clarify_items, "
                    "outcome, model_route, completed_at) VALUES (%s, %s, %s, 'routine', %s, %s, "
                    "%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, "
                    "CASE WHEN %s THEN NULL ELSE now() END)",
                    (
                        ids[n],
                        hid,
                        t.get("question", "[details added]"),
                        json.dumps(t.get("patient", {})),
                        RID,
                        "queued" if last else "completed",
                        uid,
                        ids[0],
                        no,
                        None if no == 0 else ids[n - 1],
                        "question" if no == 0 else t["kind"],
                        interactive,
                        None if interactive == "off" else rounds,
                        None if interactive == "off" else items,
                        None if last else ("needs_info" if codes else "answer"),
                        route,
                        last,
                    ),
                )
                if t.get("decision"):
                    await conn.execute(
                        "INSERT INTO clinical_decisions (id, hospital_id, query_id, response_text, "
                        "hga_decision, guardrail_report_json, citations_json, model_versions) "
                        "VALUES (%s, %s, %s, %s, %s, %s, %s, '{}')",
                        (
                            str(uuid.uuid4()),
                            hid,
                            ids[n],
                            t.get("response", f"Synthetic draft {MARKER}"),
                            t["decision"],
                            json.dumps(t.get("report", {})),
                            json.dumps(t.get("citations", [])),
                        ),
                    )
                if codes:
                    await conn.execute(
                        "INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, "
                        "catalogue_version, source, rule_ids, answered_by) "
                        "VALUES (%s, %s, %s, %s, '1.0.0', 'guard', %s, %s)",
                        (
                            str(uuid.uuid4()),
                            hid,
                            ids[n],
                            codes,
                            t.get("rule_ids", []),
                            None if last or n + 1 >= len(ids) else ids[n + 1],
                        ),
                    )
    return ids


async def turn_row(pg: Postgres, qid: str) -> tuple[Any, ...]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT status, outcome, attempts FROM clinical_queries WHERE id = %s", (qid,)
        )
        r = await cur.fetchone()
    assert r is not None
    return tuple(r)


async def clarifications(pg: Postgres, qid: str) -> list[tuple[Any, ...]]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT codes, catalogue_version, source, rule_ids, hospital_id::text "
            "FROM clinical_clarifications WHERE query_id = %s",
            (qid,),
        )
        return list(await cur.fetchall())


async def decision_of(pg: Postgres, qid: str) -> tuple[Any, ...]:
    async with await su(pg) as conn:
        cur = await conn.execute(
            "SELECT hga_decision, guardrail_report_json, masked_question, response_text "
            "FROM clinical_decisions WHERE query_id = %s",
            (qid,),
        )
        r = await cur.fetchone()
    assert r is not None
    return tuple(r)


async def test_missing_information_ends_the_turn_needs_info(
    make_env: MakeEnv, postgres: Postgres, caplog: pytest.LogCaptureFixture
) -> None:
    """§7.5, §7.10: a question that lacks a child's weight and danger signs, with
    clarification on, ends asking for them: a clarification row, a query.needs_info fact
    (codes and ids only), completed with outcome needs_info, no decision, and no
    retrieval or generation."""
    caplog.set_level(logging.DEBUG)
    env = await make_env()
    qid = await seed_query(
        postgres, question=f"{CHILD_DOSE} {MARKER}", patient=CHILD, interactive="clarify"
    )
    stub = PlainStub()
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await turn_row(postgres, qid) == ("completed", "needs_info", 1)
    ((codes, version, source, rule_ids, hid),) = await clarifications(postgres, qid)
    assert codes == ["weight_kg", "danger_signs_child", "vital_signs"]
    assert (version, source, hid) == ("1.2.0", "guard", HOSPITAL_A)
    assert rule_ids == [
        "paediatric-dose-without-weight",
        "child-under-5-without-danger-signs",
        "child-cough-without-breathing-rate",
    ]
    assert await count(postgres, "decisions", qid) == 0
    assert await count(postgres, "hga", qid) == 0
    ((action, fhid, payload),) = await outbox(postgres, qid)
    assert (action, fhid) == ("query.needs_info", HOSPITAL_A)
    assert payload == {
        "query_id": qid,
        "codes": ["weight_kg", "danger_signs_child", "vital_signs"],
        "source": "guard",
        "rule_ids": [
            "paediatric-dose-without-weight",
            "child-under-5-without-danger-signs",
            "child-cough-without-breathing-rate",
        ],
        "catalogue_version": "1.2.0",
        "attempts": 1,
        "turn_kind": "question",
        "turn_no": 0,
    }
    assert stub.calls["generate"] == 0 and stub.calls["verify"] == 0
    assert await env.settled()
    assert MARKER not in caplog.text


async def test_needs_info_redelivered_is_acked_once(make_env: MakeEnv, postgres: Postgres) -> None:
    env = await make_env()
    qid = await seed_query(postgres, question=CHILD_DOSE, patient=CHILD, interactive="clarify")
    stub = PlainStub()
    await env.start(stub)
    subject, headers, body = await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await env.settled()
    await env.send(subject, headers, body, msg_id=None)  # a new delivery
    assert await env.settled()
    await asyncio.sleep(0.3)
    assert len(await clarifications(postgres, qid)) == 1
    assert await count(postgres, "outbox", qid, "query.needs_info") == 1
    assert (await turn_row(postgres, qid))[2] == 1


async def test_needs_info_by_a_claim_that_lost_the_row_writes_nothing(
    postgres: Postgres, database: Database
) -> None:
    """T6: a claim whose attempts no longer own the row writes no clarification, no
    fact and no status; a second clarification for the row is a unique violation (the
    caller acks: another delivery finished it)."""
    from intelligence.boundary.db import is_unique_violation
    from tests.boundary.test_db import verified_for

    qid = await seed_query(postgres, question=CHILD_DOSE, patient=CHILD, interactive="clarify")
    async with await su(postgres) as conn:
        await conn.execute(
            "UPDATE clinical_queries SET status = 'running', attempts = 2, "
            "lease_until = now() + interval '60 s' WHERE id = %s",
            (qid,),
        )
    n = jobs_repo.NeedsInfo(
        ("weight_kg",), "1.0.0", "guard", ("paediatric-dose-without-weight",), "question", 0
    )
    async with database.with_hospital(verified_for(HOSPITAL_A)) as cur:
        assert await jobs_repo.complete_needs_info(cur, qid, 1, n) is False
    assert await clarifications(postgres, qid) == []
    assert await count(postgres, "outbox", qid) == 0
    assert await turn_row(postgres, qid) == ("running", None, 2)
    # Another delivery's clarification is already there: unique violation, nothing kept.
    async with await su(postgres) as conn:
        await conn.execute(
            "INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, "
            "catalogue_version, source) VALUES (%s, %s, %s, '{weight_kg}', '1.0.0', 'guard')",
            (str(uuid.uuid4()), HOSPITAL_A, qid),
        )
    with pytest.raises(Exception) as e:
        async with database.with_hospital(verified_for(HOSPITAL_A)) as cur:
            await jobs_repo.complete_needs_info(cur, qid, 2, n)
    assert is_unique_violation(e.value)
    assert await count(postgres, "outbox", qid) == 0
    assert await turn_row(postgres, qid) == ("running", None, 2)


async def test_shadow_records_the_codes_and_answers(make_env: MakeEnv, postgres: Postgres) -> None:
    """§3.3: shadow asks nothing; the decision records the codes it would have asked."""
    env = await make_env()
    qid = await seed_query(postgres, question=CHILD_DOSE, patient=CHILD, interactive="shadow")
    off = await seed_query(postgres, question=CHILD_DOSE, patient=CHILD)
    stub = PlainStub()
    await env.start(stub)
    await env.publish(qid)
    await env.publish(off)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await until(lambda: status_is(postgres, off, "completed"))
    assert (await turn_row(postgres, qid))[1] == "answer"
    assert await clarifications(postgres, qid) == []
    _, report, _, _ = await decision_of(postgres, qid)
    assert report["shadow_clarify"] == ["weight_kg", "danger_signs_child", "vital_signs"]
    # Off: nothing new.
    _, report_off, _, _ = await decision_of(postgres, off)
    assert "shadow_clarify" not in report_off


async def test_a_follow_up_reads_its_thread_and_is_asked_flattened(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """§7.1, §7.2, §8: the turn is asked the root question, the follow-up and the details
    added; nothing of an earlier answer. The fact and decision carry the turn."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [
            {
                "question": "Which antibiotic for this adult's pneumonia?",
                "patient": {"age": 40, "sex": "male", "symptoms": []},
                "decision": "PASS",
                "report": {
                    "citation_checks": [{"action": "PASS", "claim_text": f"Claim {MARKER}"}]
                },
                "citations": ["KB#0001"],
            }
        ],
        {"kind": "follow_up", "question": "And if he is allergic to penicillin?"},
    )
    stub = PlainStub()
    await env.start(stub)
    await env.publish(ids[1])
    assert await until(lambda: status_is(postgres, ids[1], "completed"))
    (asked,) = stub.seen_questions
    assert asked == (
        "Which antibiotic for this adult's pneumonia?\n\n"
        "Follow-up: And if he is allergic to penicillin?"
    )
    assert MARKER not in asked
    decision, _, masked, _ = await decision_of(postgres, ids[1])
    assert decision == "PASS" and masked == asked
    ((action, _, payload),) = await outbox(postgres, ids[1])
    assert action == "query.completed"
    assert (payload["turn_kind"], payload["turn_no"]) == ("follow_up", 1)


async def test_an_answered_clarification_continues_with_the_details(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [
            {
                "question": CHILD_DOSE,
                "patient": CHILD,
                "codes": ["weight_kg", "danger_signs_child", "vital_signs"],
                "rule_ids": ["paediatric-dose-without-weight"],
            }
        ],
        {
            "kind": "clarification",
            "patient": {
                "weight_kg": 12,
                "danger_signs": ["none"],
                "respiratory_rate": 30,
                "unavailable": [],
            },
        },
    )
    stub = PlainStub()
    await env.start(stub)
    await env.publish(ids[1])
    assert await until(lambda: status_is(postgres, ids[1], "completed"))
    assert (await turn_row(postgres, ids[1]))[1] == "answer"
    (asked,) = stub.seen_questions
    assert asked == (
        f"{CHILD_DOSE}\n\nDetails added: Weight (kg): 12 kg; General danger signs: None of these; "
        "Vital signs: Respiratory rate 30 /min"
    )


async def test_rounds_used_up_escalate_clarify_limit(make_env: MakeEnv, postgres: Postgres) -> None:
    """§4.5: a third round would be needed (here, the hospital's one round is used)."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [{"question": CHILD_DOSE, "patient": CHILD, "codes": ["weight_kg"]}],
        {"kind": "clarification", "patient": {"weight_kg": 12, "unavailable": []}},
        rounds=1,
    )
    await env.start(PlainStub())
    await env.publish(ids[1])
    assert await until(lambda: status_is(postgres, ids[1], "completed"))
    decision, report, _, _ = await decision_of(postgres, ids[1])
    assert decision == "ESCALATE" and "clarify_limit" in report["guard_reasons"]
    assert await clarifications(postgres, ids[1]) == []
    ((_, _, payload),) = await outbox(postgres, ids[1])
    assert "clarify_limit" in payload["guard_reasons"]


async def test_an_earlier_red_flag_escalates_every_later_turn(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """T18: a red flag at turn 0, then "she is fine now" at turn 1: ESCALATE red_flag,
    though the (stub) checks pass; the draft is kept for the labelled view."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [
            {
                "question": "Pregnant at 30 weeks with heavy bleeding, what to do?",
                "patient": {"age": 28, "sex": "female", "symptoms": []},
                "decision": "ESCALATE",
                "report": {"guard_reasons": ["red_flag"]},
            }
        ],
        {"kind": "follow_up", "question": "She is fine now, no bleeding. Which iron tablets?"},
    )
    await env.start(PlainStub())
    await env.publish(ids[1])
    assert await until(lambda: status_is(postgres, ids[1], "completed"))
    decision, report, _, response = await decision_of(postgres, ids[1])
    assert decision == "ESCALATE" and "red_flag" in report["guard_reasons"]
    assert response == StubModelClient.ANSWER


async def test_a_turn_on_a_cloud_route_sends_nothing(make_env: MakeEnv, postgres: Postgres) -> None:
    """T23: the worker escalates a turn routed to a cloud provider even if core let it
    through: no thread context reaches a cloud prompt, nothing is generated."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [
            {
                "question": "Which antibiotic for this adult's pneumonia?",
                "patient": {"age": 40, "sex": "male", "symptoms": []},
                "decision": "PASS",
            }
        ],
        {"kind": "follow_up", "question": "And if he is allergic?"},
        route="cloud:anthropic",
    )
    f = cloud_fake()
    try:
        await env.start(f.router)
        await env.publish(ids[1])
        assert await until(lambda: status_is(postgres, ids[1], "completed"))
    finally:
        async with await su(postgres) as conn:
            await set_policy(conn, HOSPITAL_A, None)
    assert f.transport.bodies == []
    assert f.controls.calls["generate"] == 0
    decision, report, _, response = await decision_of(postgres, ids[1])
    assert decision == "ESCALATE" and response == ""
    assert report["cloud_outcome"] == "egress_blocked"
    ((_, _, payload),) = await outbox(postgres, ids[1])
    assert payload["cloud_outcome"] == "egress_blocked" and payload["egress"] == "none"


async def test_a_case_over_its_budget_escalates_context_overflow(
    make_env: MakeEnv, postgres: Postgres, monkeypatch: pytest.MonkeyPatch
) -> None:
    """T21 (the case part): the cumulative case is never trimmed; over budget, ESCALATE
    context_overflow with nothing generated."""
    from intelligence.boundary import thread as th

    monkeypatch.setattr(th, "CASE_BUDGET_TOKENS", 5)
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [{"question": CHILD_DOSE, "patient": CHILD, "codes": ["weight_kg"]}],
        {"kind": "clarification", "patient": {"weight_kg": 12, "unavailable": []}},
    )
    stub = PlainStub()
    await env.start(stub)
    await env.publish(ids[1])
    assert await until(lambda: status_is(postgres, ids[1], "completed"))
    decision, report, _, response = await decision_of(postgres, ids[1])
    assert decision == "ESCALATE" and report["guard_reasons"] == ["context_overflow"]
    assert response == "" and stub.calls["generate"] == 0


async def test_a_thread_that_cannot_be_read_is_never_answered(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """§12: earlier turns that can't be read (here a gap) fail the turn unavailable:
    the claim is rolled back and nothing is answered without its thread."""
    env = await make_env(max_deliver=1)
    ids = await seed_thread(
        postgres,
        [{"question": CHILD_DOSE, "patient": CHILD, "decision": "PASS"}],
        {"kind": "follow_up", "question": "And then?", "turn_no": 2},
    )
    stub = PlainStub()
    await env.start(stub, settings=LAST)
    await env.publish(ids[1])
    dead = await env.dead_letters(1)
    assert [(d.job_id, d.code) for _, d in dead] == [(ids[1], "unavailable")]
    assert stub.calls == {}
    assert await count(postgres, "decisions", ids[1]) == 0
    assert (await turn_row(postgres, ids[1]))[0] == "queued"


async def test_a_job_naming_a_patient_outside_its_token_reads_nothing(
    make_env: MakeEnv, postgres: Postgres, database: Database
) -> None:
    """T16 (the worker): a job whose body names a patient not in the token's pids, or
    another turn than the token was signed for, is refused by the token checks before
    any database use; the turn's thread is read only by the claimed row's thread_id."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [{"question": CHILD_DOSE, "patient": CHILD, "decision": "PASS"}],
        {"kind": "follow_up", "question": "And then?"},
    )
    other = await seed_thread(
        postgres,
        [{"question": CHILD_DOSE, "patient": CHILD, "decision": "PASS"}],
        {"kind": "follow_up", "question": "Another thread."},
    )
    counting = CountingDatabase(database)
    stub = PlainStub()
    await env.start(stub, database=counting)  # type: ignore[arg-type]
    # 1. A patient the token doesn't name.
    body = pipeline_pb2.RunQueryJob(
        query_id=ids[1], patient_id=str(uuid.uuid4())
    ).SerializeToString(deterministic=True)
    subject = f"jobs.v1.{HOSPITAL_A}.run_query"
    tok = env.signer.mint_job(
        body, hid=HOSPITAL_A, nsub=subject, jti=uuid.uuid4().hex, iat=int(time.time())
    )
    headers = {envelope.TOKEN: tok, envelope.SCHEMA: JOB_SCHEMA, envelope.REQUEST_ID: RID}
    await env.send(subject, headers, body, msg_id="t16-pid")
    # 2. A token signed for one turn, sent with another thread's turn in the body.
    _, headers2, _ = env.job(ids[1])
    body2 = pipeline_pb2.RunQueryJob(query_id=other[1]).SerializeToString(deterministic=True)
    await env.send(subject, headers2, body2, msg_id="t16-turn")
    dead = await env.dead_letters(2)
    assert sorted((d.reason, d.code) for _, d in dead) == [
        ("binding", "unauthorized"),
        ("scope", "invalid_request"),
    ]
    assert await env.settled()
    assert counting.uses == 0 and stub.calls == {}
    for qid in (ids[1], other[1]):
        assert (await turn_row(postgres, qid))[0] == "queued"


async def test_a_red_flag_is_recorded_even_when_the_turn_escalates_for_its_route(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """The guard runs before the cloud-route and overflow escalations: an earlier red flag
    (sticky) and one in this turn's words are recorded as red_flag, so a later turn never
    depends on the rule firing again."""
    env = await make_env()
    ids = await seed_thread(
        postgres,
        [
            {
                "question": "Pregnant at 30 weeks with heavy bleeding, what to do?",
                "patient": {"age": 28, "sex": "female", "symptoms": []},
                "decision": "ESCALATE",
                "report": {"guard_reasons": ["red_flag"]},
            }
        ],
        {"kind": "follow_up", "question": "And now she had a seizure?"},
        route="cloud:anthropic",
    )
    f = cloud_fake()
    try:
        await env.start(f.router)
        await env.publish(ids[1])
        assert await until(lambda: status_is(postgres, ids[1], "completed"))
    finally:
        async with await su(postgres) as conn:
            await set_policy(conn, HOSPITAL_A, None)
    decision, report, _, _ = await decision_of(postgres, ids[1])
    assert decision == "ESCALATE" and report["guard_reasons"] == ["red_flag"]
    assert "red-flag-earlier-turn" in report["guard_rules"]
    assert report["cloud_outcome"] == "egress_blocked" and f.transport.bodies == []


# --- interactive consultations, the worker's part 2: a model asking (§7.7) -------------

ADULT = {"age": 40, "sex": "male", "symptoms": []}
ADULT_Q = "Which antibiotic for this adult's pneumonia?"


async def test_a_clarify_v1_model_asking_for_a_missing_value_ends_needs_info(
    make_env: MakeEnv, postgres: Postgres, caplog: pytest.LogCaptureFixture
) -> None:
    caplog.set_level(logging.DEBUG)
    env = await make_env()
    qid = await seed_query(postgres, question=ADULT_Q, patient=ADULT, interactive="clarify")
    stub = PlainStub(reply="NEED INFO: weight_kg", clarify_v1=True)
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    assert await turn_row(postgres, qid) == ("completed", "needs_info", 1)
    ((codes, _, source, rule_ids, _),) = await clarifications(postgres, qid)
    assert (codes, source, rule_ids) == (["weight_kg"], "model", [])
    assert await count(postgres, "decisions", qid) == 0
    ((action, _, payload),) = await outbox(postgres, qid)
    assert action == "query.needs_info" and payload["source"] == "model"
    # It was offered the catalogue's codes; the reply itself is never logged.
    assert "weight_kg" in stub.seen_clarify_codes[0]
    assert stub.calls["verify"] == 0
    assert "NEED INFO" not in caplog.text


@pytest.mark.parametrize(
    ("reply", "clarify_v1", "patient", "reason"),
    [
        # a model without clarify-v1 (T25)
        ("NEED INFO: weight_kg", False, ADULT, "clarify_malformed"),
        # a request with prose (T24)
        ("NEED INFO: weight_kg. Give amoxicillin [KB#0001].", True, ADULT, "clarify_malformed"),
        # a value the case already has
        ("NEED INFO: weight_kg", True, {**ADULT, "weight_kg": 70}, "clarify_unjustified"),
    ],
)
async def test_a_request_that_cannot_stand_escalates_with_no_draft(
    make_env: MakeEnv,
    postgres: Postgres,
    reply: str,
    clarify_v1: bool,
    patient: dict[str, Any],
    reason: str,
) -> None:
    env = await make_env()
    qid = await seed_query(postgres, question=ADULT_Q, patient=patient, interactive="clarify")
    stub = PlainStub(reply=reply, clarify_v1=clarify_v1)
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    decision, report, _, response = await decision_of(postgres, qid)
    assert decision == "ESCALATE" and report["guard_reasons"] == [reason]
    assert response == ""  # never the model's text
    assert await clarifications(postgres, qid) == []
    assert stub.calls["verify"] == 0


async def test_a_model_request_on_a_red_flag_question_is_never_honoured(
    make_env: MakeEnv, postgres: Postgres
) -> None:
    """D5: a red flag reaches a person, never a form, whoever asks for the details."""
    env = await make_env()
    qid = await seed_query(
        postgres,
        question="Which antibiotic? He had a seizure an hour ago.",
        patient=ADULT,
        interactive="clarify",
    )
    stub = PlainStub(reply="NEED INFO: weight_kg", clarify_v1=True)
    await env.start(stub)
    await env.publish(qid)
    assert await until(lambda: status_is(postgres, qid, "completed"))
    decision, report, _, response = await decision_of(postgres, qid)
    assert decision == "ESCALATE" and report["guard_reasons"] == ["red_flag", "clarify_limit"]
    assert response == "" and await clarifications(postgres, qid) == []
    assert stub.seen_clarify_codes == [()]  # never told it may ask
