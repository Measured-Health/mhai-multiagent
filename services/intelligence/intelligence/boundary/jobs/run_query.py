"""The run_query job (spec §8.2, §9.2-9.4, plan Task 11).

The worker's consumer loop hands RunQuery.handle a job that passed every
check of spec §7.3. In order:

  1. No database, or a query_id that isn't a UUID: no claim. Unavailable
     is Nak'd (or, on the last delivery, Termed with a dead letter); a bad
     id is permanent: Term and a dead letter invalid_request.
  2. Claim, under with_hospital(verified): queued → running, or re-claim a
     running row whose lease ran out; attempts + 1 and a lease. No row:
     RLS shows none (another hospital's id, or none) → not_found, Term and
     a dead letter, nothing written (F27); a terminal row → ack; a running
     row with a live lease → Nak until the lease ends (F1: a copy killed
     mid-job is then re-claimed, never acked away). Over the attempts cap:
     failed, Term, a dead letter.
  3. Stages on worker threads (a bounded executor: the job's slot is held
     until each thread really ends, T9 minor), each bounded by the token's
     exp: masking, retrieval and generation (one call, departure 9),
     verification. While a stage runs and between stages: +WIP every 20 s
     with a fresh lease. After each stage a checkpoint writes progress and
     the stage, only while this claim owns the row; a row that is
     cancelled, failed or done is acked and left alone, one re-claimed by
     another delivery is left to it.
  4. Complete in one transaction (jobs_repo.complete): the decision (unique
     query_id, with the masked question and patient data a reviewer may
     read, and the step timings: Plan 4 spec §4.4, §6.3), the evaluation, the query.completed outbox fact, status
     completed, only while this claim owns the row (the check before
     writing). Then ack. A unique violation: another delivery finished it,
     ack.
  5. A failure: retryable (unavailable, internal) before the last delivery
     → end the lease and Nak with 10 s, 30 s, 2 min, 5 min by delivery.
     Permanent, or the last delivery → failed with the code and a
     query.failed fact, Term and a dead letter.
  6. Past exp mid-run: failed / deadline_exceeded with query.failed, Term.
     The abandoned stage's result is never written.
  7. Live progress for the waiting clinician (utils/progress.py, migration
     00068): a step name before each stage and, while claims are checked,
     done of total, written at most about once a second while the stage
     runs, guarded like the checkpoint. Best effort: a failed write only
     stops this job's progress (an older database without the columns
     included); it never fails, slows or retries the job. Never text.

Interactive consultations (design 2026-12-01 §7; the worker's part 1):
a turn of a consultation is a clinical_queries row like any question.

  * The claim reads, in the same transaction, the earlier turns of the
    claimed row's thread (jobs_repo.read_thread: by the row's thread_id,
    never an id from the message). A thread that can't be read fails the
    turn unavailable (retried as any job): a turn is never answered
    without its thread.
  * The cumulative case (boundary/thread.py): the root's masked patient
    data overlaid by each clarification's values, the clinician's own words
    of every turn (masked per turn), the details added in the catalogue's
    wording. An escalated turn's draft is never context.
  * A turn on a cloud route escalates before anything is sent (§11); a
    case over its budget escalates context_overflow (§7.4).
  * The guard pre-check (§7.5), before retrieval, when the row's position
    is shadow or more: missing information only, rounds left and codes the
    thread hasn't asked: the turn ends needs_info (jobs_repo.
    complete_needs_info), with no retrieval and no generation; shadow
    records the codes it would have asked (guardrail_report_json.
    shadow_clarify); rounds used up escalates clarify_limit. A red flag
    never asks.
  * A model without thread-v1 (all of them so far) is asked the flattened
    question (§8): the root question, "Follow-up: ...", the details added.
    Retrieval ranks by the follow-up, the root question and the details'
    words, with the previous answer's cited chunks among the candidates
    (§7.8). The guard in _verify_with reads the cumulative text and case,
    and an earlier red flag escalates every later turn (sticky).

The patient id for retrieval comes from the claimed row; none exists yet
(departure 7), so retrieval sees shared guidelines only. Logs carry ids,
codes and counts only: never the question, the patient data or the answer.
"""

from __future__ import annotations

import asyncio
import concurrent.futures
import logging
import math
import time
import uuid
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field, replace
from typing import TYPE_CHECKING, Any

from intelligence.boundary import jobs_repo, kb_repo, need_info, telemetry
from intelligence.boundary import thread as th
from intelligence.boundary.cited_sources import cited_sources
from intelligence.boundary.db import is_database_error, is_unique_violation
from intelligence.boundary.jobs import JobContext
from intelligence.boundary.models import (
    DECISIONS,
    Generation,
    ModelClient,
    ModelError,
    ModelRouter,
    Verification,
    _clean_versions,
    _escalated,
    trust_band,
)
from intelligence.boundary.pb import envelope_pb2, pipeline_pb2
from intelligence.boundary.verify import Verified
from intelligence.utils import progress as live

if TYPE_CHECKING:
    from nats.aio.msg import Msg

    from intelligence.boundary.cloud.client import CloudCall
    from intelligence.boundary.db import Database

log = logging.getLogger("intelligence.boundary.run_query")

TYPE = "run_query"
# The routes answered on this host (no cloud call, no token ledger): the local
# models and our own model on the GPU (vocab.ROUTES "local" and "own").
ON_HOST_ROUTES = frozenset({"local", "own"})
RETRYABLE = frozenset({"unavailable", "internal", "overloaded"})
MAX_DEPTH = 16
# The pipeline consumer's MaxDeliver: core's bus.PipelineMaxDeliver.
MAX_DELIVER = 5
# Consecutive failed heartbeats (+WIP or the lease) before the job gives up.
# 3 × 20 s is the consumer's 60 s ack_wait: by then JetStream has had no
# +WIP for a whole ack_wait and will redeliver, and the lease (not renewed
# since the first failure) runs out soon after, so another copy re-claims.
# Fewer would give up on one dropped publish; more would keep model threads
# busy on a job that is already being redone elsewhere.
HEARTBEAT_FAILURES = 3


@dataclass(frozen=True)
class JobSettings:
    """The job's timings (spec §9.2). Tests shorten them; production uses
    the defaults."""

    lease_s: float = 90.0  # the claim's lease, renewed with each +WIP
    wip_every: float = 20.0  # +WIP at least this often while a job runs
    tick: float = 1.0  # how often a running stage looks at the clock
    nak_delays: tuple[float, ...] = (10.0, 30.0, 120.0, 300.0)  # by delivery
    max_deliver: int = MAX_DELIVER  # the pipeline consumer's MaxDeliver
    max_attempts: int = 5  # claims of one row per platform retry, across messages
    progress_every: float = 1.0  # live progress is written at most this often
    progress_timeout: float = 2.0  # a progress write taking longer turns progress off


class _Stop(Exception):
    """Stop the job: ack (the row is terminal), leave the message alone
    (another delivery owns the row), or, with dead set, a dead letter with
    that code and Term (the last delivery, when nothing else may settle it)."""

    def __init__(self, ack: bool, dead: str = "") -> None:
        super().__init__("stop")
        self.ack = ack
        self.dead = dead


class _Deadline(Exception):
    """The token's exp passed."""


class _NotOurs(Exception):
    """The completion found the row no longer ours (rolled back)."""


@dataclass
class _Job:
    v: Verified = field(repr=False)
    msg: Msg = field(repr=False)
    ctx: JobContext = field(repr=False)
    delivered: int
    qid: str = ""
    # The attempts this claim may reach: max_attempts per platform retry
    # (attempts never goes down; each retry is a fresh budget).
    cap: int = 0
    attempts: int = 0
    last_wip: float = 0.0
    committed: bool = False
    abandoned: bool = False
    settled: bool = False
    heartbeat_failures: int = 0
    # Whole milliseconds each stage took, by stage name (Plan 4 §6.3).
    stage_ms: dict[str, int] = field(default_factory=dict)
    # Live progress (step 7): the latest report, the version last written,
    # when, and whether writing it was given up for this job.
    progress: live.Progress = field(default_factory=live.Progress, repr=False)
    progress_written: int = 0
    progress_at: float = -math.inf
    progress_off: bool = False


def _delivered(msg: Msg) -> int:
    try:
        return max(1, int(msg.metadata.num_delivered))
    except Exception:
        return 1


def _reporting_to(progress: live.Progress, fn: Callable[..., Any], *args: Any) -> Any:
    """fn(*args) on its worker thread, its live progress reports going to
    the job's progress (utils/progress.py)."""
    with live.reporting(progress):
        return fn(*args)


def _retrieve(fut: asyncio.Future[Any]) -> None:
    # An abandoned stage may still end in an exception: read it, so asyncio
    # doesn't log it (its text could carry model input).
    if not fut.cancelled():
        fut.exception()


def _mask_tree(mask: Callable[[str], str], value: Any, depth: int = 0) -> Any:
    """Every string in patient data, masked; anything too deep dropped."""
    if depth > MAX_DEPTH:
        return None
    if isinstance(value, str):
        return mask(value)
    if isinstance(value, dict):
        return {str(k): _mask_tree(mask, v, depth + 1) for k, v in value.items()}
    if isinstance(value, list):
        return [_mask_tree(mask, v, depth + 1) for v in value]
    if isinstance(value, int | float | bool) or value is None:
        return value
    return None


def _plain_tree(value: Any) -> Any:
    """A deep copy of masked patient data with every MaskedText as a plain
    str (deviation 8): the reviewer's copy. MaskedText can't be copied, and
    a plain str can never reach an adapter."""
    if isinstance(value, str):
        return str(value)
    if isinstance(value, dict):
        return {str(k): _plain_tree(v) for k, v in value.items()}
    if isinstance(value, list):
        return [_plain_tree(v) for v in value]
    return value


# The cloud generation stage's share of the job (design section 10): at
# most 120 s, and 90 s kept for verification and the write.
CLOUD_STAGE_MAX_S = 120.0
CLOUD_STAGE_RESERVE_S = 90.0


def _ms(seconds: float | None) -> int:
    """Whole, non-negative milliseconds."""
    if seconds is None or not math.isfinite(seconds) or seconds < 0:
        return 0
    return int(seconds * 1000)


def _timings(stage_ms: Mapping[str, int], g: Generation, chunks_ms: int) -> dict[str, int]:
    """The step timings the decision stores, under the health view's keys
    (00011's closed set): masking is privacy; loading the shared guidelines
    plus the model's own retrieval is guidelines; generation is answer;
    verification is evidence. The model's own split is used where it gives
    one, the stage's wall time where it doesn't."""
    retrieval = g.retrieval_ms if g.retrieval_ms is not None else 0.0
    answer = g.generation_ms if g.generation_ms is not None else None
    return {
        "privacy": stage_ms.get("mask_all", 0),
        "guidelines": chunks_ms + _ms(retrieval / 1000),
        "answer": _ms(answer / 1000) if answer is not None else stage_ms.get("generate", 0),
        "evidence": stage_ms.get("verify", 0),
    }


_RED_FLAG = "red_flag"
_CLARIFY_LIMIT = "clarify_limit"
_CONTEXT_OVERFLOW = "context_overflow"


def _forced(v: Verification, reason: str, rule_ids: tuple[str, ...]) -> Verification:
    """v made ESCALATE with reason (a guard reason code) and rule ids added: a
    decision only ever made stricter."""
    reasons = v.guard_reasons if reason in v.guard_reasons else (*v.guard_reasons, reason)
    rules = (*v.guard_rules, *(r for r in rule_ids if r not in v.guard_rules))
    return replace(v, decision="ESCALATE", guard_reasons=reasons, guard_rules=rules)


def _red_flags(verdict: Any, case: th.Case) -> tuple[tuple[str, ...], tuple[str, ...]]:
    """The red flag of a turn escalated before generation (reasons, rule ids): the
    guard's now, or an earlier turn's (sticky); () when there is none."""
    rules: list[str] = []
    if verdict is not None and _RED_FLAG in getattr(verdict, "reasons", ()):
        from intelligence.guardrails import escalation_guard as eg

        red = {r.id for r in eg.default().red_flags}
        rules.extend(r for r in verdict.rule_ids if r in red)
    if case.sticky_red_flag:
        rules.append("red-flag-earlier-turn")
    return ((_RED_FLAG,), tuple(rules)) if rules else ((), ())


def _root_query(question: str, context: Mapping[str, Any]) -> str:
    """A root question's retrieval query (masked question and masked patient data)."""
    from intelligence.knowledge_base.query_terms import retrieval_query

    return retrieval_query(question, context)


def _catalogue() -> Any:
    """The clarification catalogue (loaded and checked at the worker's start-up), or
    None when it can't load."""
    from intelligence.guardrails import clarify

    try:
        return clarify.default()
    except Exception as e:
        log.error("clarify.catalogue_unavailable error=%s", type(e).__name__)
        return None


class RunQuery:
    """The pipeline's run_query handler. One per worker process."""

    def __init__(
        self,
        db: Database | None,
        models: ModelClient | ModelRouter,
        settings: JobSettings | None = None,
        *,
        clock: Callable[[], float] = time.time,
        wip_clock: Callable[[], float] = time.monotonic,
        after_commit: Callable[[], None] | None = None,
        max_concurrency: int = 4,
    ) -> None:
        self._db = db
        # A plain client is the local route only (existing callers and tests).
        self._router = models if isinstance(models, ModelRouter) else ModelRouter(models, {})
        self._s = settings or JobSettings()
        self._clock = clock
        self._wip_clock = wip_clock
        self._after_commit = after_commit  # a test seam: a crash after the commit
        # The worker's job slots bound the work; the executor is sized to
        # match, so a stage never waits for a thread behind abandoned ones
        # the slots already count.
        self._executor = concurrent.futures.ThreadPoolExecutor(
            max_workers=max(1, max_concurrency), thread_name_prefix="run_query"
        )

    def close(self) -> None:
        self._executor.shutdown(wait=False, cancel_futures=True)
        self._router.close()

    async def ready(self) -> bool:
        """Jobs may be taken: there is a database and it answers. Anything
        else (no database, an error) is not ready: fail closed."""
        if self._db is None:
            return False
        try:
            return (await self._db.ready()) is True
        except Exception:
            return False

    # --- the job ------------------------------------------------------------------

    async def handle(self, verified: Verified, msg: Msg, ctx: JobContext) -> None:
        """Run one delivery of a run_query job to exactly one outcome: ack,
        Nak, Term, or (after a crash past the commit) nothing, which the
        redelivery acks. Never raises but for cancellation."""
        job = _Job(v=verified, msg=msg, ctx=ctx, delivered=_delivered(msg))
        try:
            await self._run(job)
        except asyncio.CancelledError:
            raise
        except Exception as e:
            log.error(
                "run_query failed query_id=%s attempts=%d error=%s committed=%s",
                job.qid or "-",
                job.attempts,
                type(e).__name__,
                job.committed,
            )
            if job.committed or job.settled:
                return  # the redelivery finds the row completed and acks
            try:
                await self._failure(job, "unavailable" if is_database_error(e) else "internal")
            except Exception as e2:
                log.error("run_query failure handling failed error=%s", type(e2).__name__)

    async def _run(self, job: _Job) -> None:
        v = job.v
        message = v.message
        if not isinstance(message, pipeline_pb2.RunQueryJob):
            await self._permanent(job, "invalid_request")
            return
        try:
            job.qid = str(uuid.UUID(message.query_id))
            telemetry.annotate(query_id=job.qid)
        except ValueError:
            await self._permanent(job, "invalid_request")
            return
        if not self._router.serves(v.hid):
            # A sample worker (boundary.sample) and a hospital it doesn't list:
            # refused before the claim, so nothing is read or written for it.
            log.warning("run_query refused query_id=%s reason=not_a_sample_hospital", job.qid)
            await self._permanent(job, "forbidden")
            return
        if self._db is None:
            await self._failure(job, "unavailable")  # never claims without a database
            return
        if self._clock() >= v.exp:
            await self._deadline(job)
            return
        claim = await self._claim(job)
        if claim is None:
            return
        try:
            await self._pipeline(job, claim)
        except _Stop as s:
            if s.dead:
                await self._give_up(job, s.dead)  # failed if still ours, dead letter, Term
            elif s.ack:
                await self._settle(job, "ack")
        except _Deadline:
            await self._deadline(job)
        except ModelError as e:
            log.warning(
                "run_query model failed query_id=%s attempts=%d code=%s",
                job.qid,
                job.attempts,
                e.code,
            )
            await self._failure(job, e.code)

    def _last(self, job: _Job) -> bool:
        """This is the consumer's last delivery: a Nak would never come back."""
        return job.delivered >= self._s.max_deliver

    async def _claim_once(self, job: _Job) -> tuple[jobs_repo.Claim | None, jobs_repo.State | None]:
        assert self._db is not None
        async with self._db.with_hospital(job.v) as cur:
            claim = await jobs_repo.claim(cur, job.qid, self._s.lease_s)
            state = None if claim is not None else await jobs_repo.state(cur, job.qid)
            if claim is not None and claim.turn_no > 0:
                # The thread, in the claim's transaction, by the claimed row's
                # thread_id (design §7.1): unreadable rolls the claim back.
                claim = replace(claim, thread=await jobs_repo.read_thread(cur, claim))
        return claim, state

    async def _claim(self, job: _Job) -> jobs_repo.Claim | None:
        try:
            claim, state = await self._claim_once(job)
            if claim is None and state is not None and self._last(job):
                claim, state = await self._last_chance(job, state)
        except Exception as e:
            if not is_database_error(e) and not isinstance(e, th.ThreadUnreadable):
                raise
            log.warning("run_query claim failed query_id=%s error=%s", job.qid, type(e).__name__)
            await self._failure(job, "unavailable")  # Term + dead letter if last
            return None
        if claim is not None:
            job.attempts = claim.attempts
            job.cap = self._s.max_attempts * (claim.retry_count + 1)
            telemetry.annotate(attempt=claim.attempts)
            job.last_wip = self._wip_clock()
            if claim.attempts > job.cap:
                log.warning("run_query over the attempts cap query_id=%s", job.qid)
                await self._give_up(job, "internal")
                return None
            log.info("run_query claimed query_id=%s attempts=%d", job.qid, claim.attempts)
            return claim
        if state is None:
            # Not this hospital's (or no such) query: RLS shows nothing (F27).
            log.warning("run_query not found query_id=%s", job.qid)
            await self._permanent(job, "not_found")
        elif state.status in jobs_repo.TERMINAL:
            await self._settle(job, "ack")  # done, failed or cancelled already
        elif self._last(job):
            # Still held or queued after the last chance: nothing will
            # redeliver it, so tell core now rather than at its deadline sweep.
            log.warning("run_query last delivery unclaimed query_id=%s", job.qid)
            await self._permanent(job, "unavailable")
        elif state.status == "running":
            # Another copy holds a live lease (F1): come back when it ends,
            # so a copy killed mid-job is re-claimed rather than lost.
            await self._settle(job, "nak", state.lease_left + 1.0)
        else:
            await self._settle(job, "nak", 1.0)  # queued: raced a claim
        return None

    async def _last_chance(
        self, job: _Job, state: jobs_repo.State
    ) -> tuple[jobs_repo.Claim | None, jobs_repo.State | None]:
        """The last delivery found the row unclaimable. A Nak would never be
        redelivered, so: queued (a raced claim) → claim again now; running
        with a live lease → wait it out here, with +WIP, if it ends before
        the token's exp, then claim once more. Anything else is the
        caller's (terminal: ack; still unclaimable: dead letter)."""
        if state.status == "running":
            if not await self._wait_out_lease(job, state.lease_left):
                return None, state
        elif state.status != "queued":
            return None, state
        return await self._claim_once(job)

    async def _wait_out_lease(self, job: _Job, lease_left: float) -> bool:
        """Wait lease_left + 1 s, sending +WIP so this delivery stays ours.
        False (without waiting) when the lease outlives the token's exp."""
        loop = asyncio.get_running_loop()
        wait = lease_left + 1.0
        if self._clock() + wait >= job.v.exp:
            return False
        end = loop.time() + wait
        last = self._wip_clock()
        while (left := end - loop.time()) > 0:
            await asyncio.sleep(min(self._s.tick, left))
            now = self._wip_clock()
            if now - last >= self._s.wip_every:
                last = now
                try:
                    await job.msg.in_progress()
                except Exception as e:
                    log.warning(
                        "run_query +WIP failed query_id=%s error=%s", job.qid, type(e).__name__
                    )
        return True

    async def _pipeline(self, job: _Job, claim: jobs_repo.Claim) -> None:
        # The route is core's, from the claimed row (never the message): one
        # client runs every stage of this job.
        client, provider = self._router.client_for(claim.model_route)
        turn = claim.turn_no > 0
        root_patient = claim.thread[0].patient_data if turn else claim.patient_data
        patient = root_patient if isinstance(root_patient, dict) else {}
        await self._step(job, live.PREPARING)
        texts, context = await self._stage(job, self._mask_all, client, claim, patient)
        catalogue = _catalogue()
        if turn and catalogue is None:
            # The catalogue loads at start-up (the worker refuses to start
            # without it); a turn is never answered without it.
            raise ModelError("unavailable")
        case = th.build(
            turn_no=claim.turn_no,
            kind=claim.turn_kind,
            texts=texts,
            root_patient=context,
            turns=claim.thread,
            current_data=claim.patient_data,
            catalogue=catalogue,  # None only for a root, which never reads it
        )
        question = case.prompt_question
        # The reviewer's copy, taken before any model sees the context: a
        # client that mutates it can't change what the decision stores. A
        # turn's is what the model is asked and the cumulative case (§7.2).
        masked_patient = _plain_tree(case.patient)
        on_host = provider in ON_HOST_ROUTES
        # The guard on the cumulative text and case, before anything else may end the
        # turn: a red flag is recorded as red_flag on every turn it touches, whatever
        # else escalates it (sticky red flags never depend on re-firing).
        verdict, rules = self._guard(case) if turn or claim.interactive else (None, None)
        if turn and (not on_host or case.over_budget()):
            first, first_rules = _red_flags(verdict, case)
            if not on_host:
                # Design §11 (T23): no thread context reaches a cloud prompt in v1.
                log.warning("run_query turn on a cloud route query_id=%s", job.qid)
                reasons, outcome = first, "egress_blocked"
            else:
                log.warning("run_query context overflow query_id=%s", job.qid)
                reasons, outcome = (*first, _CONTEXT_OVERFLOW), None
            await self._complete(
                job,
                self._unanswered(
                    job,
                    claim,
                    client,
                    provider,
                    reasons,
                    outcome,
                    str(question),
                    masked_patient,
                    first_rules,
                ),
            )
            return
        pre = self._precheck(claim, case, verdict, rules, cloud=not on_host, catalogue=catalogue)
        if pre.action == th.NEEDS_INFO and catalogue is not None:
            await self._needs_info(job, claim, pre, catalogue.version)
            return
        await self._checkpoint(job, 0.25, "generation")
        await self._step(job, live.FINDING_PASSAGES)
        started = time.monotonic()
        # A root ranks the library by the question, the form's words and their
        # expansions (knowledge_base.query_terms; the generation stage builds the same).
        query = case.retrieval_query if turn else _root_query(str(question), context)
        chunks = await self._chunks(job, query or str(question), case.previous_cited)
        chunks_ms = _ms(time.monotonic() - started)
        await self._step(job, live.WRITING)
        asking = (
            on_host
            and catalogue is not None
            and th.effective_position(claim.interactive, cloud=False) in th.ASKING
            and isinstance(claim.clarify_rounds, int)
            and case.rounds_used < claim.clarify_rounds
            # Never on a red flag (now or earlier), a question MHAI does not answer, or a
            # guard that can't run: those reach a person, never a form (§7.5, D5).
            and not case.sticky_red_flag
            and verdict is not None
            and all(
                r in ("missing_information", "out_of_scope")
                for r in getattr(verdict, "reasons", ("guard_unavailable",))
            )
        )
        # A clarify-v1 model may ask for these (§7.7): the catalogue's codes the thread
        # hasn't asked for or been told are not available. None when asking isn't allowed.
        offer = (
            tuple(
                e.code
                for e in catalogue.entries
                if e.code not in case.asked_codes and e.code not in case.unavailable
            )
            if asking and catalogue is not None
            else ()
        )
        if on_host:
            kwargs: dict[str, Any] = {}
            if turn:
                kwargs.update(retrieval_query=case.retrieval_query, thread=case.thread)
            if offer:
                kwargs["clarify_codes"] = offer

            def generate(*args: Any) -> Generation:
                return client.generate(*args, **kwargs)

            patient_context = case.patient if turn else context
            generation = await self._stage(job, generate, question, patient_context, None, chunks)
        else:
            call = self._cloud_call(job, claim, claim.patient_data)

            def generate(*args: Any) -> Generation:
                return client.generate(*args, call=call)

            generation = await self._stage(job, generate, question, context, None, chunks)
        if generation.available and catalogue is not None:
            # A NEED INFO reply (§7.7): parsed before any check, its one other exit.
            ask = need_info.parse(generation.response, catalogue, clarify_v1=generation.clarify_v1)
            if ask.kind != need_info.NONE:
                out = need_info.decide(
                    ask,
                    catalogue,
                    case,
                    asking=asking,
                    rounds=claim.clarify_rounds,
                    items=claim.clarify_items,
                )
                if out.codes:
                    pre_model = th.PreCheck(th.NEEDS_INFO, out.codes, ())
                    await self._needs_info(job, claim, pre_model, catalogue.version, "model")
                    return
                log.warning(
                    "run_query need_info escalated query_id=%s reason=%s", job.qid, out.reason
                )
                # A red flag (now or earlier) is recorded first, as on every turn it
                # touches.
                first, first_rules = _red_flags(verdict, case)
                await self._complete(
                    job,
                    self._unanswered(
                        job,
                        claim,
                        client,
                        provider,
                        (*first, out.reason),
                        None,
                        str(question),
                        masked_patient,
                        first_rules,
                    ),
                )
                return
        if turn:
            # The guard reads the cumulative text (every turn's own words) and
            # the cumulative case (§7.8): a red flag of turn 0 still fires. The
            # earlier checked claims are what changed_from_earlier compares with.
            generation = replace(
                generation, question=case.guard_text, earlier_claims=case.earlier_claims
            )
        await self._checkpoint(job, 0.6, "hga_verification")
        await self._step(job, live.CHECKING_CLAIMS)
        verification = await self._stage(job, client.verify, generation)
        if case.sticky_red_flag:
            # An earlier turn escalated with a red flag: so does this one,
            # whatever the rules say now (§7.8, T18).
            verification = _forced(verification, _RED_FLAG, ("red-flag-earlier-turn",))
        if pre.action == th.CLARIFY_LIMIT:
            # Details are still missing and the rounds are used up (§4.5).
            verification = _forced(verification, _CLARIFY_LIMIT, ("clarify-limit",))
        await self._checkpoint(job, 0.9, "decision")
        await self._step(job, live.FINISHING)
        decision = self._decision(client, provider, generation, verification)
        report = dict(decision.guardrail_report)
        if pre.shadow_codes:
            # Shadow (§3.3): the codes it would have asked for, codes only.
            report["shadow_clarify"] = list(pre.shadow_codes)
        if generation.thread_turns_dropped is not None:
            # thread-v1 (§7.4): how many earlier turns the block's budget trimmed.
            report["thread_turns_dropped"] = int(generation.thread_turns_dropped)
        elif turn:
            # The flattened question (§7.4, §8): how many earlier follow-ups were dropped.
            report["thread_turns_dropped"] = int(case.earlier_dropped)
        if case.earlier_claims:
            # §7.8: a marker, counts and claim indexes only.
            report["changed_from_earlier"] = {
                "count": len(verification.changed_from_earlier),
                "claim_indexes": list(verification.changed_from_earlier),
            }
        decision = replace(
            decision,
            guardrail_report=report,
            masked_question=str(question),
            masked_patient=masked_patient,
            timings_ms=_timings(job.stage_ms, generation, chunks_ms),
            cited_sources=cited_sources(chunks, generation.cited_chunk_ids),
            turn_kind=claim.turn_kind,
            turn_no=claim.turn_no,
        )
        await self._complete(job, decision)

    def _guard(self, case: th.Case) -> tuple[Any, Any]:
        """(the guard's verdict on the cumulative text and case with no chunks, the rule
        set); (UNAVAILABLE, None) when it can't load (the guard in _verify_with then
        escalates guard_unavailable)."""
        from intelligence.guardrails import escalation_guard as eg

        try:
            rules = eg.default()
        except Exception as e:
            log.error("escalation_guard.unavailable error=%s", type(e).__name__)
            return eg.UNAVAILABLE, None
        return eg.check_question(rules, str(case.guard_text), case.patient, []), rules

    def _precheck(
        self,
        claim: jobs_repo.Claim,
        case: th.Case,
        verdict: Any,
        rules: Any,
        *,
        cloud: bool,
        catalogue: Any,
    ) -> th.PreCheck:
        """The guard pre-check (design §7.5) from the guard's verdict on the cumulative
        text and case."""
        if verdict is None or th.effective_position(claim.interactive, cloud=cloud) == "off":
            return th.PreCheck()
        return th.precheck(
            verdict,
            rules,
            catalogue,
            case,
            position=claim.interactive,
            cloud=cloud,
            rounds=claim.clarify_rounds,
            items=claim.clarify_items,
        )

    def _unanswered(
        self,
        job: _Job,
        claim: jobs_repo.Claim,
        client: ModelClient,
        provider: str,
        reasons: tuple[str, ...],
        cloud_outcome: str | None,
        masked_question: str,
        masked_patient: Any,
        rule_ids: tuple[str, ...] = (),
    ) -> jobs_repo.Decision:
        """An ESCALATE decision with nothing generated and no draft (a turn on a cloud
        route, a case over its budget): fail closed, no score."""
        failed = ("CCA",) if cloud_outcome is not None else ()
        g = Generation(failed_agents=failed, cloud_outcome=cloud_outcome)
        d = self._decision(client, provider, g, _escalated(failed, reasons, rule_ids))
        return replace(
            d,
            masked_question=masked_question,
            masked_patient=masked_patient,
            timings_ms=_timings(job.stage_ms, g, 0),
            turn_kind=claim.turn_kind,
            turn_no=claim.turn_no,
        )

    async def _needs_info(
        self,
        job: _Job,
        claim: jobs_repo.Claim,
        pre: th.PreCheck,
        version: str,
        source: str = "guard",
    ) -> None:
        """End the turn asking for details (design §7.10): codes and rule ids only, only
        while this claim owns the row. A unique violation: another delivery finished it."""
        if job.abandoned:
            return
        if self._clock() >= job.v.exp:
            raise _Deadline
        assert self._db is not None
        n = jobs_repo.NeedsInfo(
            codes=pre.codes,
            catalogue_version=version,
            source=source,
            rule_ids=pre.rule_ids,
            turn_kind=claim.turn_kind,
            turn_no=claim.turn_no,
        )
        try:
            async with self._db.with_hospital(job.v) as cur:
                if not await jobs_repo.complete_needs_info(cur, job.qid, job.attempts, n):
                    raise _NotOurs
        except _NotOurs:
            await self._lost(job)  # cancelled just before the write, or re-claimed
            return
        except Exception as e:
            if not is_unique_violation(e):
                raise
            log.info("run_query already completed query_id=%s", job.qid)
            await self._settle(job, "ack")
            return
        job.committed = True
        log.info(
            "run_query needs_info query_id=%s attempts=%d codes=%s",
            job.qid,
            job.attempts,
            ",".join(n.codes),
        )
        if self._after_commit is not None:
            self._after_commit()
        await self._settle(job, "ack")

    def _cloud_call(self, job: _Job, claim: jobs_repo.Claim, patient: Any) -> CloudCall:
        """The cloud generation's per-job argument: this patient's
        identifiers (from the raw row, on the event loop, held only here),
        the verified hospital's budget, and the stage's deadline. A deadline
        already past makes the client give timeout with nothing sent."""
        from intelligence.boundary.cloud.budget import DbBudget
        from intelligence.boundary.cloud.client import CloudCall
        from intelligence.boundary.cloud.scan import collect_identifiers

        assert self._db is not None
        identifiers = collect_identifiers(claim.question, patient)
        budget = DbBudget(self._db, job.v, asyncio.get_running_loop())
        left = min(CLOUD_STAGE_MAX_S, job.v.exp - self._clock() - CLOUD_STAGE_RESERVE_S)
        return CloudCall(identifiers, budget, time.monotonic() + left)

    def _mask_all(
        self, client: ModelClient, claim: jobs_repo.Claim, patient: Mapping[str, Any]
    ) -> tuple[dict[int, Any], dict[str, Any]]:
        """Everything clinician-written, masked per turn (design §7.2): the root's patient
        data, then the root's question and every follow-up's (this turn's too). For a
        root, the patient data and the question, as before."""
        masked = _mask_tree(client.mask, dict(patient))
        texts: dict[int, Any] = {}
        if claim.turn_no == 0:
            texts[0] = client.mask(claim.question)
        else:
            for t in claim.thread:
                if t.kind in (th.QUESTION, th.FOLLOW_UP):
                    texts[t.turn_no] = client.mask(t.question)
            if claim.turn_kind == th.FOLLOW_UP:
                texts[claim.turn_no] = client.mask(claim.question)
        return texts, masked if isinstance(masked, dict) else {}

    async def _chunks(self, job: _Job, question: str, extra_ids: tuple[str, ...] = ()) -> list[Any]:
        assert self._db is not None
        # Departure 7: no patient id on the row yet, so None: shared
        # guidelines only. The id would come from the claimed row, never
        # from the message. The masked question (a turn's retrieval query)
        # picks a reference library's candidates (kb_repo); a turn adds the
        # previous answer's cited chunks, re-read here (design §7.8).
        async with self._db.with_hospital(job.v) as cur:
            return await kb_repo.load_chunks(cur, None, question=question, extra_ids=extra_ids)

    # --- stages, heartbeats and checkpoints ---------------------------------------

    async def _stage(self, job: _Job, fn: Callable[..., Any], *args: Any) -> Any:
        """fn(*args) on a worker thread, until the token's exp, in a span
        "stage <name>" (the function's own name: code, not input). The slot
        stays held until the thread ends, even if we stop waiting."""
        stage = getattr(fn, "__name__", "stage").lstrip("_").lower()
        started = time.monotonic()
        with telemetry.span(f"stage {stage}", attributes={"stage": stage}) as sp:
            try:
                return await self._stage_run(job, fn, *args)
            except _Deadline:
                telemetry.fail(sp, "deadline_exceeded")
                raise
            finally:
                took = _ms(time.monotonic() - started)
                job.stage_ms[stage] = took
                sp.set_attribute("timing_ms", took)

    async def _stage_run(self, job: _Job, fn: Callable[..., Any], *args: Any) -> Any:
        loop = asyncio.get_running_loop()
        remaining = job.v.exp - self._clock()
        if remaining <= 0:
            raise _Deadline
        cfut = self._executor.submit(_reporting_to, job.progress, fn, *args)
        job.ctx.slot.hold(cfut)
        afut = asyncio.wrap_future(cfut)
        afut.add_done_callback(_retrieve)
        end = loop.time() + remaining
        while True:
            left = end - loop.time()
            if left <= 0:
                job.abandoned = True  # its result, if it ever comes, is dropped
                log.warning("run_query deadline query_id=%s attempts=%d", job.qid, job.attempts)
                raise _Deadline
            done, _ = await asyncio.wait({afut}, timeout=min(self._s.tick, left))
            if done:
                return afut.result()
            await self._heartbeat(job)
            await self._write_progress(job)

    # --- live progress (step 7) -----------------------------------------------------

    async def _step(self, job: _Job, step: str) -> None:
        """A new step: reported and written now."""
        job.progress.set(step)
        await self._write_progress(job, now=True)

    async def _write_progress(self, job: _Job, *, now: bool = False) -> None:
        """Write the latest report if it changed, at most every
        progress_every seconds unless now. Best effort: never raises but for
        cancellation; a database error turns progress off for this job."""
        if job.progress_off or job.abandoned or self._db is None:
            return
        version, snap = job.progress.snapshot()
        if snap is None or version == job.progress_written:
            return
        at = self._wip_clock()
        if not now and at - job.progress_at < self._s.progress_every:
            return
        job.progress_written, job.progress_at = version, at
        db = self._db

        async def write() -> None:
            async with db.with_hospital(job.v) as cur:
                await jobs_repo.report_progress(cur, job.qid, job.attempts, snap)

        try:
            # Bounded: a slow database (a pool waiting for a connection, a
            # lock) must never hold up the job's heartbeat or its stages.
            await asyncio.wait_for(write(), timeout=self._s.progress_timeout)
        except asyncio.CancelledError:
            raise
        except Exception as e:  # TimeoutError included
            # An older database without 00068, or a passing error: the job
            # goes on without progress (the app shows its plain screen).
            job.progress_off = True
            log.warning("run_query progress off query_id=%s error=%s", job.qid, type(e).__name__)

    async def _heartbeat(self, job: _Job) -> None:
        """+WIP and a fresh lease, every wip_every seconds."""
        now = self._wip_clock()
        if now - job.last_wip < self._s.wip_every:
            return
        job.last_wip = now
        try:
            await job.msg.in_progress()
        except Exception as e:
            # JetStream didn't hear us, so it may redeliver: don't renew the
            # lease, so that redelivery can re-claim once it runs out.
            log.warning("run_query +WIP failed query_id=%s error=%s", job.qid, type(e).__name__)
            self._heartbeat_failed(job)
            return
        assert self._db is not None
        try:
            async with self._db.with_hospital(job.v) as cur:
                ours = await jobs_repo.extend_lease(cur, job.qid, job.attempts, self._s.lease_s)
        except Exception as e:
            if not is_database_error(e):
                raise
            log.warning("run_query lease failed query_id=%s error=%s", job.qid, type(e).__name__)
            self._heartbeat_failed(job)
            return  # the next checkpoint decides
        job.heartbeat_failures = 0
        if not ours:
            await self._lost(job)

    def _heartbeat_failed(self, job: _Job) -> None:
        job.heartbeat_failures += 1
        if job.heartbeat_failures >= HEARTBEAT_FAILURES:
            log.error(
                "run_query heartbeat lost query_id=%s attempts=%d failures=%d; giving up",
                job.qid,
                job.attempts,
                job.heartbeat_failures,
            )
            job.abandoned = True
            # A redelivery re-claims after the lease; on the last delivery
            # there is none, so fail it and tell core instead.
            raise _Stop(ack=False, dead="unavailable" if self._last(job) else "")

    async def _checkpoint(self, job: _Job, progress: float, stage: str) -> None:
        """Between stages (spec §9.4): still ours, not cancelled? Progress,
        the stage and a fresh lease in one guarded update."""
        if self._clock() >= job.v.exp:
            raise _Deadline
        await self._heartbeat(job)
        assert self._db is not None
        async with self._db.with_hospital(job.v) as cur:
            ours = await jobs_repo.checkpoint(
                cur, job.qid, job.attempts, progress, stage, self._s.lease_s
            )
        if not ours:
            await self._lost(job)

    async def _lost(self, job: _Job) -> None:
        """The claim no longer owns the row. Terminal (cancelled, failed by
        the sweeper, completed): ack. Re-claimed by another delivery: leave
        the message to it. Always raises _Stop."""
        assert self._db is not None
        try:
            async with self._db.with_hospital(job.v) as cur:
                state = await jobs_repo.state(cur, job.qid)
        except Exception as e:
            if not is_database_error(e):
                raise
            # Not known whose the row is. On the last delivery nothing would
            # redeliver it: tell core now (dead letter, Term).
            raise _Stop(ack=False, dead="unavailable" if self._last(job) else "") from None
        status = state.status if state is not None else "gone"
        log.info(
            "run_query stopped query_id=%s attempts=%d status=%s", job.qid, job.attempts, status
        )
        raise _Stop(ack=state is None or state.status in jobs_repo.TERMINAL)

    # --- outcomes -------------------------------------------------------------------

    def _decision(
        self, client: ModelClient, provider: str, g: Generation, v: Verification
    ) -> jobs_repo.Decision:
        """The row to write. Fail closed: anything unverified, or without a
        score, is ESCALATE and degraded; no score is invented. cca_route
        local is recorded only when the job really ran on the local client;
        a cloud generation supplies its own versions (cca, cca_route cloud)
        only when it answered, so an unconfigured or failed cloud route
        records no route (departure 15)."""
        failed = tuple(dict.fromkeys((*g.failed_agents, *v.failed_agents)))
        verified = bool(v.verified and g.available and v.trust_score is not None)
        decision = v.decision if v.decision in DECISIONS else "ESCALATE"
        if not verified:
            decision = "ESCALATE"
        try:
            versions = _clean_versions({**client.model_versions(), **g.versions})
        except Exception:
            versions = {}
        if provider in ON_HOST_ROUTES:
            # Our own model on the GPU is a local answer too: drafted on our
            # own hardware, nothing sent out (versions["cca"] names it).
            versions["cca_route"] = "local"
        report: dict[str, Any] = {
            "failed_agents": list(failed),
            "flags": [list(f) for f in v.flags],
            "model_used": g.model_used,
            # The escalation guard's codes (ADR 0017): why it escalated or downgraded.
            "guard_reasons": list(v.guard_reasons),
            "guard_rules": list(v.guard_rules),
            # How the answer was checked (#5, #28): the HGA's support gate and each
            # citation's NLI result. Core shows them as the result's citations.
            "support_gate": v.support_gate,
            "citation_checks": [dict(c) for c in v.citation_checks],
        }
        if provider not in ON_HOST_ROUTES:
            report.update(
                cloud_outcome=g.cloud_outcome,
                tokens_in=int(g.tokens_in),
                tokens_out=int(g.tokens_out),
            )
        return jobs_repo.Decision(
            response_text=g.response if g.available else "",
            citations=g.cited_chunk_ids,
            trust_score=v.trust_score if verified else None,
            decision=decision,
            trust_band=trust_band(v) if verified else None,
            verified=verified,
            degraded=bool(v.degraded or failed or not verified),
            failed_agents=failed,
            model_versions=versions,
            guardrail_report=report,
            retrieval_ms=g.retrieval_ms,
            generation_ms=g.generation_ms,
            scores=dict(v.scores),
            flag_penalty=v.flag_penalty,
            weights=dict(v.weights),
            flags=v.flags,
            egress=g.egress,
            cloud_outcome=g.cloud_outcome,
            guard_reasons=tuple(v.guard_reasons),
        )

    async def _complete(self, job: _Job, d: jobs_repo.Decision) -> None:
        if job.abandoned:  # belt and braces: an abandoned run never writes
            return
        if self._clock() >= job.v.exp:
            raise _Deadline
        assert self._db is not None
        try:
            async with self._db.with_hospital(job.v) as cur:
                if not await jobs_repo.complete(cur, job.qid, job.attempts, d):
                    raise _NotOurs
        except _NotOurs:
            await self._lost(job)  # cancelled just before the write, or re-claimed
            return
        except Exception as e:
            if not is_unique_violation(e):
                raise
            log.info("run_query already completed query_id=%s", job.qid)
            await self._settle(job, "ack")
            return
        job.committed = True
        log.info(
            "run_query completed query_id=%s attempts=%d decision=%s",
            job.qid,
            job.attempts,
            d.decision,
        )
        if self._after_commit is not None:
            self._after_commit()
        await self._settle(job, "ack")

    async def _failure(self, job: _Job, code: str) -> None:
        """Retry (Nak with the schedule) or, permanent or last, give up."""
        last = job.delivered >= self._s.max_deliver or (job.cap > 0 and job.attempts >= job.cap)
        if code in RETRYABLE and not last:
            if job.attempts and self._db is not None:
                try:
                    async with self._db.with_hospital(job.v) as cur:
                        await jobs_repo.release_lease(cur, job.qid, job.attempts)
                except Exception as e:
                    if not is_database_error(e):
                        raise
            delays = self._s.nak_delays
            delay = delays[min(job.delivered, len(delays)) - 1] if delays else 0.0
            await self._settle(job, "nak", delay)
            return
        await self._give_up(job, code)

    async def _give_up(self, job: _Job, code: str) -> None:
        """failed with code and query.failed (if this claim owns the row),
        Term, and a dead letter."""
        await self._mark_failed(job, code)
        await self._dead_letter(job, code)
        await self._settle(job, "term")

    async def _permanent(self, job: _Job, code: str) -> None:
        """No claim was made: Term and a dead letter; core marks the row."""
        await self._dead_letter(job, code)
        await self._settle(job, "term")

    async def _deadline(self, job: _Job) -> None:
        """Past exp: failed / deadline_exceeded and Term (spec §9.2). If the
        row couldn't be marked here, a dead letter lets core do it."""
        written = await self._mark_failed(job, "deadline_exceeded")
        if not written:
            await self._dead_letter(job, "deadline_exceeded")
        await self._settle(job, "term")

    async def _mark_failed(self, job: _Job, code: str) -> bool:
        if not job.attempts or self._db is None:
            return False
        try:
            async with self._db.with_hospital(job.v) as cur:
                written = await jobs_repo.fail(cur, job.qid, job.attempts, code)
        except Exception as e:
            if not is_database_error(e):
                raise
            log.warning(
                "run_query fail write failed query_id=%s error=%s", job.qid, type(e).__name__
            )
            return False
        log.info(
            "run_query failed query_id=%s attempts=%d code=%s written=%s",
            job.qid,
            job.attempts,
            code,
            written,
        )
        return written

    async def _dead_letter(self, job: _Job, code: str) -> None:
        await job.ctx.dead_letter(
            envelope_pb2.DeadLetter(
                job_id=job.qid,
                type=TYPE,
                subject_hospital=job.v.hid,
                attempts=job.attempts or job.delivered,
                code=code,
                reason=code,
                kid=job.v.kid,
            )
        )

    async def _settle(self, job: _Job, how: str, delay: float = 0.0) -> None:
        """The message's one outcome. A failure to send it is logged: the
        message then comes back after ack_wait, and the claim sorts it out."""
        if job.settled:
            return
        if how == "nak" and self._last(job):
            # Never Nak the last delivery: JetStream wouldn't redeliver it
            # and the row would wait for core's deadline sweep.
            log.error("run_query refused to Nak the last delivery query_id=%s", job.qid or "-")
            await self._dead_letter(job, "unavailable")
            how = "term"
        job.settled = True
        try:
            if how == "ack":
                await job.msg.ack()
            elif how == "nak":
                await job.msg.nak(delay=max(0.0, delay))
            else:
                await job.msg.term()
        except Exception as e:
            log.warning(
                "run_query %s failed query_id=%s error=%s", how, job.qid or "-", type(e).__name__
            )
