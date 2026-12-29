#!/usr/bin/env bash
# Registers the edge's restricted key in LiteLLM. Safe to run again.
set -euo pipefail

cd "$(dirname "$0")"
source .env

base="http://127.0.0.1:${LITELLM_HOST_PORT:-4000}"

curl --fail --silent --show-error --max-time 10 --output /dev/null "${base}/health/liveliness"

# Secrets go through stdin so they do not appear in the process list.
call() {
  local method="$1" path="$2" body="${3:-}" data=""
  # curl's config format needs quotes inside a value to be escaped.
  if [[ -n "${body}" ]]; then
    data="data = \"$(sed 's/"/\\"/g' <<< "${body}")\""
  fi
  curl --silent --show-error --max-time 30 --output /dev/null --write-out '%{http_code}' \
    --request "${method}" "${base}${path}" --config - <<CONFIG
header = "Authorization: Bearer ${LITELLM_MASTER_KEY}"
header = "Content-Type: application/json"
${data}
CONFIG
}

# 401 means LiteLLM does not know the key; 403 means it does, but only for chat.
if [[ "$(LITELLM_MASTER_KEY="${LITELLM_EDGE_KEY}" call GET /v1/models)" != "401" ]]; then
  echo "The edge key is already registered."
  exit 0
fi

status="$(call POST /key/generate "{\"key\":\"${LITELLM_EDGE_KEY}\",\"key_alias\":\"aethergate-edge\",\"allowed_routes\":[\"/v1/chat/completions\"]}")"
if [[ "${status}" != "200" ]]; then
  echo "LiteLLM refused the edge key (HTTP ${status})." >&2
  exit 1
fi
echo "The edge key is registered."
