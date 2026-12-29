#!/usr/bin/env bash
# Creates a platform administrator and prints a one-time link to set the password.
#   ./create-admin.sh name@company.com https://console.example.com
set -euo pipefail

cd "$(dirname "$0")"
source .env

email="${1:-}"
console="${2:-}"
if [[ ! "${email}" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$ || ! "${console}" =~ ^https?://[A-Za-z0-9.:-]+/?$ ]]; then
  echo "Usage: ./create-admin.sh name@company.com https://console.example.com" >&2
  exit 1
fi

# The token goes through stdin so it does not appear in the process list.
response="$(curl --silent --show-error --max-time 30 --write-out '\n%{http_code}' \
  --data "{\"email\":\"${email}\",\"role\":\"platform_admin\"}" \
  "http://127.0.0.1:${API_HOST_PORT:-8080}/api/v1/users" --config - <<CONFIG
header = "Authorization: Bearer ${AETHERGATE_ADMIN_TOKEN}"
header = "Content-Type: application/json"
header = "X-AetherGate-Actor: create-admin.sh"
CONFIG
)"
token="$(sed -n 's/.*"passwordToken":"\([^"]*\)".*/\1/p' <<< "${response}")"
if [[ "${response##*$'\n'}" != "201" || -z "${token}" ]]; then
  echo "The account was not created: ${response}" >&2
  exit 1
fi

echo "Open this link within 72 hours. It works once and is not shown again:"
echo "${console%/}/set-password#${token}"
