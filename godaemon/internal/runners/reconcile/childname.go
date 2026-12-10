package reconcile

func ShortChildName(projectLabel, name string) string {
	return shortChildName(projectLabel, name)
}

func AgentName(projectLabel, botID string) string { return agentName(projectLabel, botID) }
