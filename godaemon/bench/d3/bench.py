import http.client, json, os, sys, time

BOT = os.environ["BOT_ID"]
TOK = os.environ["BOT_TOKEN"]
SUBS = {
    "BOT": BOT,
    "MSG": os.environ["MSG_ID"],
    "ASG": os.environ["ASG_ID"],
    "SCH": os.environ["SCH_ID"],
    "PROJ": os.environ["PROJ_ID"],
}
N = int(os.environ.get("N", "200"))
SLOW_N = int(os.environ.get("SLOW_N", "10"))
SLOW = "/api/relay-requests"
WARM = 5
GO_PORT, RUST_PORT = 7791, 7788
GO_ROUTES = [
    "/api/capabilities", "/api/model-mode", "/api/identity-prefs", "/api/kind-prefs",
    "/api/bots/update-restart", "/api/spawn-authority", "/api/bots/BOT/scratchpad",
    "/api/bots/BOT/scratchpad/file", "/api/release-triage", "/api/messages/MSG/translate-record",
    "/api/translate-records", "/api/supervisor/approvals", "/api/supervisor/leases",
    "/api/supervisor/incidents", "/api/supervisor/evidence?q=x", "/api/supervisor/assignments",
    "/api/supervisor/assignments/ASG", "/api/drafts", "/api/intents", "/api/panes",
    "/api/schedules/SCH", "/api/schedules/SCH/history", "/api/projects/PROJ/deleted-bots",
    "/api/projects/PROJ/panes", "/api/projects/PROJ/lineage", "/api/projects/PROJ/lineage/stats",
    "/api/projects/PROJ/schedules", "/api/bots/BOT/messages", "/api/bots/BOT/messages?limit=2&limit=3",
]
PROXY_ROUTES = [
    "/api/healthz", "/api/state", "/api/integration-updates", "/api/upstream-updates", SLOW,
]


def expand(p):
    for k, v in SUBS.items():
        p = p.replace(k, v)
    return p


def get(c, path):
    t0 = time.perf_counter()
    c.request("GET", path, headers={"X-AM-Bot-Id": BOT, "X-AM-Bot-Token": TOK})
    r = c.getresponse()
    r.read()
    return (time.perf_counter() - t0) * 1000, r.status


def pct(xs, q):
    xs = sorted(xs)
    k = (len(xs) - 1) * q
    lo = int(k)
    hi = min(lo + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (k - lo)


def run(group, raws, out):
    for raw in raws:
        path = expand(raw)
        n = SLOW_N if raw == SLOW else N
        cg = http.client.HTTPConnection("127.0.0.1", GO_PORT, timeout=60)
        cr = http.client.HTTPConnection("127.0.0.1", RUST_PORT, timeout=60)
        for _ in range(WARM):
            get(cg, path)
            get(cr, path)
        g, r, sg, sr = [], [], set(), set()
        for _ in range(n):
            ms, st = get(cg, path)
            g.append(ms)
            sg.add(st)
            ms, st = get(cr, path)
            r.append(ms)
            sr.add(st)
        cg.close()
        cr.close()
        row = dict(
            group=group, n=n,
            go_p50=pct(g, .5), go_p95=pct(g, .95),
            rust_p50=pct(r, .5), rust_p95=pct(r, .95),
            go_status=sorted(sg), rust_status=sorted(sr),
        )
        out[raw] = row
        print(f"{group:5} {raw:60} n={n:3} go p50={row['go_p50']:8.2f} p95={row['go_p95']:8.2f} | "
              f"rust p50={row['rust_p50']:8.2f} p95={row['rust_p95']:8.2f} | "
              f"st go={row['go_status']} rust={row['rust_status']}", flush=True)


def main():
    out = {}
    run("go", GO_ROUTES, out)
    run("proxy", PROXY_ROUTES, out)
    if len(sys.argv) > 1:
        with open(sys.argv[1], "w") as f:
            json.dump(out, f, indent=1)


if __name__ == "__main__":
    main()
