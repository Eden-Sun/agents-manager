package auth

func (rv Resolver) managerAnswerAllows(caller string, segs []string) (bool, error) {
	if len(segs) != 4 || segs[0] != "api" || segs[1] != "bots" {
		return false, nil
	}
	tb, found, err := rv.bot(segs[2])
	if err != nil || !found || tb.deleted.Valid || tb.parent.Valid || !roleIs(tb, "executor") {
		return false, err
	}
	me, found, err := rv.bot(caller)
	if err != nil || !found || me.deleted.Valid || me.parent.Valid || me.projectID != tb.projectID {
		return false, err
	}
	p, found, err := rv.project(me.projectID)
	if err != nil || !found || p.deleted.Valid {
		return false, err
	}
	if roleIs(me, "manager") {
		return p.mode == "expert", nil
	}
	return rv.activeRelayDeputy(caller), nil
}
