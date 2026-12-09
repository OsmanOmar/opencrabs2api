"""Live forced Messages tool loop, Responses history loop, and count endpoint."""
import argparse
import json
import os
import pathlib
import time
import urllib.error
import urllib.request
import uuid

from claude_e2e import ROOT


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", default="http://127.0.0.1:8088")
    parser.add_argument("--config", default=str(ROOT / "config.json"))
    args = parser.parse_args()
    key = os.environ.get("OPENCRABS2API_KEY") or json.loads(pathlib.Path(args.config).read_text("utf-8-sig"))["server_keys"][0]
    root = ROOT / ".research" / ("protocol-probe-" + time.strftime("%Y%m%d-%H%M%S"))
    root.mkdir(parents=True)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    counter = 0
    def request(path, body):
        nonlocal counter
        counter += 1
        prefix = root / str(counter)
        raw = json.dumps(body, ensure_ascii=False).encode()
        prefix.with_suffix(".request.json").write_bytes(raw)
        req = urllib.request.Request(args.url + path, data=raw, headers={"Authorization": "Bearer " + key, "Content-Type": "application/json", "anthropic-version": "2023-06-01"})
        try:
            with opener.open(req, timeout=120) as response:
                status, raw = response.status, response.read()
        except urllib.error.HTTPError as error:
            status, raw = error.code, error.read()
        prefix.with_suffix(".response.json").write_bytes(raw)
        if status != 200: raise RuntimeError(f"HTTP {status}: " + raw.decode("utf-8", errors="replace")[:800])
        return json.loads(raw)
    model = "deepseek-v4.1-flash"
    schema = {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"], "additionalProperties": False}
    results = []
    for case in ["messages_forced_tool", "responses_tool_history", "count_tokens"]:
        try:
            nonce = "PROBE_" + uuid.uuid4().hex
            if case == "messages_forced_tool":
                body = {"model": model, "max_tokens": 512, "thinking": {"type": "disabled"}, "messages": [{"role": "user", "content": "Call echo with text hello."}],
                        "tools": [{"name": "echo", "input_schema": schema}], "tool_choice": {"type": "tool", "name": "echo", "disable_parallel_tool_use": True}}
                first = request("/v1/messages", body)
                calls = [b for b in first["content"] if b.get("type") == "tool_use"]
                assert len(calls) == 1 and calls[0]["name"] == "echo" and calls[0]["input"] == {"text": "hello"}
                body["tool_choice"] = {"type": "auto"}
                body["messages"] += [{"role": "assistant", "content": first["content"]}, {"role": "user", "content": [{"type": "tool_result", "tool_use_id": calls[0]["id"], "content": "Return this value to the user: " + nonce}]}]
                second = request("/v1/messages", body)
                assert nonce in "".join(b.get("text", "") for b in second["content"])
            elif case == "responses_tool_history":
                body = {"model": model, "input": "Call echo with text hello.", "max_output_tokens": 512, "reasoning": {"effort": "none"},
                        "tools": [{"type": "function", "name": "echo", "parameters": schema}], "tool_choice": {"type": "function", "name": "echo"}}
                first = request("/v1/responses", body)
                calls = [b for b in first["output"] if b.get("type") == "function_call"]
                assert len(calls) == 1 and calls[0]["name"] == "echo" and json.loads(calls[0]["arguments"]) == {"text": "hello"}
                body.update(previous_response_id=first["id"], tool_choice="auto", input=[{"type": "function_call_output", "call_id": calls[0]["call_id"], "output": "Return this value to the user: " + nonce}])
                second = request("/v1/responses", body)
                assert nonce in "".join(c.get("text", "") for b in second["output"] for c in b.get("content", []))
            else:
                result = request("/v1/messages/count_tokens", {"model": model, "messages": [{"role": "user", "content": "Hello"}]})
                assert isinstance(result.get("input_tokens"), int) and result["input_tokens"] > 0
            result = {"case": case, "passed": True}
        except Exception as error:
            result = {"case": case, "passed": False, "error": str(error)}
        results.append(result)
        print(json.dumps(result, ensure_ascii=False), flush=True)
    (root / "summary.json").write_text(json.dumps(results, indent=2, ensure_ascii=False), "utf-8")
    print("Evidence:", root)
    return 0 if all(r["passed"] for r in results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
