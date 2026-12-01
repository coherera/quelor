"""Local stdio echo stub. Hold replies until the end-of-burst notification."""
import json
import sys

pending = []
for line in sys.stdin:
    msg = json.loads(line)
    if msg["method"] == "tools/call":
        with open(sys.argv[1], "a") as received:
            print(msg["id"], file=received)
        pending.append(msg)
    elif msg["method"] == "notifications/demo/release":
        for call in pending:
            text = call["params"]["arguments"]["text"]
            print(json.dumps({"jsonrpc": "2.0", "id": call["id"], "result": {
                "content": [{"type": "text", "text": text}]}}), flush=True)
        pending.clear()
