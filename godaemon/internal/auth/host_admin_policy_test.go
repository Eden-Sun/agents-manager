package auth

import (
	"net/http"
	"net/url"
	"testing"
)

func TestUserOnlyHostRoutesAreUserOnlyInThePolicyTable(t *testing.T) {
	for _, c := range []struct{ method, path string }{
		{http.MethodDelete, "/api/hosts/m4p"},
		{http.MethodPost, "/api/hosts/m4p/reconnect"},
		{http.MethodPost, "/api/hosts/m4p/tools/refresh"},
		{http.MethodPost, "/api/hosts/m4p/gh/cancel"},
		{http.MethodPost, "/api/hosts/m4p/agy/install"},
	} {
		u, err := url.Parse(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := policyFor(c.method, u); !ok || got != policyUserOnly {
			t.Fatalf("%s %s: policy %v (found %v), want policyUserOnly", c.method, c.path, got, ok)
		}
	}
}
