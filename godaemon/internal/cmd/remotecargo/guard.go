package remotecargo

import (
	_ "embed"
	"strconv"
	"strings"
)

//go:embed guard.sh
var guardTemplate string

var defaultLoadavg = "/proc/loadavg"

const (
	exitQueueFull   = 75
	sshFailed       = 255
	autoReserveKB   = 8 * 1024 * 1024
	autoPerJobKB    = 14 * 1024 * 1024
	lowDiskDefault  = 25
	sharedWaitSecs  = 15 * 60
	queueWaitSecs   = 3
	maxSharedKBUnit = 1024 * 1024
)

type admission struct {
	Max            int
	Jobs           int
	SharedWaitSecs uint64
	QueueWaitSecs  uint64
	Pool           int
	Try            bool
	MaxLoad        float64
	MaxSharedKB    uint64
	LowDiskPct     uint64
}

func defaultAdmission(r remoteCfg) admission {
	return admission{
		Max:            r.MaxConcurrent,
		Jobs:           max(r.CargoJobs, 1),
		SharedWaitSecs: sharedWaitSecs,
		QueueWaitSecs:  queueWaitSecs,
		MaxSharedKB:    r.MaxSharedGB * maxSharedKBUnit,
		LowDiskPct:     lowDiskDefault,
	}
}

func guardScript(root, hash, job, token string, a admission) string {
	return strings.NewReplacer(
		"@ROOT@", shQuote(root),
		"@HASH@", shQuote(hash),
		"@JOB@", shQuote(job),
		"@TOKEN@", shQuote(token),
		"@MAX@", strconv.Itoa(a.Max),
		"@JOBS@", strconv.Itoa(max(a.Jobs, 1)),
		"@SWAIT@", strconv.FormatUint(a.SharedWaitSecs, 10),
		"@QWAIT@", strconv.FormatUint(a.QueueWaitSecs, 10),
		"@POOL@", strconv.Itoa(a.Pool),
		"@TRY@", boolDigit(a.Try),
		"@MAXLOAD@", maxLoadText(a.MaxLoad),
		"@LOADAVG@", shQuote(defaultLoadavg),
		"@MAXKB@", strconv.FormatUint(a.MaxSharedKB, 10),
		"@LOWPCT@", strconv.FormatUint(a.LowDiskPct, 10),
		"@RESERVE_KB@", strconv.Itoa(autoReserveKB),
		"@PER_JOB_KB@", strconv.Itoa(autoPerJobKB),
		"@HEX16@", strings.Repeat("[0-9a-f]", 16),
	).Replace(guardTemplate)
}

func boolDigit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func maxLoadText(m float64) string {
	if m > 0 {
		return strconv.FormatFloat(m, 'f', 2, 64)
	}
	return "0"
}
