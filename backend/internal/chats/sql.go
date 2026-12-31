package chats

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// SQL is the store of chats on Flow's database.
type SQL struct{ DB *sql.DB }

// ErrNotFound is the store's answer for a missing row.
var ErrNotFound = errors.New("chats: not found")

const columns = `id, title, created_at, updated_at, running, failed, waiting_msg, followed_seq, answered_seq,
	seen_seq, removed_at`

func scan(sc interface{ Scan(...any) error }) (Chat, error) {
	var c Chat
	var created, updated string
	var removed sql.NullString
	err := sc.Scan(&c.ID, &c.Title, &created, &updated, &c.Running, &c.Failed, &c.WaitingMsg,
		&c.FollowedSeq, &c.AnsweredSeq, &c.SeenSeq, &removed)
	c.CreatedAt, c.UpdatedAt = store.Parse(created), store.Parse(updated)
	c.RemovedAt = store.ParseNull(removed)
	return c, err
}

// Unread reports whether an answer arrived after the owner last saw the chat.
func (c Chat) Unread() bool { return c.AnsweredSeq > c.SeenSeq }

// Insert adds one chat.
func (s SQL) Insert(ctx context.Context, c Chat) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO chats (`+columns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Title, store.Format(c.CreatedAt), store.Format(c.UpdatedAt), c.Running, c.Failed,
		c.WaitingMsg, c.FollowedSeq, c.AnsweredSeq, c.SeenSeq, store.Null(c.RemovedAt))
	return err
}

// Get reads one chat; a removed one is not found.
func (s SQL) Get(ctx context.Context, id string) (Chat, error) {
	c, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM chats WHERE id = ? AND removed_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Chat{}, ErrNotFound
	}
	return c, err
}

// List reads the live chats, newest first (updated_at, ties by id), at most limit.
func (s SQL) List(ctx context.Context, limit int) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE removed_at IS NULL
		ORDER BY updated_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Running reads the live chats an answer is being produced for.
func (s SQL) Running(ctx context.Context) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE running = 1 AND removed_at IS NULL
		ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Removed reads the chats waiting for their sandbox cleanup, the longest removed first.
func (s SQL) Removed(ctx context.Context) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE removed_at IS NOT NULL
		ORDER BY removed_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Update writes the chat's mutable fields by id, ErrNotFound when there is none.
func (s SQL) Update(ctx context.Context, c Chat) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET title = ?, updated_at = ?, running = ?, failed = ?,
		waiting_msg = ?, followed_seq = ?, answered_seq = ?, seen_seq = ?, removed_at = ? WHERE id = ?`,
		c.Title, store.Format(c.UpdatedAt), c.Running, c.Failed, c.WaitingMsg,
		c.FollowedSeq, c.AnsweredSeq, c.SeenSeq, store.Null(c.RemovedAt), c.ID)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetFollowed records how far the chat's follower processed its log: one write per processed event.
func (s SQL) SetFollowed(ctx context.Context, id string, seq int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET followed_seq = ? WHERE id = ?`, seq, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetAsked records the run's question as on file at seq: its message.user is processed, so a turn end from here on
// may be its answer's. The write records the progress with it, one write for the one event.
func (s SQL) SetAsked(ctx context.Context, id string, seq int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET waiting_msg = '', followed_seq = ? WHERE id = ?`, seq, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetAnswered records the turn end at seq: no answer runs any more, the last answer's event is the seq, updated_at
// moves and failed says whether the turn ended in error or was lost. One write, so a restart in between never loses
// the end.
func (s SQL) SetAnswered(ctx context.Context, id string, seq int64, failed bool, at time.Time) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET running = 0, failed = ?, followed_seq = ?, answered_seq = ?,
		updated_at = ? WHERE id = ?`, failed, seq, seq, store.Format(at), id)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetFailed records that the chat's run ended without a turn end: no answer runs any more and the last one failed,
// answered_seq staying the follower's. seen_seq goes below it, so the chat reads unread until seen even when the unit
// died before it logged anything new.
func (s SQL) SetFailed(ctx context.Context, id string, at time.Time) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET running = 0, failed = 1, answered_seq = followed_seq,
		seen_seq = MIN(seen_seq, followed_seq - 1), updated_at = ? WHERE id = ?`, store.Format(at), id)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetSeen records how far the owner saw the chat.
func (s SQL) SetSeen(ctx context.Context, id string, seq int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET seen_seq = ? WHERE id = ?`, seq, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// SetRemoved takes the chat out of the list: removed_at alone, never another field another request wrote since it
// was read.
func (s SQL) SetRemoved(ctx context.Context, id string, at time.Time) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE chats SET removed_at = ? WHERE id = ? AND removed_at IS NULL`,
		store.Format(at), id)
	if err != nil {
		return err
	}
	return affected(res)
}

// Beyond lists the live chats past the newest keep ones, oldest first: the ones eviction takes.
func (s SQL) Beyond(ctx context.Context, keep int) ([]Chat, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+columns+` FROM chats WHERE removed_at IS NULL
		ORDER BY updated_at DESC, id DESC LIMIT -1 OFFSET ?`, keep)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAll(rows)
}

// Delete removes one chat, ErrNotFound when there is none.
func (s SQL) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM chats WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// InsertProposal stores one proposal of a live chat: ErrNotFound when the chat is unknown or removed (the insert
// and the check are one statement, so a chat removed in between leaves no proposal behind).
func (s SQL) InsertProposal(ctx context.Context, p Proposal) error {
	items, err := json.Marshal(p.Items)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `INSERT INTO chat_proposals (id, chat_id, action, items, created_at)
		SELECT ?, id, ?, ?, ? FROM chats WHERE id = ? AND removed_at IS NULL`,
		p.ID, string(p.Action), string(items), store.Format(p.CreatedAt), p.ChatID)
	if err != nil {
		return err
	}
	return affected(res)
}

// Proposal reads one proposal of the chat; one of another chat is not found.
func (s SQL) Proposal(ctx context.Context, chatID, id string) (Proposal, error) {
	var p Proposal
	var action, items, created string
	var applied, results sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT id, chat_id, action, items, created_at, applied_at, results
		FROM chat_proposals WHERE id = ? AND chat_id = ?`, id, chatID).
		Scan(&p.ID, &p.ChatID, &action, &items, &created, &applied, &results)
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	p.Action, p.CreatedAt, p.AppliedAt = apitypes.ChatProposalAction(action), store.Parse(created),
		store.ParseNull(applied)
	if err := json.Unmarshal([]byte(items), &p.Items); err != nil {
		return Proposal{}, err
	}
	if results.Valid {
		if err := json.Unmarshal([]byte(results.String), &p.Results); err != nil {
			return Proposal{}, err
		}
	}
	return p, nil
}

// ClaimProposal marks the proposal applied at at, only while it is not: false when another apply claimed it first.
// The one statement is what makes an apply happen once, whatever races it; a session_create, which may be applied
// again, only takes its first apply's time from it.
func (s SQL) ClaimProposal(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE chat_proposals SET applied_at = ? WHERE id = ? AND applied_at IS NULL`,
		store.Format(at), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetProposalResults records a claimed proposal's results; ErrNotFound when its chat (and with it the proposal) went
// meanwhile.
func (s SQL) SetProposalResults(ctx context.Context, id string, results []apitypes.ChatProposalResult) error {
	raw, err := json.Marshal(results)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE chat_proposals SET results = ? WHERE id = ?`, string(raw), id)
	if err != nil {
		return err
	}
	return affected(res)
}

func scanAll(rows *sql.Rows) ([]Chat, error) {
	var out []Chat
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// affected is ErrNotFound for a statement that touched no row.
func affected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
