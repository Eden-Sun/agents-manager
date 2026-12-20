package herdr

import (
	"encoding/json"
	"net"
)

type fakeReq struct {
	ID     string         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func writeLine(conn net.Conn, v any) {
	b, _ := json.Marshal(v)
	conn.Write(append(b, '\n'))
}

func replyOK(conn net.Conn, id string, result any) {
	writeLine(conn, map[string]any{"id": id, "result": result})
}

func replyErr(conn net.Conn, id, code, message string) {
	writeLine(conn, map[string]any{"id": id, "error": map[string]string{"code": code, "message": message}})
}
