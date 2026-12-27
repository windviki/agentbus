"""Quantify agentbus usage patterns from the datasets extract.py produced.

Usage: python analyze.py [section ...]      (A..L; default: all)
Reads calls.jsonl / hooks.jsonl from $AGENTBUS_AUDIT_DIR (default /tmp/agentbus-audit).
"""
from __future__ import annotations

import collections
import json
import os
import re
import statistics
import sys
from datetime import datetime

sys.path.insert(0, __file__.rsplit("/", 1)[0])
from abparse import COORD, KNOWN, load_calls, parse_calls, target_form  # noqa: E402

recs = parse_calls(load_calls())
for r in recs:
    if r["detail"].startswith("HARNESS_ERROR") and "[agentbus]" in r["output"]:
        r["outcome"], r["detail"] = "ok", ""
    if r["detail"].startswith("OTHER:unknown session"):
        r["detail"] = "SELF_UNREGISTERED"
    if r["detail"].startswith("OTHER:unknown op"):
        r["detail"] = "DAEMON_VERSION_DRIFT"
    if r["detail"].startswith("OTHER:daemon still running"):
        r["detail"] = "STOP_TIMEOUT"
coord = [r for r in recs if r["sub"] in COORD]
usage = [r for r in coord if not r["dev"]]
dev = [r for r in recs if r["dev"]]
by_sess = collections.defaultdict(list)
for r in recs:
    by_sess[(r["agent"], r["session_id"])].append(r)


def pct(xs, p):
    if not xs:
        return None
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(len(xs) * p))]


def ts(r):
    return datetime.fromisoformat(r["ts"]) if r.get("ts") else None


def one(r, n=150):
    cmd = r.get("seg") or json.dumps(r["input"], ensure_ascii=False)
    return cmd[:n].replace("\n", "⏎")


sections = sys.argv[1:] or list("ABCDEFGHIJKL")

if "A" in sections:
    print("=" * 78)
    print("A. VOLUME (coordination commands only: who/peers/announce/send/ask/reply/notify/inbox/receipt/state)")
    print("=" * 78)
    print("sessions with any agentbus invocation:", len(by_sess))
    su = {(r["agent"], r["session_id"]) for r in usage}
    print("sessions using coordination commands outside the agentbus repo:", len(su),
          sorted(collections.Counter(a for a, _ in su).items()))
    print("coordination invocations (non-dev):", len(usage), "| dev/admin invocations:", len(dev))
    ag = collections.Counter((r["agent"], r["channel"]) for r in usage)
    print("by agent/channel:", sorted(ag.items()))
    for a in sorted({r["agent"] for r in usage}):
        cs = collections.Counter(r["sub"] for r in usage if r["agent"] == a)
        tot = sum(cs.values())
        print(f"  {a:12} n={tot:4}  " + "  ".join(f"{k}={v}({v * 100 // tot}%)" for k, v in cs.most_common()))
    print("by month:", sorted(collections.Counter(r["ts"][:7] for r in usage).items()))
    print("per-session call count: p50=%s p90=%s max=%s" % (
        pct([len(v) for v in by_sess.values()], .5), pct([len(v) for v in by_sess.values()], .9), max(len(v) for v in by_sess.values())))

if "B" in sections:
    print("\n" + "=" * 78)
    print("B. OUTCOMES per command (coordination, non-dev)")
    print("=" * 78)
    for sub in ["who", "peers", "announce", "send", "notify", "ask", "reply", "inbox", "receipt", "state"]:
        xs = [r for r in usage if r["sub"] == sub]
        if not xs:
            continue
        oc = collections.Counter((r["outcome"], r["detail"]) for r in xs)
        print(f"{sub:9} n={len(xs):4}  " + "  ".join(f"{k[0]}/{k[1] or '-'}={v}" for k, v in oc.most_common()))
    print("\n  outcomes by month (errors only):")
    for mth in sorted({r["ts"][:7] for r in usage}):
        xs = [r for r in usage if r["ts"][:7] == mth]
        e = [r for r in xs if r["outcome"] == "error"]
        print(f"   {mth}: calls={len(xs):4} errors={len(e):3} ({len(e) * 100 // max(1, len(xs))}%)  "
              + "  ".join(f"{k}={v}" for k, v in collections.Counter(r['detail'] for r in e).most_common(6)))
    print("\n  outcomes by agent (errors only):")
    for a in sorted({r["agent"] for r in usage}):
        xs = [r for r in usage if r["agent"] == a]
        e = [r for r in xs if r["outcome"] == "error"]
        print(f"   {a:12}: calls={len(xs):4} errors={len(e):3}  "
              + "  ".join(f"{k}={v}" for k, v in collections.Counter(r['detail'] for r in e).most_common(6)))

if "C" in sections:
    print("\n" + "=" * 78)
    print("C. ERROR CATALOG (all invocations incl. dev) with examples")
    print("=" * 78)
    errs = [r for r in recs if r["outcome"] == "error"]
    cat = collections.defaultdict(list)
    for r in errs:
        cat[r["detail"]].append(r)
    for k, xs in sorted(cat.items(), key=lambda kv: -len(kv[1])):
        byag = collections.Counter(r["agent"] for r in xs)
        bysub = collections.Counter(r["sub"] for r in xs)
        print(f"\n--- {k}  n={len(xs)}  agents={dict(byag)}  cmds={dict(bysub)}")
        for r in xs[:4]:
            errln = next((ln for ln in r["output"].splitlines() if ln.startswith("agentbus: ")), r["output"][:200])
            print(f"   #{r['call_no']} [{r['agent']} {r['ts'][:10]}] {'DEV' if r['dev'] else 'USE'}  {one(r, 170)}")
            print(f"        -> {errln.strip()[:230]}")

if "D" in sections:
    print("\n" + "=" * 78)
    print("D. WHAT HAPPENS AFTER AN ERROR / SOFT MISS (next invocation in same session within 10 min)")
    print("=" * 78)
    nxt_cat = collections.defaultdict(collections.Counter)
    examples = collections.defaultdict(list)
    for key, rs in by_sess.items():
        rs = sorted(rs, key=lambda r: (r["msg_index"], r["inv_idx"]))
        for i, r in enumerate(rs):
            if r["outcome"] == "ok" or r["dev"]:
                continue
            nxt = None
            for s in rs[i + 1:]:
                if s is r:
                    continue
                t0, t1 = ts(r), ts(s)
                if t0 and t1 and (t1 - t0).total_seconds() > 600:
                    break
                if s["msg_index"] == r["msg_index"]:
                    continue
                nxt = s
                break
            if nxt is None:
                lab = "GAVE_UP"
            elif nxt["sub"] == r["sub"]:
                same = (nxt.get("seg") == r.get("seg"))
                lab = "RETRY_SAME" if same else "RETRY_CHANGED"
            elif nxt["sub"] in ("who", "peers"):
                lab = f"LOOKUP_{nxt['sub']}"
            else:
                lab = f"SWITCH_{nxt['sub']}"
            nxt_cat[r["detail"]][lab] += 1
            if len(examples[(r["detail"], lab)]) < 3:
                examples[(r["detail"], lab)].append((r, nxt))
    for k, c in sorted(nxt_cat.items(), key=lambda kv: -sum(kv[1].values())):
        print(f"  {k:22} total={sum(c.values()):3}  " + "  ".join(f"{a}={b}" for a, b in c.most_common()))
    print("\n  examples of RETRY_CHANGED (before -> after):")
    n = 0
    for (det, lab), xs in examples.items():
        if lab != "RETRY_CHANGED":
            continue
        for r, s in xs[:2]:
            print(f"   [{det}] {one(r, 110)}")
            print(f"       ->  {one(s, 110)}")
            n += 1
            if n > 24:
                break
        if n > 24:
            break
    print("\n  examples of GAVE_UP / LOOKUP:")
    n = 0
    for (det, lab), xs in examples.items():
        if lab not in ("GAVE_UP",) and not lab.startswith("LOOKUP"):
            continue
        for r, s in xs[:1]:
            print(f"   [{det} -> {lab}] {one(r, 120)}")
            if s is not None:
                print(f"       ->  {one(s, 120)}")
            n += 1
        if n > 16:
            break

if "E" in sections:
    print("\n" + "=" * 78)
    print("E. REPEATED / CHAINED CALLS (coordination, non-dev)")
    print("=" * 78)
    DISC = ("who", "peers", "inbox", "status", "log")
    chains = []
    for key, rs in by_sess.items():
        rs = sorted((r for r in rs if not r["dev"]), key=lambda r: (r["msg_index"], r["inv_idx"]))
        cur = []
        for r in rs:
            if r["sub"] not in DISC:
                continue
            if cur and ts(r) and ts(cur[-1]) and (ts(r) - ts(cur[-1])).total_seconds() > 300:
                chains.append(cur)
                cur = []
            cur.append(r)
        if cur:
            chains.append(cur)
    lens = [len(c) for c in chains]
    print("discovery chains (who/peers/inbox/status/log within 5 min):", len(chains),
          "len dist:", sorted(collections.Counter(min(l, 8) for l in lens).items()))
    print("calls in chains of len>=2:", sum(l for l in lens if l >= 2), "/", sum(lens))
    big = sorted(chains, key=len, reverse=True)[:10]
    for ch in big:
        print(f"  [{ch[0]['agent']}] n={len(ch)} :: " + " | ".join(f"{r['sub']}{' ' + ' '.join(k for k in r['flags']) if r['flags'] else ''}" for r in ch))
    # identical consecutive
    idn = 0
    tot = 0
    idn_ex = []
    for key, rs in by_sess.items():
        rs = sorted((r for r in rs if not r["dev"]), key=lambda r: (r["msg_index"], r["inv_idx"]))
        for a, b in zip(rs, rs[1:]):
            if a["sub"] in DISC and b["sub"] in DISC:
                tot += 1
                if a.get("seg") == b.get("seg") and ts(a) and ts(b) and (ts(b) - ts(a)).total_seconds() <= 300:
                    idn += 1
                    if len(idn_ex) < 6:
                        idn_ex.append((a, b))
    print(f"identical discovery call repeated within 5 min: {idn}/{tot}")
    for a, b in idn_ex:
        print(f"   [{a['agent']}] {one(a, 90)}  (dt={int((ts(b) - ts(a)).total_seconds())}s)")
    # announce per session
    an = collections.defaultdict(list)
    for r in usage:
        if r["sub"] == "announce":
            an[(r["agent"], r["session_id"])].append(r)
    cnts = sorted(len(v) for v in an.values())
    print(f"\nannounce: sessions={len(cnts)} p50={pct(cnts, .5)} p90={pct(cnts, .9)} max={max(cnts) if cnts else 0}")
    rep = 0
    for v in an.values():
        segs = [x.get("seg") for x in v]
        rep += sum(1 for a, b in zip(segs, segs[1:]) if a == b)
    print("announce identical re-announce (consecutive):", rep)
    lens_a = [len(" ".join(r["pos"][1:])) for r in usage if r["sub"] == "announce" and r["pos"][1:]]
    if lens_a:
        print("announce status length: p50=%d p90=%d max=%d" % (pct(lens_a, .5), pct(lens_a, .9), max(lens_a)))
        print("announce >200 chars:", sum(1 for l in lens_a if l > 200), "/", len(lens_a))

if "F" in sections:
    print("\n" + "=" * 78)
    print("F. FLAGS / PARAMS (coordination, non-dev)")
    print("=" * 78)
    for sub in ["who", "peers", "send", "notify", "ask", "reply", "inbox", "announce"]:
        xs = [r for r in usage if r["sub"] == sub and r["channel"] == "cli"]
        if not xs:
            continue
        fc = collections.Counter()
        vc = collections.defaultdict(collections.Counter)
        for r in xs:
            for k, v in r["flags"].items():
                fc[k] += 1
                if v is not True:
                    vc[k][str(v)[:30]] += 1
        print(f"{sub:9} n={len(xs):4} flags: " + "  ".join(f"--{k}={v}" for k, v in fc.most_common()))
        for k, c in vc.items():
            if k in ("kind", "wait", "global", "type"):
                print(f"            --{k} values: {c.most_common(8)}")
    print("\nMCP param usage:")
    mc = collections.defaultdict(collections.Counter)
    mv = collections.defaultdict(collections.Counter)
    for r in usage:
        if r["channel"] == "mcp":
            for k, v in (r["input"] or {}).items():
                mc[r["sub"]][k] += 1
                if k in ("kind", "wait_seconds", "all", "peek", "to", "global"):
                    mv[(r["sub"], k)][str(v)[:40]] += 1
    for s_, c in mc.items():
        print(f"  {s_:9} {c.most_common()}")
    for k, c in mv.items():
        print(f"  values {k}: {c.most_common(8)}")
    print("\ntarget forms (send/notify/ask):")
    tf = collections.Counter()
    for r in usage:
        if r["sub"] in ("send", "notify", "ask") and r["pos"][1:]:
            tf[(r["sub"], target_form(r["pos"][1]))] += 1
    print("  ", sorted(tf.items()))
    print("reply --to forms:", collections.Counter(target_form(str(r["flags"]["to"])) for r in usage if r["sub"] == "reply" and "to" in r["flags"] and r["channel"]=="cli").most_common())

if "G" in sections:
    print("\n" + "=" * 78)
    print("G. OUTPUT SIZE (chars as seen by the model)")
    print("=" * 78)
    for sub in ["who", "peers", "announce", "send", "notify", "ask", "reply", "inbox", "status"]:
        for chan in ("cli", "mcp"):
            xs = [r for r in coord if r["sub"] == sub and r["channel"] == chan and r["n_inv"] == 1]
            if not xs:
                continue
            ls = [r["output_len"] for r in xs]
            print(f"  {sub:9} {chan:4} n={len(ls):4} p50={pct(ls, .5)!s:>6} p90={pct(ls, .9)!s:>6} max={max(ls):>6} sum={sum(ls):>8}")
        js = [r for r in coord if r["sub"] == sub and r["channel"] == "cli" and "json" in r["flags"]]
        if js:
            ls = [r["output_len"] for r in js]
            print(f"  {sub:9} --json n={len(ls):4} p50={pct(ls, .5)!s:>6} p90={pct(ls, .9)!s:>6} max={max(ls):>6}")
    print("  outputs >2000 chars:", sum(1 for r in usage if r["output_len"] > 2000), "/", len(usage))
    print("  truncated by harness markers:",
          collections.Counter(r["agent"] for r in usage if "exceeded 50000" in r["output"] or "truncat" in r["output"][:200].lower() or "Output is too long" in r["output"][:300]).most_common())

if "H" in sections:
    print("\n" + "=" * 78)
    print("H. ASK BEHAVIOUR")
    print("=" * 78)
    asks = [r for r in usage if r["sub"] == "ask"]
    print("ask n=", len(asks))
    print("  --wait values:", collections.Counter(str(r["flags"].get("wait", "default(120)")) for r in asks if r["channel"] == "cli").most_common())
    print("  wait_seconds (mcp):", collections.Counter(str((r["input"] or {}).get("wait_seconds", "default")) for r in asks if r["channel"] == "mcp").most_common())
    print("  outcomes:", collections.Counter((r["outcome"], r["detail"]) for r in asks).most_common())
    for r in asks:
        if r["detail"] in ("ASK_TIMEOUT", "BACKGROUND"):
            print(f"   #{r['call_no']} [{r['agent']} {r['ts'][:10]}] wait={r['flags'].get('wait')} {one(r, 120)}")
            print(f"        -> {r['output'][:200].replace(chr(10), '⏎')}")
    print("  replied ask bodies (length):", [len(r['output']) for r in asks if r['outcome'] == 'ok'][:30])

if "I" in sections:
    print("\n" + "=" * 78)
    print("I. MESSAGE BODIES (send/notify/ask/reply)")
    print("=" * 78)
    for sub in ["send", "notify", "ask", "reply"]:
        xs = [r for r in usage if r["sub"] == sub]
        bodies = []
        for r in xs:
            if r["channel"] == "mcp":
                b = (r["input"] or {}).get("body") or ""
            else:
                b = " ".join(r["pos"][1:]) if sub in ("send", "notify", "ask") else " ".join(r["pos"][:1])
            bodies.append(b)
        bodies = [b for b in bodies if b]
        if not bodies:
            continue
        ls = [len(b) for b in bodies]
        nl = [b.count("\n") for b in bodies]
        print(f"  {sub:7} n={len(ls):4} len p50={pct(ls, .5)} p90={pct(ls, .9)} max={max(ls)}  multi-line={sum(1 for x in nl if x > 0)}  >300 chars={sum(1 for l in ls if l > 300)}")
        for b in sorted(bodies, key=len, reverse=True)[:2]:
            print(f"       LONG: {b[:260].replace(chr(10), '⏎')}")

if "J" in sections:
    print("\n" + "=" * 78)
    print("J. SHELL WRAPPER PATTERNS (coordination CLI)")
    print("=" * 78)
    cli = [r for r in usage if r["channel"] == "cli"]
    pats = {
        "2>/dev/null": lambda c: "2>/dev/null" in c,
        "2>&1": lambda c: "2>&1" in c,
        "| head/tail": lambda c: re.search(r"agentbus[^;|&]*\|\s*(head|tail)", c) is not None,
        "--json | jq/python": lambda c: re.search(r"agentbus[^;|&]*--json[^;|&]*\|\s*(jq|python)", c) is not None,
        "|| fallback": lambda c: re.search(r"agentbus[^;|&]*\|\|\s*(agentbus|true|:)", c) is not None,
        "&& chain": lambda c: "&&" in c,
        "xargs/sh -c": lambda c: "sh -c" in c or "xargs" in c,
        "$(capture)": lambda c: re.search(r"\$\(agentbus|\$\(\s*agentbus", c) is not None,
        ">2>&1 | head -3 || true": lambda c: "|| true" in c,
    }
    for k, f in pats.items():
        n = sum(1 for r in cli if f(r["cmd"]))
        print(f"  {k:28} {n:4} / {len(cli)}")
    multi = collections.Counter(r["n_inv"] for r in cli)
    print("  agentbus invocations per shell call:", sorted(multi.items()))
    print("  examples of multi-invocation shells:")
    n = 0
    for r in cli:
        if r["n_inv"] >= 3:
            print(f"   [{r['agent']}] {r['cmd'][:300].replace(chr(10), '⏎')}")
            n += 1
            if n >= 6:
                break
    print("  --json usage by cmd:", collections.Counter((r['agent'], r['sub']) for r in cli if 'json' in r['flags']).most_common())

if "K" in sections:
    print("\n" + "=" * 78)
    print("K. notify usage: who / what")
    print("=" * 78)
    nf = collections.Counter((r["agent"], target_form(r["pos"][0]) if r["pos"] else "?") for r in usage if r["sub"] == "notify")
    print("  notify targets:", sorted(nf.items()))
    sf = collections.Counter((r["agent"], target_form(r["pos"][0]) if r["pos"] else "?") for r in usage if r["sub"] == "send" and r["channel"] == "cli")
    print("  send targets:", sorted(sf.items()))
    kinds = collections.Counter((r["agent"], str(r["flags"].get("kind", "chat"))) for r in usage if r["sub"] == "send" and r["channel"] == "cli")
    print("  send kinds:", sorted(kinds.items()))
    glob = sum(1 for r in usage if r["sub"] in ("send", "notify") and "global" in r["flags"])
    print("  --global uses:", glob)
    # send with request kind instead of ask
    reqs = [r for r in usage if r["sub"] == "send" and r["channel"] == "cli" and "request" in str(r["flags"].get("kind", ""))]
    print("  send --kind request (should be ask):", len(reqs))
    for r in reqs[:6]:
        print(f"     [{r['agent']}] {one(r, 140)} -> {r['output'][:100].replace(chr(10), '⏎')}")
    mq = [r for r in usage if r["channel"] == "mcp" and r["sub"] == "send" and (r["input"] or {}).get("kind") == "request"]
    print("  mcp send kind=request:", len(mq))
    # scoped broadcast skipped -> retried with --global?
    print("\n  SCOPED_SKIPPED then next:")
    for key, rs in by_sess.items():
        rs = sorted(rs, key=lambda r: (r["msg_index"], r["inv_idx"]))
        for i, r in enumerate(rs):
            if r["detail"] == "SCOPED_SKIPPED":
                nxt = [s for s in rs[i + 1:] if s is not r and s["msg_index"] != r["msg_index"]]
                print(f"     [{r['agent']}] {one(r, 110)}")
                if nxt:
                    print(f"        -> {nxt[0]['sub']} {' '.join(k for k in nxt[0]['flags'])}  within {int((ts(nxt[0]) - ts(r)).total_seconds()) if ts(nxt[0]) and ts(r) else '?'}s")
                else:
                    print("        -> (nothing)")

if "L" in sections:
    print("\n" + "=" * 78)
    print("L. HOOK-INJECTED CONTEXT -> AGENT RESPONSE")
    print("=" * 78)
    hooks = [json.loads(l) for l in open(os.environ.get("AGENTBUS_AUDIT_DIR", "/tmp/agentbus-audit") + "/hooks.jsonl", encoding="utf-8")]
    print("hook messages:", len(hooks), "sessions:", len({(h['agent'], h['session_id']) for h in hooks}))
    print("kinds:", collections.Counter((h["agent"], h["kind"]) for h in hooks).most_common())
    print("text_len by kind: ", {k: (pct([h['text_len'] for h in hooks if h['kind'] == k], .5), max(h['text_len'] for h in hooks if h['kind'] == k)) for k in {h['kind'] for h in hooks}})
    # join summary length (only the [agentbus] part)
    def ab_part(t):
        i = t.find("[agentbus]")
        return t[i:] if i >= 0 else t
    jl = [len(ab_part(h["text"])) for h in hooks if h["kind"] == "join"]
    if jl:
        print("join summary [agentbus] chars: p50=%d p90=%d max=%d  ~tokens p50=%d" % (pct(jl, .5), pct(jl, .9), max(jl), pct(jl, .5) // 4))
    dl = [len(ab_part(h["text"])) for h in hooks if h["kind"] == "delivery"]
    if dl:
        print("delivery [agentbus] chars: p50=%d p90=%d max=%d" % (pct(dl, .5), pct(dl, .9), max(dl)))
    # responses to deliveries
    resp = collections.Counter()
    ex = collections.defaultdict(list)
    for h in hooks:
        if h["kind"] not in ("delivery", "stop_wake"):
            continue
        tools = h.get("next_tools") or []
        names = [t[0] for t in tools]
        cmds = " ".join(str(t[1]) for t in tools)
        has_reply = bool(re.search(r"agentbus\s+(reply|send)\b", cmds)) or any(n and n.startswith("agentbus_reply") or n == "agentbus_send" for n in names)
        has_inbox = bool(re.search(r"agentbus\s+inbox\b", cmds)) or any(n == "agentbus_inbox" for n in names)
        has_who = bool(re.search(r"agentbus\s+(who|peers)\b", cmds)) or any(n in ("agentbus_who", "agentbus_peers") for n in names)
        reads_skill = bool(re.search(r"agentbus/SKILL\.md", cmds)) or any(n in ("Skill", "skill") for n in names)
        required = "reply required" in h["text"] or "URGENT" in h["text"] or "reply is expected" in h["text"] or "Reply now" in h["text"]
        lab = []
        if has_reply:
            lab.append("REPLY")
        if has_inbox:
            lab.append("INBOX")
        if has_who:
            lab.append("WHO")
        if reads_skill:
            lab.append("SKILL_READ")
        if not lab:
            lab.append("NOTHING(next turn has no agentbus call)")
        if not tools and not h.get("next_assistant_text"):
            lab.append("(no next turn)")
        for l in lab:
            resp[(h["agent"], "must_reply" if required else "fyi", l)] += 1
            if l in ("INBOX", "WHO", "SKILL_READ", "NOTHING(next turn has no agentbus call)") and len(ex[(h["agent"], l)]) < 3:
                ex[(h["agent"], l)].append(h)
    for k, v in sorted(resp.items()):
        print("  ", k, v)
    print("\n  examples:")
    for k, xs in list(ex.items())[:14]:
        for h in xs[:1]:
            t = h["text"]
            i = t.find("[agentbus]")
            print(f"   --- [{k}] kind={h['kind']} ts={h['ts'][:10]}")
            print("       HOOK:", t[i:i + 420].replace("\n", "⏎"))
            print("       NEXT :", (h.get("next_assistant_text") or "")[:200].replace("\n", "⏎"))
            for t_ in (h.get("next_tools") or [])[:5]:
                print("       TOOL :", str(t_[0]), str(t_[1])[:160].replace("\n", "⏎"), "->", str(t_[2])[:80].replace("\n", "⏎"))
