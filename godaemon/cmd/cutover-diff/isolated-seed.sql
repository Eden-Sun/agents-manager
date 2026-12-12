PRAGMA busy_timeout = 10000;
PRAGMA foreign_keys = ON;
BEGIN IMMEDIATE;

CREATE TEMP TABLE pick AS SELECT
    (SELECT id FROM bots WHERE project_id = 'pa' AND parent_bot_id IS NULL ORDER BY rowid LIMIT 1) AS a,
    (SELECT id FROM bots WHERE project_id = 'pb' AND parent_bot_id IS NULL ORDER BY rowid LIMIT 1) AS b;

INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at)
    VALUES ('SEEDBOTDELETED', 'pa', 'old <one>', 'claude', 'seed-unused', '2026-01-01T00:00:00.000Z', '2026-02-01T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) SELECT 'SEEDCONVA', a, '2026-01-01T00:00:00.000Z' FROM pick WHERE 1
    ON CONFLICT (bot_id) DO NOTHING;
INSERT INTO conversations (id, bot_id, created_at) SELECT 'SEEDCONVB', b, '2026-01-01T00:00:00.000Z' FROM pick WHERE 1
    ON CONFLICT (bot_id) DO NOTHING;
INSERT INTO conversations (id, bot_id, created_at) VALUES ('SEEDCONVD', 'SEEDBOTDELETED', '2026-01-01T00:00:00.000Z');

CREATE TEMP TABLE conv AS SELECT
    (SELECT id FROM conversations WHERE bot_id = (SELECT a FROM pick)) AS a,
    (SELECT id FROM conversations WHERE bot_id = (SELECT b FROM pick)) AS b;

INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, completed_at)
    SELECT 'SEEDTURN1', a, 'web', 'completed', 'ok', '2026-03-01T00:00:00.000Z', '2026-03-01T00:01:00.000Z' FROM conv;

WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 620)
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, relay_from, created_at)
    SELECT printf('SEEDMSGA%05d', i), conv.a, CASE WHEN i > 600 THEN 'SEEDTURN1' END,
        CASE i % 3 WHEN 0 THEN 'user' WHEN 1 THEN 'assistant' ELSE 'system' END,
        CASE i % 5
            WHEN 0 THEN 'the reply <b>&amp;</b> ' || i || ' 100% a_b x;y'
            WHEN 1 THEN '對話的內容 ' || i || char(10) || char(9) || '"quoted" \slash'
            WHEN 2 THEN 'line' || char(8232) || 'separator ' || char(128512) || ' ' || i
            WHEN 3 THEN 'control ' || char(1) || char(127) || ' end ' || i
            ELSE replace(hex(zeroblob(9000)), '00', 'ae') || i END,
        CASE i % 3 WHEN 0 THEN 'web' WHEN 1 THEN 'hook' ELSE 'system' END, 0,
        CASE WHEN i % 60 = 0 THEN pick.b END,
        strftime('%Y-%m-%dT%H:%M:%fZ', '2026-03-01', '+' || (i / 2) || ' seconds')
    FROM n, conv, pick;
INSERT INTO messages (id, conversation_id, role, content, source, incomplete, terminal_snapshot, attachments_json, created_at)
    SELECT 'SEEDMSGB1', b, 'assistant', 'a finished answer from the second bot', 'hook', 0, NULL, '[{"id":"x","name":"a&b.png"}]', '2026-03-02T00:00:00.000Z' FROM conv
    UNION ALL
    SELECT 'SEEDMSGB2', b, 'assistant', 'a finished answer from the second', 'terminal_fallback', 1, 'screen', NULL, '2026-03-02T00:00:01.000Z' FROM conv;
INSERT INTO messages (id, conversation_id, role, content, source, created_at)
    VALUES ('SEEDMSGD1', 'SEEDCONVD', 'user', 'a message kept after the bot was deleted', 'web', '2026-01-02T00:00:00.000Z');

INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('bot:seed', 'draft <text> & more', 3, '2026-03-01T00:00:00.000Z');
INSERT INTO intents (id, kind, subject_id, payload_json, status, last_error, created_at, updated_at, expires_at)
    VALUES ('SEEDINTENT1', 'seed', 'subject', '{"n": 1.0}', 'done', NULL, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', '2026-03-02T00:00:00.000Z');
INSERT INTO identity_prefs (host, kind, identity, disabled, updated_at) VALUES ('seedhost', 'claude', 'seed1', 1, '2026-03-01T00:00:00.000Z');
INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('seedhost', 'grok', 1, '2026-03-01T00:00:00.000Z');
INSERT INTO bot_update_restart (bot_id, requested_at) SELECT a, '2026-03-01T00:00:00.000Z' FROM pick;
INSERT INTO panes (pane_id, host, cwd, kind, project_id, foreground, listen_ports, last_revision, last_output_at, first_seen, last_seen, owned_by, label)
    VALUES ('seed:1', 'local', '/tmp/pa', 'service', 'pa', 'node', '[3000]', 7, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', 'user', 'web'),
           ('seed:2', 'local', '/tmp', 'shell', NULL, NULL, NULL, NULL, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z', 'none', NULL);

WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3)
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, next_due, enabled, code_no, created_at, updated_at)
    SELECT 'SEEDSCHED' || i, CASE i WHEN 3 THEN 'pb' ELSE 'pa' END, CASE i WHEN 3 THEN pick.b ELSE pick.a END, 'daily ' || i, 'run <it>', 'daily', 'Asia/Taipei',
        '{"time":"09:00"}', '2099-01-0' || i || 'T01:00:00.000Z', i % 2, 900 + i, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z'
    FROM n, pick;
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 130)
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, outcome, outcome_summary, created_at, updated_at)
    SELECT printf('SEEDOCC%04d', i), 'SEEDSCHED1', 'scheduled', strftime('%Y-%m-%dT%H:%M:%fZ', '2026-03-01', '+' || i || ' hours'), 1, pick.a, 'run <it>', 'done', 'success', 'ok & done',
        strftime('%Y-%m-%dT%H:%M:%fZ', '2026-03-01', '+' || i || ' hours'), strftime('%Y-%m-%dT%H:%M:%fZ', '2026-03-01', '+' || i || ' hours')
    FROM n, pick;

INSERT INTO lineage_sessions (id, project_id, line, session_id, context_tokens, input_tokens, cached_input_tokens, output_tokens, state, summary, created_at, updated_at)
    VALUES ('SEEDLIN1', 'pa', 'main', 'sess-a', 1000, 3000, 1000, 50, 'checkpoint', 'kept <here>', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z'),
           ('SEEDLIN2', 'pa', 'main', 'sess-b', NULL, 0, 0, 0, 'retired', NULL, '2026-03-01T00:00:00.000Z', '2026-03-02T00:00:00.000Z'),
           ('SEEDLIN3', 'pa', 'side.line', 'sess-c', NULL, 0, 0, 0, 'active', NULL, '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z');
INSERT INTO lineage_claims (id, project_id, line, mode, base_session_id, state, created_at, updated_at)
    VALUES ('SEEDCLAIM1', 'pa', 'main', 'fork', 'sess-a', 'open', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z');

INSERT INTO supervisor_approvals (id, supervisor_id, requester, purpose, scope, target_commit, status, request_reason, created_at, updated_at)
    VALUES ('SEEDAPPR1', 'AGM', 'seed <bot>', 'restart', 'daemon', 'abc123', 'approved', 'because', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z'),
           ('SEEDAPPR2', 'AGM', 'seed', 'rebuild', 'daemon', NULL, 'pending', NULL, '2026-03-02T00:00:00.000Z', '2026-03-02T00:00:00.000Z');
INSERT INTO supervisor_notes (id, supervisor_id, kind, body, created_at)
    VALUES ('SEEDNOTE1', 'AGM', 'approval_decision', '{"approval_id":"SEEDAPPR1","decision":"approved","by":"user","score":12.50,"ratio":1.0,"tiny":1e-7,"big":9007199254740993}', '2026-03-01T01:00:00.000Z');
INSERT INTO supervisor_leases (resource, owner, approval_id, fence, acquired_at, expires_at) VALUES
    ('seed-held', 'seed', 'SEEDAPPR1', 4, '2026-03-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z'),
    ('seed-expired', 'seed', NULL, 5, '2026-03-01T00:00:00.000Z', '2026-03-02T00:00:00.000Z')
    ON CONFLICT (resource) DO NOTHING;
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 8)
INSERT INTO supervisor_incidents (id, supervisor_id, kind, resource, status, detail_json, occurrences, first_seen_at, last_seen_at, resolved_at)
    SELECT 'SEEDINC' || i, 'AGM', 'host_disconnected', 'seedhost' || i, CASE WHEN i < 4 THEN 'open' ELSE 'resolved' END,
        CASE i % 3 WHEN 0 THEN '{"ticks":3,"load":2.50,"big":9007199254740993}' WHEN 1 THEN '{}' ELSE '{"why":"a<b","list":[1,null]}' END, i,
        '2026-03-0' || i || 'T00:00:00.000Z', '2026-03-0' || i || 'T00:00:00.000Z', CASE WHEN i < 4 THEN NULL ELSE '2026-03-09T00:00:00.000Z' END
    FROM n;
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 520)
INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, ownership_json, created_at, updated_at)
    SELECT printf('SEEDASG%05d', i), 'AGM', pick.a, 'seed-' || i, 'task <' || i || '>',
        CASE i % 4 WHEN 0 THEN 'completed' WHEN 1 THEN 'awaiting_review' WHEN 2 THEN 'blocked' ELSE 'failed' END,
        CASE i % 2 WHEN 0 THEN '["a/b.go"]' END,
        strftime('%Y-%m-%dT%H:%M:%fZ', '2026-03-01', '+' || (i / 2) || ' minutes'), '2026-03-03T00:00:00.000Z'
    FROM n, pick;
INSERT INTO supervisor_reviews (id, supervisor_id, assignment_id, decision, from_status, to_status, actor, reason, created_at)
    VALUES ('SEEDREV1', 'AGM', 'SEEDASG00520', 'accept', 'awaiting_review', 'completed', 'user', 'fine & good', '2026-03-03T00:00:00.000Z');

INSERT INTO ledger_items (id, project_id, code_no, source_message_id, ordinal, title, created_at, updated_at)
    VALUES ('SEEDLEDGER1', 'pa', 9001, 'SEEDMSGA00620', 0, 'owed <thing>', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z');
COMMIT;
