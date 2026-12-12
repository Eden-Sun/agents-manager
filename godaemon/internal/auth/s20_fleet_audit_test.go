package auth

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestFleetOperatorAuditsOnlyCrossProjectGrantsWithoutCredentials(t *testing.T) {
	const fleetToken = "tok-f-0123456789abcdef0123456789"
	const managerToken = "tok-m-0123456789abcdef0123456789"
	const auditMessage = "fleet operator cross-project bot operation"
	resolver := withFleet(newResolverWith(t, exceptionSeed), "bot-f", "bot-m", "bot-b")
	for _, tc := range []struct {
		name, method, path, caller, token string
		status                            int
		want                              map[string]any
	}{
		{
			name: "fleet_grant", method: "POST", path: "/api/bots/bot-b/start", caller: "bot-f", token: fleetToken, status: http.StatusOK,
			want: map[string]any{
				"level": "INFO", "msg": auditMessage,
				"http":           "POST /api/bots/bot-b/start peer=192.0.2.34:1200 ua=fleet-test origin=- referer=- bot=bot-f service=- caller_self_reported=-",
				"fleet_operator": "bot-f", "target_bot": "bot-b", "target_name": "b", "target_project": "pb",
				"method": "POST", "op": "start", "share": false,
			},
		},
		{
			name: "shared_fleet_grant", method: "POST", path: "/api/bots/bot-r/restart", caller: "bot-b", token: otherToken, status: http.StatusOK,
			want: map[string]any{
				"level": "INFO", "msg": auditMessage,
				"http":           "POST /api/bots/bot-r/restart peer=192.0.2.34:1200 ua=fleet-test origin=- referer=- bot=bot-b service=- caller_self_reported=-",
				"fleet_operator": "bot-b", "target_bot": "bot-r", "target_name": "r", "target_project": "pa",
				"method": "POST", "op": "restart", "share": true,
			},
		},
		{
			name: "fleet_patch", method: "PATCH", path: "/api/bots/bot-b", caller: "bot-f", token: fleetToken, status: http.StatusOK,
			want: map[string]any{
				"level": "INFO", "msg": auditMessage,
				"http":           "PATCH /api/bots/bot-b peer=192.0.2.34:1200 ua=fleet-test origin=- referer=- bot=bot-f service=- caller_self_reported=-",
				"fleet_operator": "bot-f", "target_bot": "bot-b", "target_name": "b", "target_project": "pb",
				"method": "PATCH", "op": "patch", "share": false,
			},
		},
		{
			name: "fleet_delete", method: "DELETE", path: "/api/bots/bot-b", caller: "bot-f", token: fleetToken, status: http.StatusOK,
			want: map[string]any{
				"level": "INFO", "msg": auditMessage,
				"http":           "DELETE /api/bots/bot-b peer=192.0.2.34:1200 ua=fleet-test origin=- referer=- bot=bot-f service=- caller_self_reported=-",
				"fleet_operator": "bot-f", "target_bot": "bot-b", "target_name": "b", "target_project": "pb",
				"method": "DELETE", "op": "delete", "share": false,
			},
		},
		{name: "same_project_manager_grant", method: "POST", path: "/api/bots/bot-e/stop", caller: "bot-m", token: managerToken, status: http.StatusOK},
		{name: "denied_shared_stop", method: "POST", path: "/api/bots/bot-r/stop", caller: "bot-b", token: otherToken, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.RemoteAddr = "192.0.2.34:1200"
			req.Header.Set("User-Agent", "fleet-test")
			req.Header.Set("X-AM-Bot-Id", tc.caller)
			req.Header.Set("X-AM-Bot-Token", tc.token)
			const unrelatedCredential = "credential-never-for-audit"
			req.Header.Set("Authorization", "Bearer "+unrelatedCredential)
			hits := 0
			response := httptest.NewRecorder()
			Middleware(resolver)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits++
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(response, req)
			expectedHits := 0
			if tc.status == http.StatusOK {
				expectedHits = 1
			}
			if response.Code != tc.status || hits != expectedHits {
				t.Fatalf("status=%d handler hits=%d, want %d and %d: %s", response.Code, hits, tc.status, expectedHits, response.Body)
			}
			for _, credential := range []string{tc.token, unrelatedCredential} {
				if strings.Contains(logs.String(), credential) {
					t.Fatal("audit leaked a credential")
				}
			}
			var audit []map[string]any
			lines := bufio.NewScanner(&logs)
			for lines.Scan() {
				var fields map[string]any
				if err := json.Unmarshal(lines.Bytes(), &fields); err != nil {
					t.Fatal(err)
				}
				if fields["msg"] == auditMessage {
					if fields["time"] == nil {
						t.Fatal("audit line has no timestamp")
					}
					delete(fields, "time")
					audit = append(audit, fields)
				}
			}
			if err := lines.Err(); err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if len(audit) != 0 {
					t.Fatalf("expected no fleet audit, got %v", audit)
				}
			} else if !reflect.DeepEqual(audit, []map[string]any{tc.want}) {
				t.Fatalf("fleet audit = %v, want [%v]", audit, tc.want)
			}
		})
	}
}
