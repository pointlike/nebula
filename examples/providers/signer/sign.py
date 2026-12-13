"""Use the operator's resource contract without knowing its secret provider."""
import hmac
import json
import os
import sys
from pathlib import Path

request = json.load(sys.stdin)
signer = json.loads(Path(os.environ["SIGNER"]).read_text())
if signer["type"] != "hmac.signer/v1":
    raise ValueError("unexpected signer type")
key = Path(signer["secrets"]["key"]).read_bytes()
message = signer["config"]["label"] + ":" + request["input"]
json.dump(hmac.digest(key, message.encode(), "sha256").hex(), sys.stdout)
