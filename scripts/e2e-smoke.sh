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

# 4. Signed mock webhook: normal question
THREAD_ID="smoke-thread-$RUN_ID"
send_mock_webhook "What time is check-in? ($RUN_ID)" "smoke-msg-1-$RUN_ID" "$THREAD_ID"

# 5. Poll for the new conversation / draft. Match the exact conversation_id
# returned by the webhook (or the unique $RUN_ID marker), never the generic
# message text, which also matches pre-seeded conversations.
EXPECTED_CONV_ID="$LAST_CONVERSATION_ID"
CONV_PATH=""
if [ -n "$EXPECTED_CONV_ID" ]; then
  CONV_PATH="/inbox/$EXPECTED_CONV_ID"
fi
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if [ -n "$CONV_PATH" ]; then
    code="$(http_get "$BASE_URL$CONV_PATH")"
    if [ "$code" = "200" ] && [ -n "$(extract_first '/inbox/[0-9a-fA-F-]+/drafts/[0-9a-fA-F-]+/approve')" ]; then
      break
    fi
  else
    code="$(http_get "$BASE_URL/inbox")"
    [ "$code" = "200" ] || fail "poll GET /inbox returned $code"
    if grep -q "$RUN_ID" "$BODY"; then
      CONV_PATH="$(extract_first '/inbox/[0-9a-fA-F-]{36}')"
      if [ -n "$CONV_PATH" ]; then
        break
      fi
    fi
  fi
  sleep 2
done
[ -n "$CONV_PATH" ] || fail "no conversation appeared in /inbox after webhook"
pass "conversation appeared in inbox ($CONV_PATH)"

code="$(http_get "$BASE_URL$CONV_PATH")"
[ "$code" = "200" ] || fail "GET $CONV_PATH returned $code"
APPROVE_PATH="$(extract_first '/inbox/[0-9a-fA-F-]+/drafts/[0-9a-fA-F-]+/approve')"
[ -n "$APPROVE_PATH" ] || fail "no draft approve action found on conversation page"
CSRF="$(extract_csrf)"
[ -n "$CSRF" ] || fail "no csrf_token on conversation page"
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
  # Only this run's conversation page counts, and only the sent state:
  # "approved" just means queued and proves nothing about delivery.
  if [ "$code" = "200" ] && grep -q "Sent to the guest" "$BODY"; then
    SENT="yes"
    break
  fi
  sleep 2
done
[ -n "$SENT" ] || fail "this run's draft did not reach sent state after approve (worker may need to run)"
pass "this run's draft message reached sent state"

# 7. Signed mock webhook: damage/refund escalation
send_mock_webhook "There is damage in the bathroom and we are requesting a refund. ($RUN_ID)" "smoke-msg-2-$RUN_ID" "smoke-thread-esc-$RUN_ID"
ESC_CONV_ID="$LAST_CONVERSATION_ID"
[ -n "$ESC_CONV_ID" ] || fail "escalation webhook returned no conversation_id"
ESC_CONV_PATH="/inbox/$ESC_CONV_ID"
ESC_FOUND=""
for _ in 1 2 3 4 5 6 7 8 9 10; do
  # Tie the escalation to this run's conversation, not any seeded item.
  code="$(http_get "$BASE_URL$ESC_CONV_PATH")"
  if [ "$code" = "200" ] && grep -qi "escalated" "$BODY"; then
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
