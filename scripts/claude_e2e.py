"""Real Claude Code end-to-end checks, with sanitized wire evidence.

Runs only in a newly created fixture directory; --bare/--restricted prevent
loading user hooks and confine file tools. Credentials are environment-only.
Each result is verified from tool events and filesystem outputs, not prose.
"""
import argparse
import contextlib
import http.client
import http.server
import json
import os
import pathlib
import struct
import subprocess
import sys
import threading
import time
import urllib.parse
import uuid
import zlib

ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.stdout.reconfigure(encoding="utf-8")


class Tap(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, url, evidence):
        self.target = urllib.parse.urlsplit(url)
        self.evidence = evidence
        self.counter = 0
        self.lock = threading.Lock()
        super().__init__(("127.0.0.1", 0), TapHandler)


class TapHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_HEAD(self):
        self.forward()

    def do_GET(self):
        self.forward()

    def do_POST(self):
        self.forward()

    def forward(self):
        with self.server.lock:
            self.server.counter += 1
            number = self.server.counter
        prefix = self.server.evidence / f"wire-{number:03}"
        body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        safe_headers = {k: v for k, v in self.headers.items()
                        if k.lower() not in ("authorization", "x-api-key", "cookie", "proxy-authorization")}
        prefix.with_suffix(".request.json").write_bytes(body)
        prefix.with_suffix(".metadata.json").write_text(json.dumps({"method": self.command, "path": self.path, "headers": safe_headers}, indent=2), encoding="utf-8")
        target = self.server.target
        cls = http.client.HTTPSConnection if target.scheme == "https" else http.client.HTTPConnection
        connection = cls(target.hostname, target.port, timeout=310)
        headers = {k: v for k, v in self.headers.items() if k.lower() not in ("host", "connection", "transfer-encoding")}
        try:
            connection.request(self.command, target.path.rstrip("/") + self.path, body=body, headers=headers)
            response = connection.getresponse()
            self.send_response(response.status)
            for name, value in response.getheaders():
                if name.lower() not in ("connection", "transfer-encoding", "content-length", "server", "date"):
                    self.send_header(name, value)
            self.send_header("Connection", "close")
            self.end_headers()
            prefix.with_suffix(".response-status.json").write_text(json.dumps({"status": response.status, "headers": dict(response.getheaders())}), encoding="utf-8")
            with prefix.with_suffix(".response.txt").open("wb") as out:
                while chunk := response.read1(65536):
                    out.write(chunk)
                    self.wfile.write(chunk)
                    self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            pass
        finally:
            self.close_connection = True
            connection.close()


def events_at(path):
    events = []
    for line in path.read_text("utf-8", errors="replace").splitlines():
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    return events


def tool_calls(events):
    return [block for item in events if item.get("type") == "assistant"
            for block in item.get("message", {}).get("content", []) if block.get("type") == "tool_use"]


def run_case(args, case, key, run_root):
    folder = run_root / case
    folder.mkdir()
    wire = folder / "wire"
    wire.mkdir()
    nonce = "OC2_" + uuid.uuid4().hex[:20]
    (folder / "fixture.txt").write_text(nonce, encoding="utf-8")
    tools = "Read"
    prompt = "Use the Read tool to read fixture.txt and reply with its exact content. You must call the tool."
    if case == "edit":
        tools = "Read,Edit,Bash"
        (folder / "calc.py").write_text("# Keep this comment unchanged.\ndef add(a, b):\n    return a - b\n", encoding="utf-8")
        (folder / "test_calc.py").write_text("import unittest\nfrom calc import add\nclass TestCalc(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(add(7, 5), 12)\n        self.assertEqual(add(-2, 3), 1)\n", encoding="utf-8")
        prompt = "Read calc.py and test_calc.py. Fix add using the Edit tool, preserve the comment and do not modify tests. Run python -m unittest -v with Bash. Finally use Edit (old_string empty) to create completed.txt containing EDIT_OK. Work only in this directory."
    elif case == "parallel":
        for name in ("one", "two", "three"):
            (folder / f"{name}.txt").write_text(name + "_" + nonce, encoding="utf-8")
        prompt = "Use three Read tool calls in parallel in a single response to read one.txt, two.txt and three.txt. Then report each file's exact content. Do not use any other tool."
    elif case == "error":
        prompt = "First use Read to read definitely-missing.txt. After the expected file-not-found error, use Read to read fixture.txt and report its exact content. This intentionally tests recovery from a tool error."
    elif case == "unicode":
        tools = "Read,Edit"
        content = '中文 / emoji 🦀 / quote " / backslash \\ / path C:\\tmp\\file\nline 2\n' + nonce
        (folder / "source.txt").write_bytes(content.encode("utf-8"))
        prompt = "Read source.txt, then use Edit with old_string empty to create copied.txt with exactly the same contents, preserving all Unicode, quotes, backslashes and newlines. There is no final newline in source.txt. Do not use a shell or omit anything."
    elif case == "image":
        def chunk(kind, data):
            return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
        # Large simple regions avoid requiring OCR or tiny visual details.
        pixels = b"".join(b"\0" + (b"\xff\0\0" * 128 if row < 128 else b"\0\0\xff" * 128) for row in range(256))
        png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 128, 256, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b"")
        (folder / "image.png").write_bytes(png)
        prompt = "Use Read to view image.png. Describe the top half and bottom half colors. Name them in English. Do not guess before seeing the image."
    elif case == "schema":
        prompt = "Use Read to read fixture.txt. Return its exact content as nonce and set verified to true, using the requested JSON output schema."
    env = {k: v for k, v in os.environ.items() if not k.startswith(("ANTHROPIC", "CLAUDE"))}
    tap = Tap(args.url, wire)
    thread = threading.Thread(target=tap.serve_forever, daemon=True)
    thread.start()
    env.update(ANTHROPIC_BASE_URL=f"http://127.0.0.1:{tap.server_port}", ANTHROPIC_API_KEY=key,
               ANTHROPIC_AUTH_TOKEN=key, CLAUDE_CONFIG_DIR=str(folder / "claude-config"),
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", API_TIMEOUT_MS="90000",
               CLAUDE_CODE_MAX_OUTPUT_TOKENS="4096")
    allowed = tools.split(",")
    if "Bash" in allowed:
        allowed.remove("Bash")
        allowed.append("Bash(python -m unittest*)")
    command = ["claude", "-p", prompt, "--bare", "--restricted", "--model", args.model,
               "--tools", tools, "--allowedTools", ",".join(allowed), "--permission-mode", "dontAsk",
               "--no-session-persistence", "--output-format", "stream-json", "--verbose",
               "--include-partial-messages", "--strict-mcp-config"]
    if args.effort:
        command += ["--effort", args.effort]
    if case == "schema":
        command += ["--json-schema", json.dumps({"type": "object", "properties": {"nonce": {"type": "string"}, "verified": {"type": "boolean"}}, "required": ["nonce", "verified"], "additionalProperties": False})]
    start = time.monotonic()
    timed_out = False
    with (folder / "stdout.jsonl").open("w", encoding="utf-8") as out, (folder / "stderr.txt").open("w", encoding="utf-8") as err:
        process = subprocess.Popen(command, cwd=folder, env=env, stdout=out, stderr=err,
                                   creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0)
        print(f"{case}: Claude Code PID {process.pid}", flush=True)
        try:
            code = process.wait(timeout=args.timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            process.terminate()
            code = process.wait(timeout=15)
    tap.shutdown()
    tap.server_close()
    events = events_at(folder / "stdout.jsonl")
    calls = tool_calls(events)
    final = next((item for item in reversed(events) if item.get("type") == "result"), {})
    answer = final.get("result", "")
    passed = code == 0 and not final.get("is_error", True) and bool(calls)
    if case == "read":
        passed &= nonce in answer and any(call["name"] == "Read" for call in calls)
    elif case == "image":
        passed &= "red" in answer.lower() and "blue" in answer.lower()
    elif case == "schema":
        passed &= final.get("structured_output") == {"nonce": nonce, "verified": True}
    elif case == "error":
        errors = [block for item in events if item.get("type") == "user" for block in item.get("message", {}).get("content", []) if block.get("type") == "tool_result" and block.get("is_error")]
        passed &= bool(errors) and nonce in answer and len(calls) >= 2
    elif case == "parallel":
        # Claude emits one assistant JSONL record per block, sharing message.id.
        batches = {}
        for item in events:
            if item.get("type") == "assistant":
                message = item.get("message", {})
                batches.setdefault(message.get("id"), set()).update(
                    block["id"] for block in message.get("content", []) if block.get("type") == "tool_use")
        passed &= max(map(len, batches.values()), default=0) >= 3 and all(name + "_" + nonce in answer for name in ("one", "two", "three"))
    elif case == "unicode":
        passed &= (folder / "copied.txt").is_file() and (folder / "copied.txt").read_bytes() == (folder / "source.txt").read_bytes()
    elif case == "edit":
        names = {call["name"] for call in calls}
        check = subprocess.run(["python", "-m", "unittest", "-v"], cwd=folder, capture_output=True, text=True)
        (folder / "independent-test.txt").write_text(check.stdout + check.stderr, encoding="utf-8")
        passed &= {"Read", "Edit", "Bash"}.issubset(names) and check.returncode == 0
        passed &= (folder / "completed.txt").is_file() and (folder / "completed.txt").read_text("utf-8").strip() == "EDIT_OK"
        passed &= (folder / "calc.py").read_text("utf-8").startswith("# Keep this comment unchanged.")
        passed &= (folder / "test_calc.py").read_text("utf-8") == "import unittest\nfrom calc import add\nclass TestCalc(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(add(7, 5), 12)\n        self.assertEqual(add(-2, 3), 1)\n"
    result = {"case": case, "passed": bool(passed), "exit_code": code, "timed_out": timed_out,
              "requested_effort": args.effort,
              "duration_seconds": round(time.monotonic() - start, 2), "tool_calls": [call["name"] for call in calls],
              "permission_denials": final.get("permission_denials", []), "result": answer, "evidence": str(folder)}
    if case == "schema": result["structured_output"] = final.get("structured_output")
    (folder / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print(json.dumps(result, ensure_ascii=False), flush=True)
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", default="http://127.0.0.1:8088")
    parser.add_argument("--config", default=str(ROOT / "config.json"))
    parser.add_argument("--model", default="deepseek-v4.1-flash")
    parser.add_argument("--effort", help="Explicit Claude Code effort level for this run")
    parser.add_argument("--cases", default="read,edit,parallel,error,unicode")
    parser.add_argument("--timeout", type=int, default=240)
    args = parser.parse_args()
    key = os.environ.get("OPENCRABS2API_KEY") or json.loads(pathlib.Path(args.config).read_text("utf-8-sig"))["server_keys"][0]
    run_root = ROOT / ".research" / ("claude-e2e-" + time.strftime("%Y%m%d-%H%M%S"))
    run_root.mkdir(parents=True)
    results = [run_case(args, case, key, run_root) for case in args.cases.split(",")]
    (run_root / "summary.json").write_text(json.dumps(results, ensure_ascii=False, indent=2), encoding="utf-8")
    print("Evidence:", run_root, flush=True)
    return 0 if all(result["passed"] for result in results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
