package turnctl

import "strings"

var WithdrawnAssignment = [5]string{"cancelled", "superseded", "failed", "blocked", "quota_blocked"}

func ScheduledTurnAllowedSQL(turnID string) string {
	return "NOT EXISTS (SELECT 1 FROM schedule_occurrences o LEFT JOIN schedules s ON s.id=o.schedule_id\n" +
		"          WHERE o.turn_id=" + turnID + " AND (o.status NOT IN ('pending','queued') OR s.id IS NULL\n" +
		"            OR s.enabled<>1 OR s.deleted_at IS NOT NULL OR o.generation<>s.generation))"
}

const relayAllowedTemplate = `(CASE
           WHEN {from} IS NULL THEN 1
           WHEN {auth} IS NULL THEN NOT EXISTS (SELECT 1 FROM bots s JOIN bots x ON x.project_id = s.project_id JOIN projects p ON p.id = s.project_id
                 WHERE s.id = {from} AND x.id = {to} AND p.mode = 'expert'
                   AND s.role = 'specialist' AND x.role = 'executor' AND s.parent_bot_id IS NULL AND x.parent_bot_id IS NULL)
           ELSE EXISTS (SELECT 1 FROM bots s JOIN bots x ON x.project_id = s.project_id JOIN projects p ON p.id = s.project_id
                 WHERE s.id = {from} AND x.id = {to} AND {has_specialist}
                   AND p.mode = 'expert' AND p.specialist_dispatch = 1 AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
                   AND s.deleted_at IS NULL AND x.deleted_at IS NULL AND s.parent_bot_id IS NULL AND x.parent_bot_id IS NULL
                   AND s.role = 'specialist' AND x.role = 'executor')
             OR EXISTS (SELECT 1 FROM bots s JOIN projects p ON p.id = s.project_id JOIN bots x ON x.project_id = p.id
                 WHERE s.id = {from} AND x.id = {to} AND {has_deputy}
                   AND p.mode = 'expert' AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.deputy_bot_id = s.id
                   AND s.deleted_at IS NULL AND x.deleted_at IS NULL
                   AND EXISTS (SELECT 1 FROM relay_requests r WHERE r.to_bot_id = s.id AND r.redirected_from IS NOT NULL AND r.state IN ('pending','delivered')))
             OR EXISTS (SELECT 1 FROM bots s JOIN projects p ON p.id = s.project_id JOIN bots x ON x.project_id = p.id
                 WHERE s.id = {from} AND x.id = {to} AND {has_deputy}
                   AND p.mode = 'expert' AND p.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.deputy_bot_id = s.id
                   AND s.deleted_at IS NULL AND x.deleted_at IS NULL AND s.parent_bot_id IS NULL AND x.parent_bot_id IS NULL
                   AND x.role IN ('specialist','executor'))
             OR EXISTS (SELECT 1 FROM bots s JOIN projects p ON p.id = s.project_id JOIN bots x ON x.project_id = p.id
                 WHERE s.id = {from} AND x.id = {to} AND {has_reply}
                   AND p.mode = 'expert' AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
                   AND s.deleted_at IS NULL AND x.deleted_at IS NULL AND s.parent_bot_id IS NULL AND x.parent_bot_id IS NULL
                   AND s.role IN ('executor','advisor') AND x.role = 'specialist'
                   AND EXISTS (SELECT 1 FROM relay_requests r WHERE r.from_bot_id = x.id AND r.to_bot_id = s.id
                       AND (r.state IN ('pending','delivered') OR r.answered_at >= strftime('%Y-%m-%dT%H:%M:%fZ','now','-24 hours') OR r.notified_at >= strftime('%Y-%m-%dT%H:%M:%fZ','now','-24 hours'))))
         END)`

func RelayAllowedSQL(from, to, auth string) string {
	has := func(item string) string {
		return "instr(',' || " + auth + " || ',', ',' || " + item + " || ',') > 0"
	}
	return strings.NewReplacer(
		"{from}", from, "{to}", to, "{auth}", auth,
		"{has_specialist}", has("'specialist:' || p.id"),
		"{has_deputy}", has("'deputy:' || p.id"),
		"{has_reply}", has("'reply:' || p.id"),
	).Replace(relayAllowedTemplate)
}

func QueuedTurnGrantsOKSQL(turn string) string {
	return "NOT EXISTS (SELECT 1 FROM turns gt JOIN conversations gc ON gc.id = gt.conversation_id JOIN messages gm ON gm.turn_id = gt.id\n" +
		"           WHERE gt.id = " + turn + " AND gt.queue_class = 'relay' AND gm.role = 'user' AND gm.relay_from IS NOT NULL AND gm.relay_unverified = 0\n" +
		"             AND NOT " + RelayAllowedSQL("gm.relay_from", "gc.bot_id", "gm.relay_auth") + ")"
}
