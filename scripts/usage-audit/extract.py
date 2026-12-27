"""Extract every agentbus usage from the sessiondex index into JSONL datasets.

Outputs (in <outdir>):
  calls.jsonl  one record per agentbus invocation (MCP tool or shell CLI)
  hooks.jsonl  one record per harness-injected [agentbus] context message,
               together with the assistant turn that followed it (stimulus -> response)
  sessions.jsonl  per-session counters

Usage: python extract.py <index.sqlite> [outdir]   (default outdir: /tmp/agentbus-audit)

Requires a sessiondex checkout: set SESSIONDEX_SRC to its `src` directory
(default /home/coder/sessiondex/src). Read-only against the index.
"""
from __future__ import annotations

import json
import os
import re
import sqlite3
import sys
from datetime import datetime, timezone

sys.path.insert(0, os.environ.get("SESSIONDEX_SRC", "/home/coder/sessiondex/src"))
from sessiondex import exporter  # noqa: E402
from sessiondex.config import load_config  # noqa: E402
from sessiondex.index import Index  # noqa: E402

CLI_RE = re.compile(r"(?:^|[;&|(`$\s])agentbus\s+([a-z][a-z-]*)?")
CALL_OUT_CLIP = 6000
HOOK_TEXT_CLIP = 5000
ASSISTANT_CLIP = 1500


def clip(s, n):
    if s is None:
        return ""
    return s if len(s) <= n else s[:n] + f"\n…[clipped {len(s) - n} chars]"


def iso(ms):
    return datetime.fromtimestamp((ms or 0) / 1000, tz=timezone.utc).isoformat(timespec="seconds") if ms else ""


def classify_hook(text: str) -> str:
    """Which hook produced this injected [agentbus] block."""
    if "peer message" in text and "other agent, not the user" in text:
        return "delivery"
    if "message (human user via bus)" in text or "(peer agents + human user)" in text:
        return "delivery"
    if "You are '" in text and "on a local bus" in text:
        return "join"
    if "identity: you are" in text:
        return "compact_refresher"
    if "[agentbus] overlap:" in text:
        return "overlap"
    if "while you were idle" in text or "URGENT" in text[:200]:
        return "stop_wake"
    if "daemon is not running" in text:
        return "autostart_hint"
    return "other"


def tool_cmd(inp) -> str:
    if isinstance(inp, dict):
        for k in ("command", "cmd", "script", "input"):
            v = inp.get(k)
            if isinstance(v, str):
                return v
        return json.dumps(inp, ensure_ascii=False)
    return str(inp or "")


def main() -> None:
    db, outdir = sys.argv[1], (sys.argv[2] if len(sys.argv) > 2 else "/tmp/agentbus-audit")
    os.makedirs(outdir, exist_ok=True)
    con = sqlite3.connect(f"file:{db}?mode=ro", uri=True)
    con.row_factory = sqlite3.Row
    rows = con.execute(
        """
        select distinct s.id, s.agent, s.session_id, s.title, s.cwd, s.msg_count, s.first_ts, s.last_ts, s.subagent
        from sessions s
        where s.id in (
            select m.session_rowid from messages m join message_tools mt on mt.message_id = m.id
            where mt.tool_name like 'agentbus_%'
            union
            select m.session_rowid from messages m where m.tools like '%agentbus%'
            union
            select m.session_rowid from messages m where m.role = 'user' and m.text like '%[agentbus]%'
        )
        order by s.agent, s.first_ts
        """
    ).fetchall()
    cfg = load_config()
    idx = Index(cfg.index_path)
    n_calls = n_hooks = 0
    skipped = 0
    with open(os.path.join(outdir, "calls.jsonl"), "w", encoding="utf-8") as fc, \
         open(os.path.join(outdir, "hooks.jsonl"), "w", encoding="utf-8") as fh, \
         open(os.path.join(outdir, "sessions.jsonl"), "w", encoding="utf-8") as fs:
        for r in rows:
            try:
                data = exporter.extract_session(
                    idx, r["agent"], r["session_id"],
                    parts="text,tools,tool_inputs,tool_outputs",
                    strip_reminders=False, skip_empty=False, cfg=cfg,
                )
            except Exception as exc:  # noqa: BLE001
                print("ERR", r["agent"], r["session_id"], exc, file=sys.stderr)
                skipped += 1
                continue
            if data is None:
                skipped += 1
                continue
            msgs = data["messages"]
            sess_calls = sess_hooks = 0
            sess_models = set()
            for i, msg in enumerate(msgs):
                base = {
                    "agent": r["agent"], "session_id": r["session_id"], "title": r["title"],
                    "cwd": r["cwd"], "subagent": bool(r["subagent"]),
                    "msg_index": msg["index"], "msg_id": msg.get("msg_id"), "ts": msg.get("ts"),
                    "model": msg.get("model") or "",
                }
                if msg.get("model"):
                    sess_models.add(msg["model"])
                # --- tool calls -------------------------------------------------
                if msg.get("role") == "assistant":
                    for t in msg.get("tools") or []:
                        name = t.get("name") or ""
                        inp = t.get("input")
                        is_mcp = name.startswith("agentbus_") or "agentbus" in name.lower() and "mcp" in name.lower()
                        cmd = ""
                        if not is_mcp:
                            cmd = tool_cmd(inp)
                            if not CLI_RE.search(cmd):
                                continue
                        n_calls += 1
                        sess_calls += 1
                        rec = dict(base)
                        rec.update({
                            "call_no": n_calls,
                            "channel": "mcp" if is_mcp else "cli",
                            "tool": name,
                            "input": inp if is_mcp else {"command": cmd},
                            "output": clip(t.get("output") or "", CALL_OUT_CLIP),
                            "output_len": len(t.get("output") or ""),
                            "output_truncated_by_index": bool(t.get("output_truncated")),
                            "is_error": bool(t.get("is_error")),
                            "assistant_text": clip(msg.get("text") or "", ASSISTANT_CLIP),
                            "other_tools_same_msg": [
                                (x.get("name"), clip(tool_cmd(x.get("input")), 200))
                                for x in (msg.get("tools") or []) if x is not t
                            ][:12],
                        })
                        fc.write(json.dumps(rec, ensure_ascii=False) + "\n")
                # --- hook-injected context ---------------------------------------
                if msg.get("role") == "user" and "[agentbus]" in (msg.get("text") or ""):
                    n_hooks += 1
                    sess_hooks += 1
                    text = msg.get("text") or ""
                    # the assistant turn that follows
                    nxt = None
                    for j in range(i + 1, min(i + 4, len(msgs))):
                        if msgs[j].get("role") == "assistant":
                            nxt = msgs[j]
                            break
                    rec = dict(base)
                    rec.update({
                        "hook_no": n_hooks,
                        "kind": classify_hook(text),
                        "text": clip(text, HOOK_TEXT_CLIP),
                        "text_len": len(text),
                        "next_assistant_text": clip((nxt or {}).get("text") or "", 1200) if nxt else "",
                        "next_tools": [
                            [x.get("name"), clip(tool_cmd(x.get("input")), 400),
                             clip(x.get("output") or "", 300), bool(x.get("is_error"))]
                            for x in ((nxt or {}).get("tools") or [])
                        ][:15] if nxt else [],
                        "user_text_before_hook": clip(text.split("[agentbus]")[0], 400),
                    })
                    fh.write(json.dumps(rec, ensure_ascii=False) + "\n")
            fs.write(json.dumps({
                "agent": r["agent"], "session_id": r["session_id"], "title": r["title"], "cwd": r["cwd"],
                "msg_count": r["msg_count"], "first_ts": iso(r["first_ts"]), "last_ts": iso(r["last_ts"]),
                "calls": sess_calls, "hooks": sess_hooks, "models": sorted(sess_models),
                "subagent": bool(r["subagent"]),
            }, ensure_ascii=False) + "\n")
            print(f"{r['agent']:12} {r['session_id'][:40]:40} msgs={r['msg_count']:5} calls={sess_calls:4} hooks={sess_hooks:4}", file=sys.stderr)
    idx.close()
    print("calls:", n_calls, "hooks:", n_hooks, "skipped:", skipped, file=sys.stderr)


if __name__ == "__main__":
    main()
