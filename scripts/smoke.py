"""Small real-upstream smoke test. Python 3.10+, no dependencies.

Uses the local API key from config.json without printing it. Sends six short
inference requests; a successful model list alone does not count as inference.
"""
import argparse
import json
import os
import pathlib
import sys
import urllib.error
import urllib.request


def answer_text(path, raw, stream):
    if not stream:
        body = json.loads(raw)
        if path.endswith("chat/completions"):
            return body["choices"][0]["message"].get("content") or ""
        if path.endswith("responses"):
            return "".join(part.get("text", "") for item in body.get("output", [])
                           for part in item.get("content", []))
        return "".join(part.get("text", "") for part in body.get("content", []))
    parts = []
    for line in raw.splitlines():
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if data == "[DONE]":
            continue
        item = json.loads(data)
        if item.get("error") or item.get("type") in ("error", "response.failed"):
            raise ValueError("upstream reported a streaming error")
        if path.endswith("chat/completions"):
            parts.extend(choice.get("delta", {}).get("content") or "" for choice in item.get("choices", []))
        elif path.endswith("responses") and item.get("type") == "response.output_text.delta":
            parts.append(item.get("delta", ""))
        elif path.endswith("messages") and item.get("type") == "content_block_delta":
            parts.append(item.get("delta", {}).get("text", ""))
    return "".join(parts)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", default="http://127.0.0.1:8088")
    parser.add_argument("--config", default="config.json")
    parser.add_argument("--timeout", type=int, default=310)
    args = parser.parse_args()
    config = json.loads(pathlib.Path(args.config).read_text(encoding="utf-8"))
    key = os.environ.get("OPENCRABS2API_KEY") or config["server_keys"][0]
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    results = []
    def request(path, body=None):
        req = urllib.request.Request(args.url.rstrip("/") + path,
            data=None if body is None else json.dumps(body).encode(),
            headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
        with opener.open(req, timeout=args.timeout) as response:
            return response.read().decode("utf-8")
    models = json.loads(request("/v1/models"))
    model = models["data"][0]["id"]
    print("Models:", model, flush=True)
    for stream in (False, True):
        prompt = "Reply with exactly OPENCRABS_OK."
        cases = [
            ("/v1/chat/completions", {"messages": [{"role": "user", "content": prompt}], "reasoning_effort": "none", "max_tokens": 128}, "[DONE]"),
            ("/v1/responses", {"input": prompt, "reasoning": {"effort": "none"}, "max_output_tokens": 128}, "response.completed"),
            ("/v1/messages", {"messages": [{"role": "user", "content": prompt}], "thinking": {"type": "disabled"}, "max_tokens": 128}, "message_stop"),
        ]
        for path, body, terminal in cases:
            body.update(model=model, stream=stream)
            label = path + (" SSE" if stream else " JSON")
            try:
                raw = request(path, body)
                if "OPENCRABS_OK" not in answer_text(path, raw, stream):
                    raise ValueError("response did not contain expected answer")
                if stream and terminal not in raw:
                    raise ValueError("stream missing terminal event")
                if not stream:
                    json.loads(raw)
                print("PASS", label, flush=True)
                results.append(True)
            except urllib.error.HTTPError as error:
                detail = error.read().decode("utf-8", errors="replace")
                print("FAIL", label, error.code, detail, flush=True)
                results.append(False)
            except Exception as error:
                print("FAIL", label, str(error), flush=True)
                results.append(False)
    return 0 if all(results) else 1


if __name__ == "__main__":
    sys.exit(main())
