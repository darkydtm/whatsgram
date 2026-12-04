UPDATE bridge_outbox
SET state=CASE WHEN send_started_at_ms IS NULL THEN 'superseded' ELSE 'uncertain' END,
	error_class=CASE WHEN send_started_at_ms IS NOT NULL THEN 'uncertain' ELSE error_class END
WHERE state='pending' AND topic_generation<>(SELECT topic_generation FROM bridge_chat WHERE id=bridge_outbox.chat_id);

UPDATE bridge_album_member
SET source_order=CAST((SELECT json_extract(payload,'$.Target.ID') FROM bridge_inbox WHERE id=bridge_album_member.inbox_id) AS INTEGER)
WHERE source_order IS NULL AND EXISTS (
	SELECT 1 FROM bridge_inbox i
	WHERE i.id=bridge_album_member.inbox_id AND i.platform='telegram'
		AND json_type(i.payload,'$.Target.ID')='text'
		AND length(json_extract(i.payload,'$.Target.ID'))=19
		AND json_extract(i.payload,'$.Target.ID') NOT GLOB '*[^0-9]*'
		AND json_extract(i.payload,'$.Target.ID')<='9223372036854775807'
);
