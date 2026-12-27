"""Parse agentbus CLI invocations out of shell commands and normalise outcomes.

Usage: import from analyze.py, or run directly for a per-command summary.
"""
from __future__ import annotations

import json
import os
import re
import shlex
import sys
from collections import Counter, defaultdict

KNOWN = set("""serve stop status hook register who peers state announce send receipt ask reply notify
primer mcp inbox prune leave log doctor config service setup version help""".split())
COORD = set("who peers announce send receipt ask reply notify inbox state".split())
SHELL_TOOLS = {"bash", "shell", "terminal", "run_command", "bash_tool", "shell_command", "execute_command",
               "command", "run_command_async", "run"}
ADMIN = set("serve stop status hook register primer mcp prune leave log doctor config service setup version help".split())

SUB_RE = re.compile(r"(?:^|[;&|(`$\s])agentbus(?=\s)(?![-\w])")
TERMINATORS = set(";&|`\n)")


def tool_cmd(inp) -> str:
    if isinstance(inp, dict):
        for k in ("command", "CommandLine", "cmd", "script"):
            v = inp.get(k)
            if isinstance(v, str):
                return _unwrap(v)
        return ""
    if isinstance(inp, str):
        return _unwrap(inp)
    return ""


def _unwrap(cmd: str) -> str:
    """Antigravity's run_command takes a JSON blob; the real command line is CommandLine."""
    s = cmd.strip()
    if s.startswith("{") and "CommandLine" in s:
        try:
            obj = json.loads(s)
            if isinstance(obj, dict) and isinstance(obj.get("CommandLine"), str):
                return obj["CommandLine"]
        except ValueError:
            return cmd
    return cmd


def split_invocations(cmd: str):
    """Yield (sub, argv) for every `agentbus ...` segment in a shell command."""
    out = []
    for m in SUB_RE.finditer(cmd):
        i = m.end()
        buf = []
        quote = None
        while i < len(cmd):
            ch = cmd[i]
            if quote:
                buf.append(ch)
                if ch == quote:
                    quote = None
                i += 1
                continue
            if ch in "\"'":
                quote = ch
                buf.append(ch)
            elif ch in TERMINATORS:
                break
            else:
                buf.append(ch)
            i += 1
        seg = "".join(buf).strip()
        if not seg:
            continue
        try:
            argv = shlex.split(seg)
        except ValueError:
            argv = seg.split()
        sub = argv[0] if argv and re.fullmatch(r"[a-z][a-z-]*", argv[0]) else None
        out.append((sub, argv, seg))
    return out


def classify_outcome(output: str, sub: str, argv: list[str]) -> tuple[str, str]:
    """Return (outcome, detail). outcome in ok | error | soft."""
    lines = [ln.strip() for ln in output.splitlines()]
    err_lines = [ln for ln in lines if ln.startswith("agentbus: ")]
    if err_lines:
        e = err_lines[0][len("agentbus: "):]
        if e.startswith("unknown session: no live session"):
            return "error", "UNKNOWN_TARGET"
        if e.startswith("ambiguous target"):
            return "error", "AMBIGUOUS_TARGET"
        if e.startswith("no recent peer message"):
            return "error", "NO_PEER_TO_REPLY"
        if e.startswith("no agent session detected"):
            return "error", "NO_SESSION_IDENTITY"
        if e.startswith("bad flags") or "flag provided but not defined" in e or "not defined" in e:
            return "error", "BAD_FLAG"
        if e.startswith("usage:"):
            return "error", "USAGE"
        if e.startswith("message must not start"):
            return "error", "BODY_DASHDASH"
        if "body must be" in e:
            return "error", "BODY_SIZE"
        if "msgs/min" in e:
            return "error", "RATE_LIMIT"
        if e.startswith("unknown command"):
            return "error", "UNKNOWN_COMMAND"
        if "kind must be" in e:
            return "error", "BAD_KIND"
        if e.startswith("--wait"):
            return "error", "BAD_WAIT"
        if "daemon" in e and "not running" in e:
            return "error", "DAEMON_DOWN"
        if "no delivery receipt" in e:
            return "error", "NO_RECEIPT"
        if "over " in e:
            return "error", "RATE_LIMIT"
        return "error", "OTHER:" + e[:60]
    body = "\n".join(lines)
    if re.search(r"no reply from .* within \d+s", body):
        return "soft", "ASK_TIMEOUT"
    if "no matching sessions" in body or "no matching peer" in body or "no matching working" in body:
        return "soft", "NO_MATCH"
    if "no session is working right now" in body or "no parallel session working" in body:
        return "soft", "NOBODY_WORKING"
    if re.search(r"queued for 0 session", body) or "delivered to 0 session" in body:
        return "soft", "BROADCAST_ZERO"
    if "in other repos skipped" in body:
        return "soft", "SCOPED_SKIPPED"
    if "identical message sent moments ago" in body:
        return "soft", "DUP_SUPPRESSED"
    if "no new messages" in body or "no messages yet" in body:
        return "soft", "INBOX_EMPTY"
    if "was taken" in body:
        return "soft", "RENAMED"
    if "no live agent sessions" in body:
        return "soft", "NOBODY_ALIVE"
    if "no messages yet" in body:
        return "soft", "LOG_EMPTY"
    if "Command running in background" in body:
        return "soft", "BACKGROUND"
    return "ok", ""


def flags_of(argv: list[str]) -> dict:
    """Flags (and their values) from an argv; positional separately."""
    flags: dict[str, str | bool] = {}
    pos = []
    i = 1
    while i < len(argv):
        a = argv[i]
        if a.startswith("-") and a != "-" and not a.startswith("---"):
            if "=" in a:
                k, v = a.lstrip("-").split("=", 1)
                flags[k] = v
            elif a in ("--session", "--from", "--kind", "--type", "--reply-to", "--wait", "--to", "--sid", "--repo",
                       "--title", "--agent", "--find", "--q", "--cwd", "--name", "--idle", "--n", "--home", "--config",
                       "--web-host", "--web-port", "--pid", "--pid-start"):
                flags[a.lstrip("-")] = argv[i + 1] if i + 1 < len(argv) else ""
                i += 1
            else:
                flags[a.lstrip("-")] = True
        else:
            pos.append(a)
        i += 1
    return {"flags": flags, "pos": pos}


def target_form(t: str) -> str:
    tl = t.lower()
    if tl in ("all", "#all"):
        return "all"
    if tl in ("user", "user-web"):
        return "human"
    if tl.startswith("sid:"):
        return "sid:"
    if tl.startswith("title:"):
        return "title:"
    if tl.startswith("repo:"):
        return "repo:"
    if "/" in t and not t.startswith("/") and not t.startswith("~"):
        return "parent/child"
    if re.fullmatch(r"[0-9a-f]{4,}", tl):
        return "sid-prefix"
    if re.fullmatch(r"[a-z]+-[a-z]+(-\w+)?", tl):
        return "name"
    if "/" in t:
        return "path?"
    return "other"


def load_calls(path=os.environ.get("AGENTBUS_AUDIT_DIR", "/tmp/agentbus-audit") + "/calls.jsonl"):
    rows = []
    for line in open(path, encoding="utf-8"):
        rows.append(json.loads(line))
    return rows


def parse_calls(rows):
    """One record per agentbus invocation."""
    recs = []
    for c in rows:
        if c["channel"] == "mcp":
            r = dict(c)
            r["sub"] = c["tool"].replace("agentbus_", "")
            r["argv"] = None
            r["flags"] = {k: v for k, v in (c["input"] or {}).items()}
            r["pos"] = []
            r["n_inv"] = 1
            r["inv_idx"] = 0
            r["cwd_is_agentbus_repo"] = "agentbus" in (c.get("cwd") or "")
            out, det = classify_outcome(c["output"], r["sub"], [])
            if c["is_error"] or '"error"' in c["output"][:200] or c["output"].startswith("Error"):
                out, det = "error", "MCP:" + c["output"][:80].replace("\n", " ")
            r["outcome"], r["detail"] = out, det
            r["dev"] = r["cwd_is_agentbus_repo"]
            recs.append(r)
            continue
        if (c["tool"] or "").lower() not in SHELL_TOOLS:
            continue
        cmd = tool_cmd(c["input"])
        invs = split_invocations(cmd)
        if not invs:
            continue
        for idx, (sub, argv, seg) in enumerate(invs):
            if sub not in KNOWN:
                continue
            r = dict(c)
            r["sub"] = sub
            r["argv"] = argv
            fo = flags_of(argv)
            r["flags"] = fo["flags"]
            r["pos"] = fo["pos"]
            r["seg"] = seg
            r["n_inv"] = len(invs)
            r["inv_idx"] = idx
            r["cmd"] = cmd
            r["cwd_is_agentbus_repo"] = "agentbus" in (c.get("cwd") or "")
            out, det = classify_outcome(c["output"], sub, argv)
            # if several invocations share one output, attribute the first error only to the first failing segment heuristically
            if out == "ok" and c["is_error"] and len(invs) == 1:
                out, det = "error", "HARNESS_ERROR:" + c["output"][:80].replace("\n", " ")
            r["outcome"], r["detail"] = out, det
            r["dev"] = r["cwd_is_agentbus_repo"] or sub in ADMIN
            recs.append(r)
    # order by session + message index
    recs.sort(key=lambda r: (r["agent"], r["session_id"], r["msg_index"], r["inv_idx"]))
    return recs


if __name__ == "__main__":
    recs = parse_calls(load_calls())
    print("invocations:", len(recs))
    by = Counter((r["agent"], r["channel"], r["sub"]) for r in recs)
    for k, v in sorted(by.items(), key=lambda x: (x[0][0], -x[1])):
        print(f"  {k[0]:12} {k[1]:4} {k[2]:10} {v}")
    print("outcomes:", Counter((r["outcome"], r["detail"]) for r in recs).most_common(40))
