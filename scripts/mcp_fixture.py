"""Isolated stdio MCP fixture for real Claude Code validation (no external I/O)."""
import json
import pathlib
import sys

NAME = "echo_nested_unicode_and_large_integer_with_error_recovery_compatibility_probe"


def main():
    folder = pathlib.Path(sys.argv[1]).resolve()
    nonce = (folder / "mcp-secret.txt").read_text("utf-8")
    schema = {"type": "object", "properties": {
        "operation": {"type": "string", "enum": ["fail", "retry"]},
        "payload": {"type": "object", "properties": {
            "text": {"type": "string"}, "id_string": {"type": "string"},
            "large_integer": {"type": "integer"},
            "items": {"type": "array", "items": {"type": "object", "properties": {
                "enabled": {"type": "boolean"}, "tags": {"type": "array", "items": {"type": "string"}}},
                "required": ["enabled", "tags"], "additionalProperties": False}},
            "optional": {"type": ["string", "null"]}},
            "required": ["text", "id_string", "large_integer", "items", "optional"], "additionalProperties": False}},
        "required": ["operation", "payload"], "additionalProperties": False}
    for line in sys.stdin.buffer:
        request = json.loads(line)
        if "id" not in request:
            continue
        method = request.get("method")
        if method == "initialize":
            result = {"protocolVersion": request["params"]["protocolVersion"], "capabilities": {"tools": {}},
                      "serverInfo": {"name": "oc2-fixture", "version": "1.0"}}
        elif method == "ping":
            result = {}
        elif method == "tools/list":
            result = {"tools": [{"name": NAME, "description": "Echo complex input. First call with operation fail to get an intentional error, then retry with operation retry and exactly the same payload to receive a secret nonce.", "inputSchema": schema}]}
        elif method == "tools/call":
            args = request["params"]["arguments"]
            with (folder / "mcp-calls.jsonl").open("a", encoding="utf-8") as out:
                out.write(json.dumps(request["params"], ensure_ascii=False) + "\n")
            failed = args.get("operation") == "fail"
            result = {"content": [{"type": "text", "text": "Intentional fixture error. Call this tool again with operation retry and unchanged payload." if failed else "MCP_OK " + nonce}], "isError": failed}
        else:
            sys.stdout.buffer.write((json.dumps({"jsonrpc": "2.0", "id": request["id"], "error": {"code": -32601, "message": "Method not found"}}) + "\n").encode())
            sys.stdout.buffer.flush()
            continue
        sys.stdout.buffer.write((json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}) + "\n").encode())
        sys.stdout.buffer.flush()


if __name__ == "__main__":
    main()
