package main

type lifeDomain struct {
	lcRun   lifecycleRunWiring
	lcObs   lifecycleObserveWiring
	lcPoll  lifecyclePollWiring
	lcTurn  lifecycleTurnWiring
	lcSend  lifecycleSendWiring
	lcErr   lifecycleErrWiring
	prompts promptsWiring
	panes   panesWiring
}

func (d lifeDomain) wirings() []wiring {
	return []wiring{
		{"lcRun", d.lcRun},
		{"lcObs", d.lcObs},
		{"lcPoll", d.lcPoll},
		{"lcTurn", d.lcTurn},
		{"lcSend", d.lcSend},
		{"lcErr", d.lcErr},
		{"prompts", d.prompts},
		{"panes", d.panes},
	}
}

var lifeAllowedNil = map[string]string{}

var lifePendingPorts = map[string]string{}

var lifeLoops = map[string]string{
	"late-proof-sweep":   "W1E",
	"stuck-turn-sweeper": "W1D",
	"agy-images-collect": "W1A",
	"attach-sweep":       "W1A",
	"bot-trash-gc":       "W1A",
	"survey-watcher":     "W1A",
	"hook-spool-scanner": "W1C",
	"keep-warm":          "W1E",
	"codex-live":         "W1B",
	"meta-api-autostop":  "W1A",
	"turbo-apply":        "turbo",
	"turbo-host-events":  "turbo",
	"turbo-turn-events":  "turbo",
	"picker-safety-stop": "picker",
}
