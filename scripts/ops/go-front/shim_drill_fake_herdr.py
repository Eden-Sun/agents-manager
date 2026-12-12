import json, os, socket, sys

path, calls_path = sys.argv[1], sys.argv[2]
if os.path.exists(path):
    os.unlink(path)
server = socket.socket(socket.AF_UNIX)
server.bind(path)
server.listen(16)
calls = open(calls_path, "a", buffering=1)
while True:
    conn, _ = server.accept()
    try:
        req = json.loads(conn.makefile("rb").readline())
        method = req.get("method", "")
        calls.write(method + "\n")
        if method == "ping":
            resp = {"id": req["id"], "result": {"version": "0.0.0-fake", "protocol": 1}}
        else:
            resp = {"id": req["id"], "error": {"code": "fake_herdr", "message": "fake herdr: no session state"}}
        conn.sendall((json.dumps(resp) + "\n").encode())
    except Exception as e:
        calls.write("ERR " + repr(e) + "\n")
    finally:
        conn.close()
