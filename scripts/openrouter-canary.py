"""Explicit, operator-budgeted acceptance calls; dry-run unless --run is set.

Cases are a JSON array of {path, body, reserved_usd, headers?}. Reserve a
conservative maximum per case. Configure upstream spend limits as well: a
client-side reservation cannot prevent an upstream from overcharging a call.
Credentials are read from the environment and are never printed.
"""
import argparse
import decimal
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", required=True)
    parser.add_argument("--budget-usd", type=decimal.Decimal, default=decimal.Decimal("0"))
    parser.add_argument("--run", action="store_true")
    args = parser.parse_args()
    with open(args.cases, encoding="utf-8") as source:
        cases = json.load(source)
    allowed = {"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/audio/transcriptions",
               "/v1/audio/speech", "/v1/images", "/v1/videos", "/v1/embeddings", "/v1/rerank"}
    reservations = []
    for case in cases:
        if case["path"] not in allowed or not isinstance(case["body"], dict):
            raise ValueError("Only explicit inference cases with JSON bodies are allowed")
        amount = decimal.Decimal(str(case["reserved_usd"]))
        if not amount.is_finite() or amount <= 0:
            raise ValueError("Each case requires a positive conservative reserved_usd")
        reservations.append(amount)
    reserved = sum(reservations, decimal.Decimal(0))
    if not args.run:
        print(json.dumps({"dry_run": True, "cases": len(cases), "reserved_usd": str(reserved)}))
        return
    if not args.budget_usd.is_finite() or args.budget_usd <= 0 or reserved > args.budget_usd:
        raise ValueError("Explicit budget must cover all case reservations")
    base = os.environ["ROTAKEY_BASE"].rstrip("/")
    if urllib.parse.urlsplit(base).scheme != "https":
        raise ValueError("ROTAKEY_BASE must use HTTPS")
    key = os.environ["ROTAKEY_KEY"]
    opener = urllib.request.build_opener(NoRedirect)
    conversations = {"/v1/messages", "/v1/responses", "/v1/chat/completions"}
    for case in cases:
        body = dict(case["body"])
        if case["path"] in conversations:
            body.setdefault("stream", False)
        headers = {"Content-Type": "application/json", **case.get("headers", {})}
        headers["Authorization"] = "Bearer " + key
        request = urllib.request.Request(base + case["path"], data=json.dumps(body).encode(), headers=headers)
        # No retries: a failed connection may already have incurred a charge.
        try:
            with opener.open(request, timeout=240) as response:
                total = 0
                while chunk := response.read(65536):
                    total += len(chunk)
                print(json.dumps({"path": case["path"], "model": body.get("model"), "status": response.status,
                                  "request_id": response.headers.get("X-Request-ID"),
                                  "generation_id": response.headers.get("X-Generation-Id"), "bytes": total}))
        except urllib.error.URLError as error:
            print(json.dumps({"path": case["path"], "error": type(error).__name__, "retried": False}), file=sys.stderr)
            raise SystemExit(1)


if __name__ == "__main__":
    main()
