#!/usr/bin/env bash
# End-to-end smoke test for a deployed ORYN Desk staging install.
# Requires: curl, python3 or openssl (HMAC signing), grep.
set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
METRICS_URL="${METRICS_URL:-http://127.0.0.1:9090}"
OWNER_EMAIL="${OWNER_EMAIL:-owner@demo.oryn.local}"
OWNER_PASSWORD="${OWNER_PASSWORD:-}"
MOCK_WEBHOOK_SECRET="${MOCK_WEBHOOK_SECRET:-}"
MOCK_ACCOUNT_ID="${MOCK_ACCOUNT_ID:-mock-account}"
MOCK_PROPERTY_EXTERNAL_ID="${MOCK_PROPERTY_EXTERNAL_ID:-prop-1}"
SKIP_METRICS="${SKIP_METRICS:-false}"
LAST_CONVERSATION_ID=""

BASE_URL="${BASE_URL%/}"
METRICS_URL="${METRICS_URL%/}"

if [ -z "$OWNER_PASSWORD" ]; then
  echo "FAIL: OWNER_PASSWORD is required" >&2
  exit 1
fi
if [ -z "$MOCK_WEBHOOK_SECRET" ]; then
  echo "FAIL: MOCK_WEBHOOK_SECRET is required" >&2
  exit 1
fi

TMPDIR_SMOKE="$(mktemp -d)"
trap 'rm -rf "$TMPDIR_SMOKE"' EXIT
JAR="$TMPDIR_SMOKE/cookies.txt"
BODY="$TMPDIR_SMOKE/body.html"
RUN_ID="$(date +%s)-$$"

# Fixed smoke threads: every run reuses the same two conversations (with a
# fresh message id per run) instead of piling up near-identical threads and
# action items on staging. Superseded drafts are rejected by the backend
# and the escalation item is reused per category, so a reused thread stays
# at one conversation and one escalation item.
SMOKE_THREAD_ID="smoke-thread"
SMOKE_ESC_THREAD_ID="smoke-thread-esc"
# Set SMOKE_DB_CLEANUP=false to skip the optional direct-DB pre-clean.
SMOKE_DB_CLEANUP="${SMOKE_DB_CLEANUP:-true}"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

pass() {
  echo "PASS: $*"
}

# Print HTTP status code, body written to $BODY.
http_get() {
  local url="$1"
  curl -sS -b "$JAR" -c "$JAR" -o "$BODY" -w "%{http_code}" "$url"
}

http_post_form() {
  local url="$1"
  local data="$2"
  curl -sS -b "$JAR" -c "$JAR" -o "$BODY" -w "%{http_code}" \
    -H "Origin: $BASE_URL" \
    --data "$data" "$url"
}

extract_csrf() {
  grep -o 'name="csrf_token" value="[^"]*"' "$BODY" | head -n 1 | sed 's/.*value="//; s/"$//' || true
}

extract_first() {
  # $1 = extended regex, prints first match or empty
  grep -oE "$1" "$BODY" | head -n 1 || true
}

extract_approve_links() {
  grep -oE '/inbox/[0-9a-fA-F-]+/drafts/[0-9a-fA-F-]+/approve' "$BODY" | sort -u || true
}

count_sent_markers() {
  grep -o "Sent to the guest" "$BODY" | wc -l | tr -d ' ' || true
}

# Optional pre-clean: when psql and DATABASE_URL are available (CI), delete
# prior smoke conversations (fixed ids and legacy per-run unique ids) for
# the mock account tenant so reused threads start empty. On remote staging
# runs without DB access this is skipped and the fixed thread ids alone
# bound the pileup to two conversations.
preclean_smoke_threads() {
  if [ "$SMOKE_DB_CLEANUP" != "true" ] || [ -z "${DATABASE_URL:-}" ] || ! command -v psql >/dev/null 2>&1; then
    return 0
  fi
  local acct tenant_id
  acct="$(printf '%s' "$MOCK_ACCOUNT_ID" | sed "s/'/''/g")"
  tenant_id="$(psql "$DATABASE_URL" -At -c "SELECT tenant_id FROM integrations WHERE provider = 'mock' AND external_account_id = '$acct' ORDER BY created_at ASC, id ASC LIMIT 1" 2>/dev/null || true)"
  if [ -z "$tenant_id" ]; then
    echo "note: smoke DB pre-clean skipped (no tenant for mock account '$MOCK_ACCOUNT_ID')"
    return 0
  fi
  if psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -v tenant="$tenant_id" >/dev/null 2>&1 <<'SQL'
BEGIN;
CREATE TEMP TABLE smoke_conv ON COMMIT DROP AS
  SELECT id FROM conversations
  WHERE tenant_id = :'tenant'::uuid
    AND (external_thread_id = 'smoke-thread' OR external_thread_id LIKE 'smoke-thread-%');
DELETE FROM jobs
  WHERE tenant_id = :'tenant'::uuid
    AND payload->>'conversation_id' IN (SELECT id::text FROM smoke_conv);
DELETE FROM ai_turns
  WHERE tenant_id = :'tenant'::uuid AND conversation_id IN (SELECT id FROM smoke_conv);
DELETE FROM action_items
  WHERE tenant_id = :'tenant'::uuid AND conversation_id IN (SELECT id FROM smoke_conv);
DELETE FROM drafts
  WHERE tenant_id = :'tenant'::uuid
    AND (conversation_id IN (SELECT id FROM smoke_conv)
         OR trigger_message_id IN (SELECT id FROM messages WHERE conversation_id IN (SELECT id FROM smoke_conv))
         OR sent_message_id IN (SELECT id FROM messages WHERE conversation_id IN (SELECT id FROM smoke_conv)));
DELETE FROM messages
  WHERE tenant_id = :'tenant'::uuid AND conversation_id IN (SELECT id FROM smoke_conv);
DELETE FROM conversations
  WHERE tenant_id = :'tenant'::uuid AND id IN (SELECT id FROM smoke_conv);
COMMIT;
SQL
  then
    echo "note: smoke DB pre-clean removed prior smoke conversations for tenant $tenant_id"
  else
    echo "note: smoke DB pre-clean failed; continuing with reused fixed threads"
  fi
}

sign_body() {
  # $1 = body file, prints hex HMAC-SHA256 signature
  if command -v python3 >/dev/null 2>&1; then
    MOCK_WEBHOOK_SECRET="$MOCK_WEBHOOK_SECRET" BODY_FILE="$1" python3 -c \
      'import hashlib,hmac,os,sys; data=open(os.environ["BODY_FILE"],"rb").read(); print(hmac.new(os.environ["MOCK_WEBHOOK_SECRET"].encode(), data, hashlib.sha256).hexdigest())'
  else
    openssl dgst -sha256 -hmac "$MOCK_WEBHOOK_SECRET" -r "$1" | cut -d' ' -f1
  fi
}

send_mock_webhook() {
  # $1 = message body text, $2 = external message id, $3 = thread id
  local text="$1" msg_id="$2" thread_id="$3"
  local payload_file="$TMPDIR_SMOKE/payload.json"
  printf '{"type":"message.received","provider":"mock","external_account_id":"%s","external_thread_id":"%s","external_message_id":"%s","property_external_id":"%s","author":"guest","language":"en","body":"%s"}' \
    "$MOCK_ACCOUNT_ID" "$thread_id" "$msg_id" "$MOCK_PROPERTY_EXTERNAL_ID" "$text" > "$payload_file"
  local sig
  sig="$(sign_body "$payload_file")"
  local code
  code="$(curl -sS -o "$BODY" -w "%{http_code}" -X POST \
    -H "Content-Type: application/json" \
    -H "X-ORYN-Signature: $sig" \
    --data-binary "@$payload_file" "$BASE_URL/webhooks/pms/mock")"
  if [ "$code" != "202" ]; then
    fail "mock webhook ($msg_id) returned $code, want 202: $(cat "$BODY")"
  fi
  LAST_CONVERSATION_ID="$(grep -o '"conversation_id"[[:space:]]*:[[:space:]]*"[^"]*"' "$BODY" | head -n 1 | sed 's/.*:[[:space:]]*"//; s/"$//' || true)"
  pass "signed mock webhook accepted ($msg_id)"
}

echo "== ORYN Desk smoke: $BASE_URL (run $RUN_ID) =="

# 1. Health
code="$(curl -sS -o "$BODY" -w "%{http_code}" "$BASE_URL/healthz")"
[ "$code" = "200" ] || fail "/healthz returned $code"
grep -q "ok" "$BODY" || fail "/healthz body missing ok"
pass "/healthz"

# 2. Metrics (internal address only; set SKIP_METRICS=true for remote checks)
if [ "$SKIP_METRICS" = "true" ] || [ "$SKIP_METRICS" = "1" ]; then
  pass "/metrics skipped (SKIP_METRICS set)"
else
  code="$(curl -sS -o "$BODY" -w "%{http_code}" "$METRICS_URL/metrics" || echo "000")"
  if [ "$code" != "200" ]; then
    fail "/metrics at $METRICS_URL/metrics returned $code (is METRICS_URL the internal metrics address?)"
  fi
  grep -q "# TYPE" "$BODY" || fail "/metrics body missing Prometheus TYPE lines"
  pass "/metrics"
fi

# 3. Login, then extract a CSRF token from an authenticated page
code="$(curl -sS -b "$JAR" -c "$JAR" -o "$BODY" -w "%{http_code}" -H "Origin: $BASE_URL" --data-urlencode "email=$OWNER_EMAIL" --data-urlencode "password=$OWNER_PASSWORD" "$BASE_URL/login")"
case "$code" in
  200|302|303) ;;
  *) fail "login POST returned $code" ;;
esac
code="$(http_get "$BASE_URL/inbox")"
[ "$code" = "200" ] || fail "GET /inbox after login returned $code, want 200"
CSRF="$(extract_csrf)"
[ -n "$CSRF" ] || fail "no csrf_token found on /inbox after login"
pass "login and CSRF extraction"

# 4. Signed mock webhook: normal question on the fixed smoke thread.
preclean_smoke_threads
send_mock_webhook "What time is check-in? ($RUN_ID)" "smoke-msg-1-$RUN_ID" "$SMOKE_THREAD_ID"

# 5. Poll for this run's draft. The thread is reused across runs, so match
# the unique $RUN_ID marker and an approve link that was not already on
# the page after the webhook (a leftover draft from an aborted run must
# not satisfy this run's check).
EXPECTED_CONV_ID="$LAST_CONVERSATION_ID"
CONV_PATH=""
if [ -n "$EXPECTED_CONV_ID" ]; then
  CONV_PATH="/inbox/$EXPECTED_CONV_ID"
fi
BASELINE_APPROVE_LINKS=""
if [ -n "$CONV_PATH" ]; then
  code="$(http_get "$BASE_URL$CONV_PATH")"
  [ "$code" = "200" ] || fail "GET $CONV_PATH after webhook returned $code"
  BASELINE_APPROVE_LINKS="$(extract_approve_links)"
fi
APPROVE_PATH=""
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if [ -z "$CONV_PATH" ]; then
    code="$(http_get "$BASE_URL/inbox")"
    [ "$code" = "200" ] || fail "poll GET /inbox returned $code"
    if grep -q "$RUN_ID" "$BODY"; then
      CONV_PATH="$(extract_first '/inbox/[0-9a-fA-F-]{36}')"
    fi
    sleep 2
    continue
  fi
  code="$(http_get "$BASE_URL$CONV_PATH")"
  [ "$code" = "200" ] || fail "poll GET $CONV_PATH returned $code"
  if grep -q "$RUN_ID" "$BODY"; then
    APPROVE_PATH="$(comm -13 <(printf '%s\n' "$BASELINE_APPROVE_LINKS") <(extract_approve_links) | head -n 1 || true)"
    [ -n "$APPROVE_PATH" ] && break
  fi
  sleep 2
done
[ -n "$CONV_PATH" ] || fail "no conversation appeared in /inbox after webhook"
pass "conversation appeared in inbox ($CONV_PATH)"
[ -n "$APPROVE_PATH" ] || fail "no new draft approve action found on conversation page for this run"
CSRF="$(extract_csrf)"
[ -n "$CSRF" ] || fail "no csrf_token on conversation page"
SENT_BEFORE="$(count_sent_markers)"
pass "draft found for review"

# 6. Approve and send
code="$(http_post_form "$BASE_URL$APPROVE_PATH" "csrf_token=$CSRF")"
case "$code" in
  200|302|303) pass "draft approve POST returned $code" ;;
  *) fail "approve POST returned $code" ;;
esac
SENT=""
for _ in 1 2 3 4 5 6 7 8; do
  code="$(http_get "$BASE_URL$CONV_PATH")"
  # Only this run's conversation page counts, and only a new sent state:
  # the reused thread may already carry sent markers from earlier runs, and
  # "approved" just means queued and proves nothing about delivery.
  if [ "$code" = "200" ] && [ "$(count_sent_markers)" -gt "$SENT_BEFORE" ]; then
    SENT="yes"
    break
  fi
  sleep 2
done
[ -n "$SENT" ] || fail "this run's draft did not reach sent state after approve (worker may need to run)"
pass "this run's draft message reached sent state"

# 7. Signed mock webhook: damage/refund escalation on the fixed thread.
send_mock_webhook "There is damage in the bathroom and we are requesting a refund. ($RUN_ID)" "smoke-msg-2-$RUN_ID" "$SMOKE_ESC_THREAD_ID"
ESC_CONV_ID="$LAST_CONVERSATION_ID"
[ -n "$ESC_CONV_ID" ] || fail "escalation webhook returned no conversation_id"
ESC_CONV_PATH="/inbox/$ESC_CONV_ID"
ESC_FOUND=""
for _ in 1 2 3 4 5 6 7 8 9 10; do
  # Tie the escalation to this run's conversation, not any seeded item.
  code="$(http_get "$BASE_URL$ESC_CONV_PATH")"
  # Require this run's marker plus the escalated state: the fixed thread
  # may already be escalated from an earlier run.
  if [ "$code" = "200" ] && grep -q "$RUN_ID" "$BODY" && grep -qi "escalated" "$BODY"; then
    ESC_FOUND="yes"
    break
  fi
  sleep 2
done
[ -n "$ESC_FOUND" ] || fail "this run's conversation did not surface an escalation after damage/refund webhook"
pass "escalation surfaced on this run's conversation ($ESC_CONV_PATH)"

# 8. Sandbox eval
code="$(http_get "$BASE_URL/sandbox")"
[ "$code" = "200" ] || fail "GET /sandbox returned $code"
CSRF="$(extract_csrf)"
[ -n "$CSRF" ] || fail "no csrf_token on /sandbox"
code="$(http_post_form "$BASE_URL/sandbox/eval" "csrf_token=$CSRF")"
[ "$code" = "200" ] || fail "POST /sandbox/eval returned $code, want 200"
grep -qi "offline eval suite" "$BODY" || fail "sandbox eval response missing eval results"
grep -q ">Pass<" "$BODY" || fail "sandbox eval response has no passing cases"
if grep -q ">Fail<" "$BODY"; then
  fail "sandbox eval response contains failing cases"
fi
pass "sandbox eval suite passed"

# 9. Logout, then verify authenticated pages are closed
code="$(http_get "$BASE_URL/settings")"
CSRF="$(extract_csrf)"
[ -n "$CSRF" ] || fail "no csrf_token on /settings before logout"
code="$(http_post_form "$BASE_URL/logout" "csrf_token=$CSRF")"
case "$code" in
  200|302|303) ;;
  *) fail "logout POST returned $code" ;;
esac
code="$(curl -sS -b "$JAR" -c "$JAR" -o "$BODY" -w "%{http_code}" "$BASE_URL/inbox")"
case "$code" in
  301|302|303|401) pass "after logout /inbox returned $code" ;;
  *) fail "after logout /inbox returned $code, want redirect (303) or 401" ;;
esac
code="$(curl -sS -b "$JAR" -c "$JAR" -o "$BODY" -w "%{http_code}" "$BASE_URL/")"
case "$code" in
  301|302|303|401) pass "after logout / returned $code" ;;
  *) fail "after logout / returned $code, want redirect (303) or 401" ;;
esac

echo "PASS: ORYN Desk smoke complete ($RUN_ID)"
