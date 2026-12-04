INSERT INTO bridge_album(platform,remote_chat,remote_author,group_id,deadline_ms)
SELECT DISTINCT i.platform, json_extract(i.payload,'$.Chat'), json_extract(i.payload,'$.Target.Author'), json_extract(i.payload,'$.Group.ID'), CAST(strftime('%s','now') AS INTEGER)*1000+2000
FROM bridge_inbox i
WHERE json_type(i.payload,'$.Group')='object'
	AND json_type(i.payload,'$.Group.ID')='text'
	AND length(json_extract(i.payload,'$.Group.ID')) BETWEEN 1 AND 256
	AND json_type(i.payload,'$.Target.Author')='text'
	AND json_extract(i.payload,'$.Kind')='message.create'
	AND json_type(i.payload,'$.Media')='object'
ON CONFLICT(platform,remote_chat,remote_author,group_id) DO NOTHING;

INSERT INTO bridge_album_member(inbox_id,album_id,late,source_order)
SELECT i.id, a.id, 0,
	CASE
		WHEN json_type(i.payload,'$.Group.Index')='integer' AND json_extract(i.payload,'$.Group.Index') BETWEEN 0 AND 2147483647 THEN json_extract(i.payload,'$.Group.Index')
		WHEN i.platform='telegram' AND length(json_extract(i.payload,'$.Target.ID')) BETWEEN 1 AND 18 AND json_extract(i.payload,'$.Target.ID') NOT GLOB '*[^0-9]*' THEN CAST(json_extract(i.payload,'$.Target.ID') AS INTEGER)
		ELSE NULL
	END
FROM bridge_inbox i
JOIN bridge_album a ON a.platform=i.platform AND a.remote_chat=json_extract(i.payload,'$.Chat') AND a.remote_author=json_extract(i.payload,'$.Target.Author') AND a.group_id=json_extract(i.payload,'$.Group.ID')
WHERE json_type(i.payload,'$.Group')='object' AND json_extract(i.payload,'$.Kind')='message.create' AND json_type(i.payload,'$.Media')='object'
ON CONFLICT(inbox_id) DO NOTHING;
