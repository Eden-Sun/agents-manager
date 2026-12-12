import json, os, socket, sys, threading

path, calls_path = sys.argv[1], sys.argv[2]
if os.path.exists(path):
    os.unlink(path)
server = socket.socket(socket.AF_UNIX)
server.bind(path)
server.listen(64)
calls_lock = threading.Lock()
calls = open(calls_path, "a", buffering=1)


def note(line: str) -> None:
    with calls_lock:
        calls.write(line + "\n")


SNAPSHOT = {"workspaces": [], "tabs": [], "panes": [], "agents": [], "version": "0.0.0-fake"}


def answer(req: dict) -> dict:
    method = req.get("method", "")
    if method == "ping":
        return {"id": req["id"], "result": {"version": "0.0.0-fake", "protocol": 1}}
    if method == "session.snapshot":
        return {"id": req["id"], "result": {"snapshot": SNAPSHOT}}
    if method == "agent.list":
        return {"id": req["id"], "result": {"agents": []}}
    return {"id": req["id"], "error": {"code": "fake_herdr", "message": f"fake herdr: no handler for {method}"}}


def handle(conn: socket.socket) -> None:
    try:
        req = json.loads(conn.makefile("rb").readline())
        method = req.get("method", "")
        note(method)
        if method == "events.subscribe":
            conn.sendall((json.dumps({"id": req["id"], "result": {"subscribed": True}}) + "\n").encode())
            while conn.recv(4096):
                pass
            return
        conn.sendall((json.dumps(answer(req)) + "\n").encode())
    except Exception as e:
        note("ERR " + repr(e))
    finally:
        conn.close()


while True:
    conn, _ = server.accept()
    threading.Thread(target=handle, args=(conn,), daemon=True).start()
