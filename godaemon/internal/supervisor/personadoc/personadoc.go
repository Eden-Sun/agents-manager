package personadoc

import _ "embed"

//go:embed assets/agm-supervisor-persona.md
var patrolDoc string

//go:embed assets/agm-responder-persona.md
var responderDoc string

func Patrol() string { return patrolDoc }

func Responder() string { return responderDoc }
