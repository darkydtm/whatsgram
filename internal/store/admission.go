package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

type Cursor struct {
	NextOffset int64
	Epoch      string
}

func (s *Store) Cursor(ctx context.Context, stream string) (Cursor, error) {
	var c Cursor
	err := s.db.QueryRowContext(ctx, "SELECT next_offset,epoch FROM bridge_cursor WHERE stream=?", stream).Scan(&c.NextOffset, &c.Epoch)
	if err == sql.ErrNoRows {
		return Cursor{}, ErrNoWork
	}
	return c, safe(err)
}
func refKey(ref domain.MessageRef) string {
	data, _ := json.Marshal([]string{string(ref.Platform), ref.Chat, ref.Author, ref.ID})
	return string(data)
}
func admissionKey(e domain.Event) string {
	author, id := "", ""
	if e.Target != nil {
		author = e.Target.Author
		id = e.Target.ID
	}
	data, _ := json.Marshal([]string{string(e.Source), e.Chat, author, id, e.Actor, e.Key, e.Version.StreamEpoch})
	return string(data)
}
func (s *Store) Accept(ctx context.Context, e domain.Event) (domain.Admission, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Admission{}, safe(err)
	}
	defer tx.Rollback()
	a, err := s.accept(ctx, tx, e)
	if err != nil {
		return domain.Admission{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Admission{}, safe(err)
	}
	return a, nil
}
func (s *Store) accept(ctx context.Context, tx *sql.Tx, e domain.Event) (domain.Admission, error) {
	if e.InboxID != 0 || e.Validate() != nil {
		return domain.Admission{}, ErrInvalid
	}
	payload, err := marshalEvent(e)
	if err != nil || len(payload) > domain.MaxEncodedEventBytes {
		return domain.Admission{}, ErrInvalid
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	key := admissionKey(e)
	var id int64
	var previous, previousState string
	err = tx.QueryRowContext(ctx, "SELECT id,digest,state FROM bridge_inbox WHERE platform=? AND dedupe_key=?", e.Source, key).Scan(&id, &previous, &previousState)
	if err == nil {
		if previous != digest && e.Group != nil {
			legacy := e
			legacy.Group = nil
			if legacyPayload, err := marshalEvent(legacy); err == nil && previous == fmt.Sprintf("%x", sha256.Sum256(legacyPayload)) {
				digest = previous
				var inFlight, pending int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE state IN ('leased','sending','uncertain','blocked','succeeded') OR send_started_at_ms IS NOT NULL), COUNT(*) FILTER (WHERE state='pending') FROM bridge_outbox WHERE inbox_id=?`, id).Scan(&inFlight, &pending); err != nil {
					return domain.Admission{}, safe(err)
				}
				if inFlight == 0 && (previousState == "pending" || previousState == "leased" || (previousState == "done" && pending > 0)) {
					if err := enrollAlbum(ctx, tx, e, id); err != nil {
						return domain.Admission{}, err
					}
				}
			}
		}
		if previous != digest && previousState != "done" && previousState != "quarantined" {
			return domain.Admission{}, ErrConflict
		}
		return domain.Admission{InboxID: id}, nil
	}
	if err != sql.ErrNoRows {
		return domain.Admission{}, safe(err)
	}
	var count, bytes int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(length(payload)),0) FROM bridge_inbox WHERE state IN ('pending','leased','quarantined')").Scan(&count, &bytes); err != nil {
		return domain.Admission{}, safe(err)
	}
	if count >= int64(s.options.MaxInboxCount) || int64(len(payload)) > s.options.MaxInboxBytes-bytes {

		if err := evictQuarantined(ctx, tx, int64(len(payload)), s.options); err != nil {
			return domain.Admission{}, err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(length(payload)),0) FROM bridge_inbox WHERE state IN ('pending','leased','quarantined')").Scan(&count, &bytes); err != nil {
			return domain.Admission{}, safe(err)
		}
		if count >= int64(s.options.MaxInboxCount) || int64(len(payload)) > s.options.MaxInboxBytes-bytes {
			return domain.Admission{}, ErrSaturated
		}
	}
	target := string(e.Source) + ":" + e.Chat
	if e.Target != nil {
		target = refKey(*e.Target)
	}
	state := "pending"
	if !e.Kind.Known() {
		state = "quarantined"
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO bridge_inbox(platform,dedupe_key,event_kind,target_key,payload,digest,state,available_at_ms) VALUES (?,?,?,?,?,?,?,?)", e.Source, key, e.Kind, target, payload, digest, state, time.Now().UnixMilli())
	if err != nil {
		return domain.Admission{}, safe(err)
	}
	id, err = result.LastInsertId()
	if err != nil {
		return domain.Admission{}, safe(err)
	}
	if e.Group != nil {
		if err := enrollAlbum(ctx, tx, e, id); err != nil {
			return domain.Admission{}, err
		}
	}
	return domain.Admission{Inserted: true, InboxID: id}, nil
}

func enrollAlbum(ctx context.Context, tx *sql.Tx, e domain.Event, inboxID int64) error {
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO bridge_album(platform,remote_chat,remote_author,group_id,deadline_ms) VALUES (?,?,?,?,?) ON CONFLICT(platform,remote_chat,remote_author,group_id) DO NOTHING`, e.Source, e.Chat, e.Target.Author, e.Group.ID, now+1000); err != nil {
		return safe(err)
	}
	var order any
	if e.Group.Index != nil {
		order = int64(*e.Group.Index)
	} else if e.Source == domain.Telegram {
		if value, err := strconv.ParseInt(e.Target.ID, 10, 64); err == nil && value >= 0 {
			order = value
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO bridge_album_member(inbox_id,album_id,late,source_order) SELECT ?,id,CASE WHEN ?>=deadline_ms THEN 1 ELSE 0 END,? FROM bridge_album WHERE platform=? AND remote_chat=? AND remote_author=? AND group_id=? ON CONFLICT(inbox_id) DO NOTHING`, inboxID, now, order, e.Source, e.Chat, e.Target.Author, e.Group.ID)
	return safe(err)
}

func evictQuarantined(ctx context.Context, tx *sql.Tx, needBytes int64, options Options) error {
	for {
		var count, bytes int64
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(length(payload)),0) FROM bridge_inbox WHERE state IN ('pending','leased','quarantined')").Scan(&count, &bytes); err != nil {
			return safe(err)
		}
		if count < int64(options.MaxInboxCount) && needBytes <= options.MaxInboxBytes-bytes {
			return nil
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM bridge_inbox WHERE id=(SELECT id FROM bridge_inbox WHERE state='quarantined' ORDER BY id LIMIT 1)")
		if err != nil {
			return safe(err)
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return safe(err)
		}
		if removed == 0 {

			return nil
		}
	}
}

func (s *Store) ResetCursor(ctx context.Context, stream, epoch string) error {
	if stream == "" || epoch == "" || len(epoch) > 256 {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return safe(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO bridge_cursor(stream,next_offset,epoch) VALUES (?,0,?) ON CONFLICT(stream) DO UPDATE SET next_offset=0,epoch=excluded.epoch", stream, epoch); err != nil {
		return safe(err)
	}
	return safe(tx.Commit())
}

func (s *Store) AcceptTelegramBatch(ctx context.Context, events []domain.Event, nextOffset int64, epoch string) error {
	if nextOffset < 0 || epoch == "" || len(epoch) > 256 || len(events) > s.options.MaxInboxCount {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return safe(err)
	}
	defer tx.Rollback()
	var current int64
	var previous string
	err = tx.QueryRowContext(ctx, "SELECT next_offset,epoch FROM bridge_cursor WHERE stream='telegram'").Scan(&current, &previous)
	if err == nil && (epoch != previous || nextOffset < current) {
		return ErrConflict
	}
	if err != nil && err != sql.ErrNoRows {
		return safe(err)
	}
	for _, e := range events {
		if e.Source != domain.Telegram || e.Version.StreamEpoch != epoch {
			return ErrInvalid
		}
		if _, err := s.accept(ctx, tx, e); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO bridge_cursor(stream,next_offset,epoch) VALUES ('telegram',?,?) ON CONFLICT(stream) DO UPDATE SET next_offset=excluded.next_offset,epoch=excluded.epoch", nextOffset, epoch)
	if err != nil {
		return safe(err)
	}
	return safe(tx.Commit())
}
