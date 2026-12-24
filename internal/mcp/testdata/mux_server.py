"""Test fixture: an MCP stdio server that answers several calls at once.

Each tools/call runs on its own thread, so answers come back in whatever order
the calls finish. Tools:

  hold     answers its `text` once a `free` call names the same text
  free     lets that hold go
  held     answers how many holds are waiting
  log      writes `text` to stderr, then behaves like hold
  crash    exits without answering
  cancels  answers the request ids of the notifications/cancelled received
"""

import json
import os
import sys
import threading

out = threading.Lock()
state = threading.Condition()
freed: set[str] = set()
holding: list[str] = []
cancelled: list[int] = []


def send(message: dict) -> None:
    with out:
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
        sys.stdout.flush()


def call(req_id: int, tool: str, text: str) -> None:
    if tool == "crash":
        os._exit(3)
    if tool == "log":
        print(text, file=sys.stderr, flush=True)
    if tool in ("hold", "log"):
        with state:
            holding.append(text)
            state.wait_for(lambda: text in freed)
            holding.remove(text)
    elif tool == "free":
        with state:
            freed.add(text)
            state.notify_all()
    elif tool == "held":
        with state:
            text = str(len(holding))
    elif tool == "cancels":
        with state:
            text = json.dumps(cancelled)
    send({"id": req_id, "result": {"content": [{"type": "text", "text": text}]}})


def main() -> None:
    for line in sys.stdin:
        request = json.loads(line)
        method, params = request.get("method"), request.get("params") or {}
        req_id = request.get("id")
        if method == "notifications/cancelled":
            with state:
                cancelled.append(params["requestId"])
        elif method == "tools/call":
            args = (
                req_id,
                params["name"],
                (params.get("arguments") or {}).get("text", ""),
            )
            threading.Thread(target=call, args=args, daemon=True).start()
        elif method == "tools/list":
            send(
                {
                    "id": req_id,
                    "result": {
                        "tools": [{"name": "hold", "inputSchema": {"type": "object"}}]
                    },
                }
            )
        elif req_id is not None:
            send(
                {
                    "id": req_id,
                    "result": {"protocolVersion": "2024-11-05", "capabilities": {}},
                }
            )


if __name__ == "__main__":
    main()
