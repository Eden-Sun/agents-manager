package db

import (
	"math"
	"time"
)

const isoLayout = "2006-01-02T15:04:05.000Z"

const maxIsoSecs = math.MaxInt64 / int64(time.Second)

func IsoIn(secs int64) string {
	now := currentNow().UTC()
	if secs > maxIsoSecs || secs < -maxIsoSecs {
		return now.Format(isoLayout)
	}
	return now.Add(time.Duration(secs) * time.Second).Format(isoLayout)
}
