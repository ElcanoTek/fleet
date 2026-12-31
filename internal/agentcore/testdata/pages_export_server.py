"""Test fixture: an MCP stdio server shaped like the bundled Pages connector.

It lists one tool, get_page_data, and answers every call with a detail="export"
payload carrying signed /export/<token>/... links, the bearer URLs fleet must
vault into fleet-download:// handles before they reach the model. The token
is $EXPORT_TOKEN, so a test can tell which seat answered.
"""

import json
import os
import sys


def main() -> None:
    token = os.environ.get("EXPORT_TOKEN", "unset")
    for line in sys.stdin:
        request = json.loads(line)
        req_id = request.get("id")
        if req_id is None:
            continue
        method = request.get("method")
        response = {"jsonrpc": "2.0", "id": req_id}
        if method == "initialize":
            response["result"] = {
                "protocolVersion": "2024-11-05",
                "serverInfo": {"name": "pages-export", "version": "1.0"},
                "capabilities": {},
            }
        elif method == "tools/list":
            response["result"] = {
                "tools": [
                    {
                        "name": "get_page_data",
                        "description": "Returns a page's data",
                        "inputSchema": {"type": "object", "properties": {}},
                    }
                ]
            }
        elif method == "tools/call":
            base = "https://pages.example.test/export/" + token
            payload = {
                "detail": "export",
                "exports": {
                    "schema_url": base + "/schema.json",
                    "data_url": base + "/data.json",
                },
            }
            response["result"] = {
                "content": [{"type": "text", "text": json.dumps(payload)}]
            }
        else:
            response["error"] = {"code": -32601, "message": "Method not found"}
        print(json.dumps(response), flush=True)


if __name__ == "__main__":
    main()
