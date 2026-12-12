package core

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
)

func writeText(w http.ResponseWriter, status int, text string) {
	axumbody.WriteText(w, status, text)
}

func rejectionJSON(message string) map[string]any {
	return axumbody.RejectionJSON(message)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return axumbody.Read(w, r, dst)
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return axumbody.ReadOptional(w, r, dst)
}

func decodeForm(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	rej, err := axumjson.DecodeForm(r, params...)
	return axumbody.Decoded(w, r, rej, err)
}

func queryParams(r *http.Request, params ...axumjson.Param) error {
	if rej := axumjson.DecodeQuery(r, params...); rej.Status != 0 {
		return &bodyRejection{status: rej.Status, message: rej.Message}
	}
	return nil
}

func decodeQuery(w http.ResponseWriter, r *http.Request, params ...axumjson.Param) bool {
	return axumbody.Query(w, r, params...)
}
