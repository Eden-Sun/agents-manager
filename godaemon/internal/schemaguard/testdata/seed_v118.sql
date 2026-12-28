INSERT INTO projects(id,path,label,host,created_at) VALUES
 ('p-local','/l','local','local','2026-12-01T00:00:00.000Z'),
 ('p-far','/f','far','far','2026-12-01T00:00:00.000Z'),
 ('p-moved','/m','moved','old-host','2026-12-01T00:00:00.000Z'),
 ('p-gone','/g','gone','far','2026-12-01T00:00:00.000Z');
INSERT INTO projects(id,path,label,host,created_at,handed_off_to) VALUES
 ('p-handed','/h','handed','far','2026-12-01T00:00:00.000Z','mac');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES
 ('live-local','p-local','A','claude','t1','2026-12-01T00:00:00.000Z',NULL),
 ('live-far','p-far','A','codex','t2','2026-12-01T00:00:00.000Z',NULL),
 ('del-local','p-local','B','claude','t3','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('del-far-unmarked','p-far','B','agy','t4','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('del-far-purged','p-far','C','grok','t5','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('del-far-owed','p-far','D','claude','t6','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('del-moved','p-moved','A','claude','t7','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('live-moved','p-moved','B','claude','t8','2026-12-01T00:00:00.000Z',NULL),
 ('del-gone','p-gone','A','claude','t9','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z'),
 ('del-handed','p-handed','A','claude','t10','2026-12-01T00:00:00.000Z','2026-12-02T00:00:00.000Z');
INSERT INTO remote_bot_dir_purges(bot_id,host,purged_at,attempts,last_error,next_attempt_at,updated_at) VALUES
 ('del-far-purged','far','2026-12-02T00:01:00.000Z',2,NULL,NULL,'2026-12-02T00:01:00.000Z'),
 ('del-far-owed','far',NULL,3,'Permission denied','2026-12-02T01:00:00.000Z','2026-12-02T00:55:00.000Z'),
 ('no-such-bot','far',NULL,1,'orphan',NULL,'2026-12-02T00:55:00.000Z');
UPDATE projects SET host='new-host' WHERE id='p-moved';
UPDATE projects SET deleted_at='2026-12-03T00:00:00.000Z' WHERE id='p-gone';
UPDATE remote_bot_dir_purges SET updated_at='2026-12-03T00:00:00.000Z' WHERE bot_id IN ('del-moved','del-gone');
INSERT INTO conversations(id,bot_id,created_at) VALUES ('c1','live-local','2026-12-01T00:00:00.000Z'),('c2','live-far','2026-12-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at,ended_at) VALUES ('r1','live-local','stopped','2026-12-01T00:00:00.000Z','2026-12-01T09:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at,prompt_text) VALUES
 ('t1','c1','r1','web','completed','ok','q1','2026-12-01T01:00:00.000Z','2026-12-01T01:01:00.000Z','hello'),
 ('t2','c2',NULL,'web','queued','pending','q2','2026-12-01T02:00:00.000Z',NULL,'排隊中');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at,relay_auth,sent_via) VALUES
 ('m1','c1','t1','user','hello','web','2026-12-01T01:00:00.000Z',NULL,'send_now'),
 ('m2','c1','t1','assistant','世界''s "reply"','hook','2026-12-01T01:01:00.000Z',NULL,NULL),
 ('m3','c2','t2','user','排隊中','web','2026-12-01T02:00:00.000Z','manager',NULL);
INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_run_id,to_turn_id,state,created_at,track,cluster,cluster_key) VALUES
 ('rr1','live-local','live-far','x1','do','[]',NULL,'t2','delivered','2026-12-01T02:00:00.000Z','trk',NULL,NULL),
 ('rr2','live-far','live-local','x2','done','[]','r1','t1','notified','2026-12-01T01:00:00.000Z',NULL,'auto:x','{"kind":"claude"}');
INSERT INTO identity_prefs(host,kind,identity,disabled,updated_at) VALUES ('local','agy','ag1',1,'2026-12-01T00:00:00.000Z'),('far','claude','cc1',0,'2026-12-01T00:00:00.000Z');
