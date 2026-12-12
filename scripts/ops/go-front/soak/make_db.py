#!/usr/bin/env python3
import argparse
import os
import sqlite3
import sys
from datetime import datetime, timedelta, timezone

BASE = datetime(2025, 1, 1, tzinfo=timezone.utc)


def ts(seconds):
    return (BASE + timedelta(seconds=seconds)).strftime("%Y-%m-%dT%H:%M:%S.000Z")


def main():
    p = argparse.ArgumentParser(description="Build a synthetic live-scale agents-manager database (soak fixture).")
    p.add_argument("--schema", required=True, help="godaemon/internal/schemaguard/fresh.sql")
    p.add_argument("--out", required=True)
    p.add_argument("--bots", type=int, default=70)
    p.add_argument("--runs-per-bot", type=int, default=180)
    p.add_argument("--messages", type=int, default=300000)
    p.add_argument("--content-bytes", type=int, default=2300)
    p.add_argument("--current-bots", type=int, default=20)
    a = p.parse_args()
    if os.path.exists(a.out):
        sys.exit("refusing to overwrite " + a.out)
    if a.messages % 2:
        sys.exit("--messages must be even: one user and one assistant per turn")

    db = sqlite3.connect(a.out, isolation_level=None)
    db.executescript(open(a.schema, encoding="utf-8").read())
    db.execute("PRAGMA user_version = 124")
    db.execute("PRAGMA journal_mode = OFF")
    db.execute("PRAGMA synchronous = OFF")
    db.execute("BEGIN")
    db.execute("INSERT INTO projects (id,path,label,host,created_at) VALUES ('fixture','/synthetic-soak','Fixture','local',?)", (ts(0),))

    bots = [f"fixture-{i:02d}" for i in range(1, a.bots + 1)]
    db.executemany(
        "INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'fixture',?,'claude','fake-soak-hook',?)",
        [(b, b, ts(0)) for b in bots],
    )
    db.executemany("INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", [(b, b, ts(0)) for b in bots])

    runs = []
    for b in bots:
        for j in range(a.runs_per_bot):
            runs.append((f"{b}-r{j:03d}", b, "stopped", "idle", f"{b}-past-{j}", ts(j * 100), ts(j * 100 + 50)))
    for b in bots[: a.current_bots]:
        runs.append((f"{b}-current", b, "running", "idle", f"{b}-session", ts(10**6), None))
    db.executemany("INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,started_at,ended_at) VALUES (?,?,?,?,?,?,?)", runs)

    turns_per_bot = (a.messages // 2) // a.bots
    per_turn = a.content_bytes
    filler = "x" * per_turn
    turn_rows, msg_rows = [], []
    counter = 0
    for b in bots:
        for k in range(turns_per_bot):
            counter += 1
            run_index = k * a.runs_per_bot // turns_per_bot
            turn = f"{b}-t{k:06d}"
            created = k * 10
            turn_rows.append((turn, b, f"{b}-r{run_index:03d}", "web", "completed", "ok", ts(created), ts(created + 1)))
            msg_rows.append((f"{turn}-u", b, turn, "user", f"fixture prompt {counter} " + filler[: per_turn - 22], "web", ts(created)))
            needle = "fixture-needle" if counter % 512 == 0 else "fixture reply"
            reply = f"{needle} {counter} " + filler[: per_turn - len(needle) - 12]
            msg_rows.append((f"{turn}-a", b, turn, "assistant", reply, "hook", ts(created + 1)))
            if len(msg_rows) >= 20000:
                db.executemany("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES (?,?,?,?,?,?,?,?)", turn_rows)
                db.executemany("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,?,?,?,?,?,?)", msg_rows)
                turn_rows, msg_rows = [], []
    if turn_rows:
        db.executemany("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES (?,?,?,?,?,?,?,?)", turn_rows)
        db.executemany("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,?,?,?,?,?,?)", msg_rows)
    db.execute("COMMIT")
    db.execute("PRAGMA journal_mode = DELETE")
    turns = db.execute("SELECT COUNT(*) FROM turns").fetchone()[0]
    msgs = db.execute("SELECT COUNT(*) FROM messages").fetchone()[0]
    runs_n = db.execute("SELECT COUNT(*) FROM runs").fetchone()[0]
    db.close()
    with open(a.out + ".config.toml", "w", encoding="utf-8") as f:
        f.write('[[projects]]\nid = "fixture"\npath = "/synthetic-soak"\nlabel = "Fixture"\nhost = "local"\n')
        for b in bots:
            f.write(f'\n[[projects.bots]]\nid = "{b}"\nname = "{b}"\nkind = "claude"\nmanager_use = false\nargs = []\n'
                    'autostart = false\ninject_hooks = false\nauto_approve = false\n')
    print(f"bots={len(bots)} runs={runs_n} turns={turns} messages={msgs} bytes={os.path.getsize(a.out)}")


if __name__ == "__main__":
    main()
