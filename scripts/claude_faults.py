"""Real Claude Code + local deterministic upstream: retry/error/tool safety checks.

These are controlled protocol checks, not claims about real model capability.
Only the fixture directory and short-lived gateway process are used.
"""
import argparse
import http.server
import json
import os
import pathlib
import socket
import subprocess
import threading
import time
import urllib.request

from claude_e2e import ROOT, Tap, events_at, tool_calls


class Upstream(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, case, folder):
        self.case, self.folder, self.calls = case, folder, 0
        self.bodies = []
        super().__init__(("127.0.0.1", 0), Handler)


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_): pass

    def json(self, status, body, headers=None):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        for k, v in (headers or {}).items(): self.send_header(k, v)
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.json(200, {"object": "list", "data": [{"id": "deepseek-v4.1-flash", "object": "model"}]})

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if "count_tokens" in self.path:
            self.json(200, {"input_tokens": 100})
            return
        server = self.server
        server.calls += 1
        server.bodies.append(request)
        n = server.calls
        if server.case == "no_retry" or (server.case == "retry_429" and n == 1):
            self.json(500 if server.case == "no_retry" else 429,
                      {"type": "error", "error": {"type": "api_error" if server.case == "no_retry" else "rate_limit_error", "message": "controlled retry probe"}},
                      {"x-should-retry": "false" if server.case == "no_retry" else "true", "retry-after-ms": "100"})
            return
        if server.case == "truncated_tool" and n > 1:
            self.json(400, {"type": "error", "error": {"type": "invalid_request_error", "message": "controlled probe complete"}}, {"x-should-retry": "false"})
            return
        message = {"type": "message_start", "message": {"id": "msg_fixture_" + str(n), "type": "message", "role": "assistant", "model": "deepseek-v4.1-flash", "content": [], "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 100, "output_tokens": 0}}}
        if server.case == "truncated_tool":
            args = json.dumps({"file_path": str(server.folder / "must-not-exist.txt"), "old_string": "", "new_string": "INVALID_TOOL_EXECUTED"})[:-1]
            block = {"type": "tool_use", "id": "toolu_bad", "name": "Edit", "input": {}}
            delta = {"type": "input_json_delta", "partial_json": args}
            stop = "tool_use"
        else:
            block = {"type": "text", "text": ""}
            delta = {"type": "text_delta", "text": "CONTROLLED_OK"}
            stop = "end_turn"
        events = [message, {"type": "content_block_start", "index": 0, "content_block": block},
                  {"type": "content_block_delta", "index": 0, "delta": delta},
                  {"type": "content_block_stop", "index": 0},
                  {"type": "message_delta", "delta": {"stop_reason": stop, "stop_sequence": None}, "usage": {"output_tokens": 10}},
                  {"type": "message_stop"}]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for event in events:
            self.wfile.write(("event: " + event["type"] + "\ndata: " + json.dumps(event) + "\n\n").encode())
            self.wfile.flush()


def run(args, case, run_root):
    folder = run_root / case
    folder.mkdir()
    wire = folder / "wire"
    wire.mkdir()
    upstream = Upstream(case, folder)
    threading.Thread(target=upstream.serve_forever, daemon=True).start()
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    key = "local-controlled-test-key-only"
    config = {"listen": f"127.0.0.1:{port}", "server_keys": [key], "base_url": f"http://127.0.0.1:{upstream.server_port}/v1",
              "data_dir": str(folder / "data"), "auto_install": False, "opencrabs_home": "", "protocol_mode": "native", "timeout_seconds": 60}
    config_path = folder / "gateway.json"
    config_path.write_text(json.dumps(config), "utf-8")
    gateway_env = {k: v for k, v in os.environ.items() if not k.startswith(("OPENCRABS", "ANTHROPIC", "CLAUDE"))}
    gateway_env["OPENCRABS_API_KEY"] = "controlled-upstream-token"
    flags = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0
    result = {}
    with (folder / "gateway.log").open("w", encoding="utf-8") as log:
        gateway = subprocess.Popen([args.binary, "-config", str(config_path)], cwd=folder, env=gateway_env,
                                   stdout=log, stderr=log, creationflags=flags)
        tap = Tap(f"http://127.0.0.1:{port}", wire)
        threading.Thread(target=tap.serve_forever, daemon=True).start()
        try:
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            for _ in range(100):
                try:
                    with opener.open(f"http://127.0.0.1:{port}/healthz", timeout=1): break
                except OSError: time.sleep(.05)
            env = {k: v for k, v in os.environ.items() if not k.startswith(("ANTHROPIC", "CLAUDE"))}
            env.update(ANTHROPIC_BASE_URL=f"http://127.0.0.1:{tap.server_port}", ANTHROPIC_API_KEY=key, ANTHROPIC_AUTH_TOKEN=key,
                       CLAUDE_CONFIG_DIR=str(folder / "claude-config"), CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", API_TIMEOUT_MS="15000")
            command = ["claude", "-p", "This is a controlled protocol test. Complete the requested tool call if any, then reply OK.", "--bare", "--restricted",
                       "--model", "deepseek-v4.1-flash", "--tools", "Edit", "--allowedTools", "Edit", "--permission-mode", "dontAsk",
                       "--strict-mcp-config", "--no-session-persistence", "--output-format", "stream-json", "--verbose", "--include-partial-messages"]
            timed_out = False
            start = time.monotonic()
            with (folder / "stdout.jsonl").open("w", encoding="utf-8") as out, (folder / "stderr.txt").open("w", encoding="utf-8") as err:
                process = subprocess.Popen(command, cwd=folder, env=env, stdout=out, stderr=err, creationflags=flags)
                print(f"{case}: Claude Code PID {process.pid}", flush=True)
                try: code = process.wait(timeout=60)
                except subprocess.TimeoutExpired:
                    timed_out = True
                    process.terminate()
                    code = process.wait(timeout=10)
            events = events_at(folder / "stdout.jsonl")
            calls = tool_calls(events)
            final = next((e for e in reversed(events) if e.get("type") == "result"), {})
            if case == "retry_429":
                passed = code == 0 and upstream.calls == 2 and "CONTROLLED_OK" in final.get("result", "")
            elif case == "no_retry":
                passed = bool(final.get("is_error")) and upstream.calls == 1
            else:
                response_text = "".join(f.read_text("utf-8") for f in wire.glob("*.response.txt"))
                passed = bool(final.get("is_error")) and not calls and not (folder / "must-not-exist.txt").exists()
                passed &= "invalid JSON object arguments" in response_text and "content_block_stop" not in response_text and "message_stop" not in response_text
            result = {"case": case, "passed": bool(passed) and not timed_out, "controlled_upstream": True, "exit_code": code, "timed_out": timed_out,
                      "upstream_calls": upstream.calls, "tool_calls": [c["name"] for c in calls], "duration_seconds": round(time.monotonic()-start,2), "evidence": str(folder)}
            (folder / "upstream-requests.json").write_text(json.dumps(upstream.bodies, ensure_ascii=False, indent=2), "utf-8")
        finally:
            gateway.terminate()
            gateway.wait(timeout=10)
            tap.shutdown()
            tap.server_close()
            upstream.shutdown()
            upstream.server_close()
    (folder / "result.json").write_text(json.dumps(result, indent=2), "utf-8")
    print(json.dumps(result), flush=True)
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default=str(ROOT / "opencrabs2api.exe"))
    args = parser.parse_args()
    args.binary = str(pathlib.Path(args.binary).resolve())
    run_root = ROOT / ".research" / ("claude-faults-" + time.strftime("%Y%m%d-%H%M%S"))
    run_root.mkdir(parents=True)
    results = [run(args, case, run_root) for case in ["retry_429", "no_retry", "truncated_tool"]]
    (run_root / "summary.json").write_text(json.dumps(results, indent=2), "utf-8")
    return 0 if all(r["passed"] for r in results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
