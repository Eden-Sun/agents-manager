package db

import "database/sql"

const LiveMaxConns = 8

func unpaceLive(conn *sql.DB) {
	laneFor(conn).unpaced.Store(true)
}

func closeLivePool(conn *sql.DB) {
	lane := laneFor(conn)
	lane.sem <- struct{}{}
	conn.Close()
}
