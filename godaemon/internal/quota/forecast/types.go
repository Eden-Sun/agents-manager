package forecast

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type PoolClass int

const (
	Pool5h PoolClass = iota
	PoolWeekly
)

func (c PoolClass) DefaultLen() time.Duration {
	if c == Pool5h {
		return quota.FiveHourLen
	}
	return quota.SevenDayLen
}

type Verdict string

const (
	VerdictAmple   Verdict = "ample"
	VerdictWatch   Verdict = "watch"
	VerdictShort   Verdict = "short"
	VerdictUnknown Verdict = "unknown"
)

type Method string

const (
	MethodHand     Method = "hand"
	MethodBurstP90 Method = "burst_p90"
	MethodBurstP75 Method = "burst_p75"
)

const (
	MaxCover          = 999.0
	DropWobblePct     = 3.0
	JumpAnomalyPct    = 20.0
	HostLagSlack      = 10 * time.Minute
	ResetStepJitter   = 10 * time.Minute
	DefaultStale5h    = 45 * time.Minute
	DefaultStaleWeek  = 60 * time.Minute
	DefaultAnomaly5h  = 30 * time.Minute
	DefaultAnomalyWk  = 2 * time.Hour
	DefaultMinElap5h  = 30 * time.Minute
	DefaultMinElapWk  = 2 * time.Hour
	DefaultLookback   = 24 * time.Hour
	DefaultCoverAmple = 2.0
	DefaultCoverWatch = 1.0
	CriticalLeftPct   = 2.0
)

type Sample struct {
	At       time.Time
	Used     float64
	ResetsAt time.Time
	Source   string
}

type Window struct {
	ResetsAt     time.Time
	FirstAt      time.Time
	LastAt       time.Time
	ObservedLen  time.Duration
	StartUsed    float64
	MaxUsed      float64
	EndUsed      float64
	Samples      []Sample
	AnomalyUntil time.Time
	Closed       bool
}

type Config struct {
	Class           PoolClass
	StaleAfter      time.Duration
	AnomalyCooldown time.Duration
	MinElapsed      time.Duration
	Lookback        time.Duration
	CoverAmple      float64
	CoverWatch      float64
	Method          Method
}

func DefaultConfig(class PoolClass) Config {
	if class == Pool5h {
		return Config{
			Class:           Pool5h,
			StaleAfter:      DefaultStale5h,
			AnomalyCooldown: DefaultAnomaly5h,
			MinElapsed:      DefaultMinElap5h,
			Lookback:        DefaultLookback,
			CoverAmple:      DefaultCoverAmple,
			CoverWatch:      DefaultCoverWatch,
			Method:          MethodHand,
		}
	}
	return Config{
		Class:           PoolWeekly,
		StaleAfter:      DefaultStaleWeek,
		AnomalyCooldown: DefaultAnomalyWk,
		MinElapsed:      DefaultMinElapWk,
		Lookback:        DefaultLookback,
		CoverAmple:      DefaultCoverAmple,
		CoverWatch:      DefaultCoverWatch,
		Method:          MethodHand,
	}
}

type Reading struct {
	Verdict        Verdict
	Reason         string
	LimitHit       bool
	Unstarted      bool
	Provisional    bool
	RemainingPct   float64
	HoursToReset   float64
	ElapsedHours   float64
	WindowLenHours float64
	RatePerHour    float64
	WinAvgPerHour  float64
	Avg24hPerHour  float64
	BurstPerHour   float64
	ProjectedNeed  float64
	Cover          float64
	SparePct       float64
	SparePerHour   float64
	RunoutHours    float64
	SampleAge      time.Duration
	HistoryHours   float64
	ClosedWindows  int
}
