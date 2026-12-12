package main

type supDomain struct {
	sup     supervisorWiring
	supBoot supervisorBootWiring
	maint   herdrMaintWiring
	deploy  deployWiring
	triage  releaseTriageWiring
}

func (d supDomain) wirings() []wiring {
	return []wiring{
		{"sup", d.sup},
		{"supBoot", d.supBoot},
		{"maint", d.maint},
		{"deploy", d.deploy},
		{"triage", d.triage},
	}
}

var supAllowedNil = map[string]string{
	"sup.w.Maint.CodeCommits": "nil 時 maint 自己用 Probes.DeployBehind 算，帶一分鐘快取（maint/safety.go codeCommits）",
}

var supPendingPorts = map[string]string{}

var supLoops = map[string]string{
	"supervisor-health":  "W3",
	"supervisor-runtime": "W3",
	"deploy-wait-ticker": "W3",
	"herdr-maintenance":  "W3",
}
