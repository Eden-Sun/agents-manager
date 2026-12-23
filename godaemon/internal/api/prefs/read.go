package prefs

import (
	"database/sql"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type identityRow struct {
	Host     string `json:"host"`
	Kind     string `json:"kind"`
	Identity string `json:"identity"`
}

type agyKickstartRow struct {
	Host     string `json:"host"`
	Identity string `json:"identity"`
}

type identityPrefsBody struct {
	Disabled             []identityRow     `json:"disabled"`
	AgyKickstartDisabled []agyKickstartRow `json:"agy_kickstart_disabled"`
}

type kindRow struct {
	Host string `json:"host"`
	Kind string `json:"kind"`
}

type kindPrefsBody struct {
	Disabled []kindRow `json:"disabled"`
}

func identityPrefs(w http.ResponseWriter, r *http.Request) {
	d, ok := httpx.ReadDB(w)
	if !ok {
		return
	}
	disabled, err := httpx.ListRows(r.Context(), d,
		`SELECT host, kind, identity FROM identity_prefs WHERE disabled = 1 ORDER BY host, kind, identity`,
		func(rows *sql.Rows) (identityRow, error) {
			var v identityRow
			err := rows.Scan(db.StrictDests(&v.Host, &v.Kind, &v.Identity)...)
			return v, err
		})
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	kick, err := httpx.ListRows(r.Context(), d,
		`SELECT host, identity FROM identity_prefs WHERE kind = 'agy' AND agy_kickstart_disabled = 1 ORDER BY host, identity`,
		func(rows *sql.Rows) (agyKickstartRow, error) {
			var v agyKickstartRow
			err := rows.Scan(db.StrictDests(&v.Host, &v.Identity)...)
			return v, err
		})
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, identityPrefsBody{Disabled: disabled, AgyKickstartDisabled: kick})
}

func kindPrefs(w http.ResponseWriter, r *http.Request) {
	d, ok := httpx.ReadDB(w)
	if !ok {
		return
	}
	disabled, err := httpx.ListRows(r.Context(), d,
		`SELECT host, kind FROM kind_prefs WHERE disabled = 1 ORDER BY host, kind`,
		func(rows *sql.Rows) (kindRow, error) {
			var v kindRow
			err := rows.Scan(db.StrictDests(&v.Host, &v.Kind)...)
			return v, err
		})
	if err != nil {
		httpx.Upstream(w, err)
		return
	}
	httpx.EncodeJSON(w, http.StatusOK, kindPrefsBody{Disabled: disabled})
}
