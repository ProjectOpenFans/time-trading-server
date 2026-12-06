package conversation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation/discussion"
)

const guestMatch = "guest_hash IN (SELECT value FROM json_each(?))"
const memberMatch = "(user_id = ? OR " + guestMatch + ")"

func commit[T any](tx *sql.Tx, result T) (T, error) {
	if err := tx.Commit(); err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func (s *Service) Create(ctx context.Context, actor Actor, sceneID string) (Detail, string, error) {
	if _, ok := scenes[sceneID]; !ok || sceneID == Discussion || actor.UserID < 0 {
		return Detail{}, "", ErrInvalid
	}
	return s.create(ctx, actor, sceneID)
}

func (s *Service) CreateDiscussion(ctx context.Context, firstID, secondID int64) (Detail, error) {
	if firstID <= 0 || secondID <= 0 || firstID == secondID {
		return Detail{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	id, err := discussion.Create(ctx, tx, firstID, secondID, time.Now())
	if err != nil {
		return Detail{}, err
	}
	detail, err := s.readDetail(ctx, tx, Actor{UserID: firstID}, id)
	if err != nil {
		return Detail{}, err
	}
	return commit(tx, detail)
}

func (s *Service) Delete(ctx context.Context, actor Actor, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockConversation(ctx, tx, id); err != nil {
		return err
	}
	_, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return err
	}
	if scene != BuyRequest && scene != TimeListing {
		return ErrNotFound
	}
	if scene == BuyRequest {
		if err := buyrequest.DeleteConversationDraft(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM conversations WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func guestCredential(ctx context.Context, tx *sql.Tx, actor Actor) (hash, issued string, err error) {
	err = tx.QueryRowContext(ctx, "SELECT guest_hash FROM conversation_participants WHERE "+guestMatch+
		" ORDER BY guest_hash LIMIT 1", actor.guestHashes()).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		issued = rand.Text()
		return auth.GuestTokenHash(issued), issued, nil
	}
	return hash, "", err
}

func (s *Service) create(ctx context.Context, actor Actor, sceneID string) (Detail, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, "", err
	}
	defer tx.Rollback()
	spec := scenes[sceneID]
	now := time.Now().UnixMicro()
	var id int64
	err = tx.QueryRowContext(ctx, "INSERT INTO conversations (scene, title, created_at, last_activity_at) VALUES (?, ?, ?, ?) RETURNING id",
		sceneID, spec.title, now, now).Scan(&id)
	if err != nil {
		return Detail{}, "", err
	}
	selfKind := "user"
	var hash, issued string
	if actor.UserID == 0 {
		selfKind = "guest"
		hash, issued, err = guestCredential(ctx, tx, actor)
		if err != nil {
			return Detail{}, "", err
		}
		if issued != "" {
			actor.GuestTokens = []string{issued}
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_participants (conversation_id, position, kind, user_id, guest_hash)
		VALUES (?, 1, ?, nullif(?, 0), nullif(?, '')), (?, 2, 'broker',NULL,NULL)`, id, selfKind, actor.UserID, hash, id)
	if err != nil {
		return Detail{}, "", err
	}
	if spec.open != nil {
		if err := spec.open(ctx, tx, id, actor.UserID, hash); err != nil {
			return Detail{}, "", err
		}
	}
	result, err := s.readDetail(ctx, tx, actor, id)
	if err != nil {
		return Detail{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return Detail{}, "", err
	}
	return result, issued, nil
}

func ClaimGuests(ctx context.Context, tx *sql.Tx, userID int64, tokens []string) error {
	if userID <= 0 {
		return ErrInvalid
	}
	hashes := auth.GuestHashesJSON(tokens)
	rows, err := tx.QueryContext(ctx, `SELECT c.id, c.scene, p.guest_hash FROM conversations c
		JOIN conversation_participants p ON p.conversation_id = c.id WHERE `+guestMatch, hashes)
	if err != nil {
		return err
	}
	defer rows.Close()
	type binding struct {
		id          int64
		scene, hash string
	}
	var bindings []binding
	for rows.Next() {
		var b binding
		if err := rows.Scan(&b.id, &b.scene, &b.hash); err != nil {
			return err
		}
		bindings = append(bindings, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, b := range bindings {
		if claim := scenes[b.scene].claim; claim != nil {
			if err := claim(ctx, tx, b.id, userID, b.hash); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE conversation_participants SET kind = 'user', user_id = ?, guest_hash = NULL WHERE "+guestMatch, userID, hashes)
	return err
}
