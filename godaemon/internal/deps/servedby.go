package deps

import "net/http"

const ServedByHeader = "X-AM-Served-By"

func MarkServed(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(ServedByHeader, "go")
		h.ServeHTTP(w, r)
	})
}

func Forwarded(upstream http.Handler) http.Handler {
	return ProtectChildRoleReads(forwarded{upstream})
}

type forwarded struct{ upstream http.Handler }

func (f forwarded) ForwardPath(r *http.Request) string {
	return forwardPath(f.upstream, r)
}

func (f forwarded) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Header.Del(ServedByHeader)
	f.upstream.ServeHTTP(unmarked{w}, r)
}

type unmarked struct{ http.ResponseWriter }

func (u unmarked) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func (u unmarked) Header() http.Header {
	h := u.ResponseWriter.Header()
	h.Del(ServedByHeader)
	return h
}

func (u unmarked) WriteHeader(status int) {
	u.Header()
	u.ResponseWriter.WriteHeader(status)
}

func (u unmarked) Write(b []byte) (int, error) {
	u.Header()
	return u.ResponseWriter.Write(b)
}
