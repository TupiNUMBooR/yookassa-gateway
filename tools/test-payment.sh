#!/usr/bin/env bash
# test-payment.sh
# Create a test payment and listen for its callback.
set -euo pipefail

if [[ "${1:-}" == --help || "${1:-}" == -h ]]; then
  cat -- "${BASH_SOURCE[0]}"
  exit
fi

[[ $# -eq 0 ]] || { echo "Unexpected arguments" >&2; exit 2; }

python3 -u - <<'PY' &
from http.server import HTTPServer, BaseHTTPRequestHandler
import json

class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        print("Callback received:", json.dumps(json.loads(body), indent=2))
        self.send_response(200)
        self.end_headers()

print("Listening on :8081")
HTTPServer(("0.0.0.0", 8081), Handler).handle_request()
PY

pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
sleep 1

echo "Sending payment request..."
curl -fsS -X POST http://localhost:8080/payments \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: $(cat /proc/sys/kernel/random/uuid)" \
  -d '{
    "amount": "10.00",
    "description": "Test payment",
    "return_url": "https://example.com",
    "callback_url": "http://host.docker.internal:8081"
  }' | jq .

echo "Waiting for callback..."
wait "$pid"
