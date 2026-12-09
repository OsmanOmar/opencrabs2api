"""Real Claude Code: persistent multi-turn session and isolated MCP tool server."""
import argparse
import json
import os
import pathlib
import queue
import subprocess
import sys
import threading
import time
import uuid

from claude_e2e import ROOT, Tap, tool_calls
from mcp_fixture import NAME


def run(args, case, key, run_root):
    folder = run_root / case
    folder.mkdir()
    wire = folder / "wire"
    wire.mkdir()
    nonce = "OC2_" + uuid.uuid4().hex
    second = "TURN2_" + uuid.uuid4().hex
    (folder / "first.txt").write_text(nonce, "utf-8")
    (folder / "second.txt").write_text(second, "utf-8")
    (folder / "mcp-secret.txt").write_text(nonce, "utf-8")
    tap = Tap(args.url, wire)
    threading.Thread(target=tap.serve_forever, daemon=True).start()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("ANTHROPIC", "CLAUDE"))}
    env.update(ANTHROPIC_BASE_URL=f"http://127.0.0.1:{tap.server_port}", ANTHROPIC_API_KEY=key,
               ANTHROPIC_AUTH_TOKEN=key, CLAUDE_CONFIG_DIR=str(folder / "claude-config"),
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1", API_TIMEOUT_MS="90000",
               CLAUDE_CODE_MAX_OUTPUT_TOKENS="4096")
    command = ["claude", "-p", "--bare", "--restricted", "--model", args.model,
               "--tools", "Read" if case == "multiturn" else ("ToolSearch" if case == "mcp_search" else ""), "--allowedTools", "Read" if case == "multiturn" else "ToolSearch,mcp__fixture",
               "--permission-mode", "dontAsk", "--no-session-persistence", "--output-format", "stream-json",
               "--input-format", "stream-json", "--verbose", "--include-partial-messages", "--strict-mcp-config"]
    payload = {"text": '中文🦀 "quote" C:\\tmp\\file\nline two', "id_string": "9007199254740993", "large_integer": 9007199254740993 if case == "mcp_precision" else 42,
               "items": [{"enabled": True, "tags": ["one", "two"]}], "optional": None}
    if case != "multiturn":
        if case == "mcp_search":
            env["ENABLE_TOOL_SEARCH"] = "true"
            payload["large_integer"] = 42
            # --bare sets CLAUDE_CODE_SIMPLE and omits ToolSearch in this build.
            # Restricted mode and the fresh config still isolate host settings.
            command.remove("--bare")
            command += ["--disable-slash-commands", "--settings", '{"disableAllHooks":true}']
        cfg = {"mcpServers": {"fixture": {"type": "stdio", "command": sys.executable, "args": [str(ROOT / "scripts" / "mcp_fixture.py"), str(folder)]}}}
        config_path = folder / "mcp.json"
        config_path.write_text(json.dumps(cfg), "utf-8")
        command += ["--mcp-config", str(config_path)]
        prompts = ["Call the fixture MCP tool " + NAME + " with operation fail, then recover from its intentional error by calling it with operation retry. Both calls must have exactly this payload (preserve each value literally): " + json.dumps(payload, ensure_ascii=False) + ". Return the secret nonce from its successful result. Do not use Read or other tools."]
        if case == "mcp_search":
            prompts[0] = "First use ToolSearch to discover the fixture tool. " + prompts[0].replace("Do not use Read or other tools.", "Only use ToolSearch and that MCP tool.")
    else:
        prompts = ["Use Read to read first.txt and return its exact content. Remember it for my next message.",
                   "Now use Read to read second.txt. Return both the first file's content from our previous turn and the second file's content. Do not reread first.txt."]
    events, result_events = [], []
    records = queue.Queue()
    start = time.monotonic()
    timed_out = False
    with (folder / "stderr.txt").open("w", encoding="utf-8") as err:
        process = subprocess.Popen(command, cwd=folder, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=err,
                                   encoding="utf-8", creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0)
        print(f"{case}: Claude Code PID {process.pid}", flush=True)
        def read_stdout():
            with (folder / "stdout.jsonl").open("w", encoding="utf-8") as out:
                for line in process.stdout:
                    out.write(line)
                    out.flush()
                    try: records.put(json.loads(line))
                    except ValueError: pass
            records.put(None)
        reader = threading.Thread(target=read_stdout, daemon=True)
        reader.start()
        try:
            for prompt in prompts:
                process.stdin.write(json.dumps({"type": "user", "message": {"role": "user", "content": prompt}}, ensure_ascii=False) + "\n")
                process.stdin.flush()
                while True:
                    item = records.get(timeout=max(0.1, args.timeout - (time.monotonic() - start)))
                    if item is None: raise RuntimeError("Claude exited before its result event")
                    events.append(item)
                    if item.get("type") == "result":
                        result_events.append(item)
                        break
            process.stdin.close()
            code = process.wait(timeout=15)
        except (queue.Empty, subprocess.TimeoutExpired):
            timed_out = True
            process.terminate()
            code = process.wait(timeout=15)
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=15)
            reader.join(timeout=5)
            tap.shutdown()
            tap.server_close()
    calls = tool_calls(events)
    answer = result_events[-1].get("result", "") if result_events else ""
    passed = code == 0 and len(result_events) == len(prompts) and all(not item.get("is_error", True) for item in result_events)
    details = {}
    if case == "multiturn":
        passed &= nonce in answer and second in answer and len(calls) == 2
        requests = []
        for f in sorted(wire.glob("*.request.json")):
            try: requests.append(json.loads(f.read_bytes()))
            except ValueError: pass
        details["thinking_in_history"] = any(block.get("type") == "thinking" for r in requests for m in r.get("messages", [])
            if isinstance(m.get("content"), list) for block in m["content"])
        details["user_turn_results"] = len(result_events)
        passed &= details["thinking_in_history"]
    else:
        received = [json.loads(line) for line in (folder / "mcp-calls.jsonl").read_text("utf-8").splitlines()] if (folder / "mcp-calls.jsonl").exists() else []
        details["operations"] = [r["arguments"].get("operation") for r in received]
        details["long_tool_name"] = any(len(c["name"]) > 64 for c in calls)
        details["exact_payload"] = bool(received) and all(r["arguments"].get("payload") == payload for r in received)
        details["client_integer_values"] = [r["arguments"].get("payload", {}).get("large_integer") for r in received]
        # JavaScript clients may round integers > 2^53. Keep this separate from
        # tool transport success; compare gateway wire output before attributing it.
        rest = {k: v for k, v in payload.items() if k != "large_integer"}
        details["other_fields_exact"] = bool(received) and all({k: v for k, v in r["arguments"].get("payload", {}).items() if k != "large_integer"} == rest for r in received)
        wire_inputs = []
        for file in sorted(wire.glob("*.response.txt")):
            fragments = {}
            for line in file.read_text("utf-8").splitlines():
                if not line.startswith("data:"): continue
                try: event = json.loads(line[5:])
                except ValueError: continue
                if event.get("type") == "content_block_delta" and event.get("delta", {}).get("type") == "input_json_delta":
                    index = event["index"]
                    fragments[index] = fragments.get(index, "") + event["delta"]["partial_json"]
            for raw in fragments.values():
                try: wire_inputs.append(json.loads(raw))
                except ValueError: pass
        details["gateway_wire_integer_values"] = [item.get("payload", {}).get("large_integer") for item in wire_inputs]
        details["tool_search_called"] = any(c["name"] == "ToolSearch" for c in calls)
        details["deferred_definition_sent"] = False
        for file in wire.glob("*.request.json"):
            try: request = json.loads(file.read_bytes())
            except ValueError: continue
            details["deferred_definition_sent"] |= any(t.get("defer_loading") for t in request.get("tools", []))
        operations = details["operations"]
        recovered = len(operations) >= 2 and operations[0] == "fail" and operations[-1] == "retry" and set(operations) <= {"fail", "retry"}
        passed &= nonce in answer and recovered and details["long_tool_name"] and details["other_fields_exact"]
        details["tool_transport_passed"] = bool(passed)
        passed &= details["exact_payload"]
        if case == "mcp_precision" and details["tool_transport_passed"] and not details["exact_payload"]:
            details["limitation"] = "Claude Code numeric serialization loses precision above 2^53; use a string schema for exact IDs"
        if case == "mcp_search":
            passed &= details["tool_search_called"] and details["deferred_definition_sent"]
    result = {"case": case, "passed": bool(passed), "exit_code": code, "timed_out": timed_out,
              "duration_seconds": round(time.monotonic() - start, 2), "tool_calls": [c["name"] for c in calls],
              "details": details, "result": answer, "evidence": str(folder)}
    (folder / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2), "utf-8")
    print(json.dumps(result, ensure_ascii=False), flush=True)
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--url", default="http://127.0.0.1:8088")
    parser.add_argument("--config", default=str(ROOT / "config.json"))
    parser.add_argument("--model", default="deepseek-v4.1-flash")
    parser.add_argument("--cases", default="multiturn,mcp")
    parser.add_argument("--timeout", type=int, default=240)
    args = parser.parse_args()
    key = os.environ.get("OPENCRABS2API_KEY") or json.loads(pathlib.Path(args.config).read_text("utf-8-sig"))["server_keys"][0]
    run_root = ROOT / ".research" / ("claude-advanced-" + time.strftime("%Y%m%d-%H%M%S"))
    run_root.mkdir(parents=True)
    results = [run(args, case, key, run_root) for case in args.cases.split(",")]
    (run_root / "summary.json").write_text(json.dumps(results, ensure_ascii=False, indent=2), "utf-8")
    return 0 if all(r["passed"] for r in results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
