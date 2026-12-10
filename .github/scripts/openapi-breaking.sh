#!/usr/bin/env bash
# Fail when the head OpenAPI file has a breaking change against the base file
# (ADR 0012). Usage: openapi-breaking.sh BASE HEAD
#   BASE  the spec on main (a file; if it does not exist the check passes)
#   HEAD  the spec in this change
# Installs a pinned oasdiff, verified by SHA-256, into a temp directory.
set -euo pipefail

OASDIFF_VERSION="1.34.1"
OASDIFF_SHA256="75775f65b0adebd26a8e013af51a799342dfdc6262d89efa9e3b7bdf89657d90" # oasdiff_1.34.1_linux_amd64.tar.gz

base=${1:?base spec}
head=${2:?head spec}

if [ ! -s "$base" ]; then
  echo "openapi-breaking: no spec on the base branch; nothing to compare"
  exit 0
fi
if cmp -s "$base" "$head"; then
  echo "openapi-breaking: spec unchanged"
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
tgz="oasdiff_${OASDIFF_VERSION}_linux_amd64.tar.gz"
curl -fsSL -o "$tmp/$tgz" "https://github.com/oasdiff/oasdiff/releases/download/v${OASDIFF_VERSION}/$tgz"
echo "${OASDIFF_SHA256}  $tmp/$tgz" | sha256sum -c -
tar -xzf "$tmp/$tgz" -C "$tmp" oasdiff

"$tmp/oasdiff" --version
# ERR level is a breaking change; warnings are listed but do not fail.
# ADR 0012: adding a value to Problem.code is not breaking. oasdiff reports it
# as response-property-enum-value-added on the Problem schema's code property;
# drop exactly those findings (matched on the structured id and property path)
# and fail on anything else.
"$tmp/oasdiff" breaking "$base" "$head" --format json > "$tmp/findings.json"
python3 - "$tmp/findings.json" <<'PY'
import json, re, sys

ALLOWED_ID = "response-property-enum-value-added"
# text: added the new `X` enum value to the `oneOf[#/components/schemas/Problem]/code` response property ...
ALLOWED_TEXT = re.compile(
    r"^added the new `[^`]+` enum value to the `(?:oneOf\[)?#/components/schemas/Problem\]?/code` response property "
)
# Product owner decision, 24 Nov 2026: one renewable backup code per account
# (OpenAPI 1.38.0). recovery_codes keeps its array shape but holds one code,
# so its minItems goes from 10 to 1 on exactly these two operations. This
# matches only that change (10 to 1, these routes); any other limit change
# still fails.
ONE_CODE_ID = "response-property-min-items-decreased"
ONE_CODE_OPS = {("POST", "/auth/mfa/enroll"), ("POST", "/auth/mfa/recovery-codes")}
ONE_CODE_TEXT = re.compile(
    r"^the `recovery_codes` response property's minItems was decreased from `10` to `1` for the response status `200`$"
)
# ADR 0019 (27 Nov 2026, recorded under the owner's "decide and proceed"
# rule): the hl7v2_file connector type is a new value of
# EmrConnectorType.id on exactly GET /platform/emr/connector-types. Core
# offers a type only once CORE_EMR_CONNECTOR_TYPES lists it, and the one
# reader (the platform BFF, mhai-web) adds the value first, so no client
# sees it unknown. This matches only that value on that route; any other
# enum change still fails.
NEW_TYPE_ID = "response-property-enum-value-added"
NEW_TYPE_OPS = {("GET", "/platform/emr/connector-types")}
NEW_TYPE_TEXT = re.compile(
    r"^added the new `hl7v2_file` enum value to the `types/items/id` response property for the response status `200`$"
)
# OpenAPI 1.43.0 (27 Nov 2026, owner's "keep building"): the platform
# settings and team-invite operations, declared in 1.26.0 with placeholder
# bodies ({type: object}) and answering only 501 not_implemented, get their
# real request bodies, the preview's days query and their real success
# statuses (202 for a request or the reset, 201 for an invite). No client
# ever had a successful call to break, and the one reader (the platform
# BFF, mhai-web) already sends these shapes. This matches only these
# findings on exactly these operations; any other change to them, or any
# finding on another operation, still fails.
SERVED_IDS = {"new-required-request-property", "new-required-request-parameter", "response-success-status-removed"}
SERVED_OPS = {
    ("GET", "/platform/settings/retention/{id}/preview"),
    ("PUT", "/platform/settings/retention/{id}"),
    ("PUT", "/platform/settings/retention-pause"),
    ("PUT", "/platform/settings/triage"),
    ("POST", "/platform/settings/requests/{id}/approve"),
    ("POST", "/platform/settings/requests/{id}/cancel"),
    ("POST", "/platform/settings/feedback-buffer/reset"),
    ("POST", "/platform/team/invites"),
}
SERVED_TEXT = re.compile(
    r"^(added the new required request property `[a-z_]+`"
    r"|added the new required `query` request parameter `days`"
    r"|removed the success response with the status `200`)$"
)
# Core 1.44.0 (#308, 28 Nov 2026): POST /auth/password/reset answers 200
# {sign_in} instead of 204, so a platform invitee is sent to the platform
# sign-in. The only callers are the two web BFFs, which read 200 {sign_in}
# and still treat a 204 from an older core as the clinical app. This
# matches only that one finding on that one route.
RESET_ID = "response-success-status-removed"
RESET_OPS = {("POST", "/auth/password/reset")}
RESET_TEXT = re.compile(r"^removed the success response with the status `204`$")
# Core 1.55.0 (owner decision, 10 Dec 2026: question text deleted 24 hours
# after the answer): a consultation with a purged turn is closed with the
# new closed_reason `text_deleted`. The schema has told readers since 1.51.0
# to treat an unknown reason as closed, and the one reader (mhai-web) does
# so and adds the value's own wording. This matches only that value on that
# route; any other enum change still fails.
TEXT_DELETED_ID = "response-property-enum-value-added"
TEXT_DELETED_OPS = {("GET", "/queries/{id}/thread")}
TEXT_DELETED_TEXT = re.compile(
    r"^added the new `text_deleted` enum value to the `closed_reason` response property for the response status `200`$"
)
findings = json.load(open(sys.argv[1])) or []
kept, allowed, one_code, new_type, served, reset, text_deleted = [], 0, 0, 0, 0, 0, 0
for f in findings:
    if f.get("id") == ALLOWED_ID and ALLOWED_TEXT.match(f.get("text", "")):
        allowed += 1
    elif (f.get("id") == ONE_CODE_ID and (f.get("operation"), f.get("path")) in ONE_CODE_OPS
          and ONE_CODE_TEXT.match(f.get("text", ""))):
        one_code += 1
    elif (f.get("id") == NEW_TYPE_ID and (f.get("operation"), f.get("path")) in NEW_TYPE_OPS
          and NEW_TYPE_TEXT.match(f.get("text", ""))):
        new_type += 1
    elif (f.get("id") in SERVED_IDS and (f.get("operation"), f.get("path")) in SERVED_OPS
          and SERVED_TEXT.match(f.get("text", ""))):
        served += 1
    elif (f.get("id") == RESET_ID and (f.get("operation"), f.get("path")) in RESET_OPS
          and RESET_TEXT.match(f.get("text", ""))):
        reset += 1
    elif (f.get("id") == TEXT_DELETED_ID and (f.get("operation"), f.get("path")) in TEXT_DELETED_OPS
          and TEXT_DELETED_TEXT.match(f.get("text", ""))):
        text_deleted += 1
    else:
        kept.append(f)
if text_deleted:
    print(f"openapi-breaking: {text_deleted} closed_reason text_deleted finding(s) allowed (OpenAPI 1.55.0)")
if reset:
    print(f"openapi-breaking: {reset} password reset 204 -> 200 {{sign_in}} finding(s) allowed (OpenAPI 1.44.0)")
if served:
    print(f"openapi-breaking: {served} finding(s) on the formerly 501 settings and invite operations allowed (OpenAPI 1.43.0)")
if one_code:
    print(f"openapi-breaking: {one_code} recovery_codes minItems 10 -> 1 finding(s) allowed (one backup code, 24 Nov 2026)")
if new_type:
    print(f"openapi-breaking: {new_type} hl7v2_file connector type finding(s) allowed (ADR 0019)")
errors = [f for f in kept if f.get("level", 0) >= 3]
for f in kept:
    lvl = "error" if f.get("level", 0) >= 3 else "warning"
    print(f"{lvl}\t[{f.get('id')}] {f.get('operation', '')} {f.get('path', '')}: {f.get('text')}")
print(f"openapi-breaking: {allowed} new Problem.code value finding(s) allowed (ADR 0012)")
if errors:
    print(f"openapi-breaking: {len(errors)} breaking change(s)")
    sys.exit(1)
PY
echo "openapi-breaking: no breaking changes"
