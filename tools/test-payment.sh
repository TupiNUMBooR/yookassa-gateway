#!/usr/bin/env bash
# test-payment.sh
# Listen for callbacks. Use --send to create a new test payment.
set -euo pipefail

if [[ "${1:-}" == --help || "${1:-}" == -h ]]; then
  cat -- "${BASH_SOURCE[0]}"
  exit
fi

[[ $# -eq 0 || ( $# -eq 1 && "${1:-}" == --send ) ]] || { echo "Unexpected arguments" >&2; exit 2; }

python3 -u - <<'PY' &
from http.server import HTTPServer, BaseHTTPRequestHandler
import json

class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        print("Callback received:", json.dumps(json.loads(body), indent=2))
        self.send_response(200)
        self.end_headers()

print("Listening on :17012")
HTTPServer(("0.0.0.0", 17012), Handler).serve_forever()
PY

pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT

if [[ "${1:-}" == --send ]]; then
  sleep 1
  echo "Sending payment request..."
  curl -fsS -X POST http://localhost:17011/payments \
    -H 'Content-Type: application/json' \
    -H "Idempotency-Key: $(cat /proc/sys/kernel/random/uuid)" \
    -d '{
      "amount": "10.00",
      "description": "Test payment",
      "return_url": "https://example.com",
      "callback_url": "http://host.docker.internal:17012"
    }' | jq .
fi

echo "Waiting for callback..."
wait "$pid"
