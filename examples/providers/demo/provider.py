"""One protocol-v1 request per process. No SDK or network service needed."""
import base64
import hmac
import json
import os
import secrets
import sys
import time
from datetime import datetime, timedelta, timezone


def error(code):
    return {"error": {"code": code}}


def expires(seconds):
    return (datetime.now(timezone.utc) + timedelta(seconds=seconds)).isoformat()


def provide(request):
    if request["protocol"] != 1:
        return error("unsupported")
    op = request["operation"]
    secret = request["secret"]
    ref = secret["ref"]
    fixture = request["config"].get("fixture") is True
    key = "test-only" if fixture else os.environ.get("DEMO_PROVIDER_TOKEN")
    if not key:
        return error("denied")

    if fixture and op == "resolve":
        if ref == "expired":
            return {"value": "eA==", "expiresAt": expires(-60)}
        if ref == "malformed":
            return {"value": "not-base64!"}
        if ref == "oversize":
            return {"value": base64.b64encode(b"x" * 65537).decode()}
        if ref == "timeout":
            time.sleep(10)

    if ref != "token" or secret.get("field", "token") != "token":
        return error("not_found")
    if op == "check":
        return {"ok": True}

    # Derive demo credentials without handing the bootstrap key to the step.
    def sign(text):
        return hmac.digest(key.encode(), text.encode(), "sha256").hex()

    if op in ("resolve", "acquire"):
        nonce = secrets.token_hex(16) if op == "acquire" else "static"
        token = sign("token:" + nonce)
        result = {"value": base64.b64encode(token.encode()).decode(), "version": "v1"}
        if op == "acquire":
            result.update(lease=nonce + "." + sign("lease:" + nonce), expiresAt=expires(60))
        return result
    if op in ("renew", "revoke"):
        nonce, _, signature = request["lease"].partition(".")
        if not hmac.compare_digest(signature, sign("lease:" + nonce)):
            return error("denied")
        # A real service would extend or invalidate the lease in its store.
        return {"expiresAt": expires(120)} if op == "renew" else {"ok": True}
    return error("unsupported")


try:
    response = provide(json.load(sys.stdin))
except (KeyError, AttributeError, TypeError, ValueError):
    response = error("invalid")
json.dump(response, sys.stdout)
