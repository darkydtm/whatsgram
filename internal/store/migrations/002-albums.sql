CREATE TABLE bridge_album (
	id INTEGER PRIMARY KEY,
	platform TEXT NOT NULL,
	remote_chat TEXT NOT NULL,
	remote_author TEXT NOT NULL,
	group_id TEXT NOT NULL,
	deadline_ms INTEGER NOT NULL,
	UNIQUE(platform,remote_chat,remote_author,group_id)
);
CREATE TABLE bridge_album_member (
	inbox_id INTEGER PRIMARY KEY REFERENCES bridge_inbox(id) ON DELETE CASCADE,
	album_id INTEGER NOT NULL REFERENCES bridge_album(id),
	late INTEGER NOT NULL,
	source_order INTEGER
);
CREATE INDEX bridge_album_members_order ON bridge_album_member(album_id,late,source_order,inbox_id);
CREATE INDEX bridge_outbox_inbox_state ON bridge_outbox(inbox_id,state);
