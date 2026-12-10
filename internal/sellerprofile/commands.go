package sellerprofile

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/files"
	"time-trading-server/internal/llm"
)

var (
	ErrCommandInput    = errors.New("invalid profile command")
	ErrCommandID       = errors.New("profile command id reused")
	ErrUndoUnavailable = errors.New("profile command cannot be undone")
	ErrUndoConflict    = errors.New("edited fields have changed since command")
)
var commandIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type CommandInput struct {
	ClientCommandID string   `json:"client_command_id"`
	Text            string   `json:"text"`
	SelectedFileIDs []string `json:"selected_file_ids,omitempty"`
}
type UndoInput struct {
	ClientCommandID string `json:"client_command_id"`
}
type CommandResult struct {
	Status        string   `json:"status"`
	Receipt       string   `json:"receipt"`
	ChangedFields []string `json:"changed_fields,omitempty"`
	Handoff       bool     `json:"handoff"`
	UndoID        string   `json:"undo_id,omitempty"`
}

type Commands struct {
	db    *sql.DB
	now   func() time.Time
	parse func(context.Context, int64, agent.ProfileFixInput) (agent.ProfileFixOutput, error)
}

func NewCommands(db *sql.DB, runtime *agent.Runtime) *Commands {
	s := &Commands{db: db, now: time.Now}
	if runtime != nil {
		s.parse = func(ctx context.Context, owner int64, in agent.ProfileFixInput) (agent.ProfileFixOutput, error) {
			return runtime.ForActor(agent.Actor{UserID: owner}).ProfileFix(ctx, in)
		}
	}
	return s
}

type reversal struct {
	Expected commandPatch `json:"expected"`
	Restore  commandPatch `json:"restore"`
}

type storedCommand struct {
	hash   string
	result CommandResult
	undo   []byte
}

func lookupCommand(ctx context.Context, q files.Reader, owner int64, id string) (*storedCommand, error) {
	var row storedCommand
	var raw []byte
	var undone bool
	err := q.QueryRowContext(ctx, `SELECT request_hash,receipt,undo_data,undone FROM profile_commands WHERE user_id=? AND client_command_id=?`, owner, id).Scan(&row.hash, &raw, &row.undo, &undone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &row.result); err != nil {
		return nil, err
	}
	switch {
	case undone:
		row.result = CommandResult{Status: "undone", Receipt: "已撤销这条指令的修改。"}
	case len(row.undo) > 0:
		row.result.UndoID = id
	}
	return &row, nil
}

func replay(row *storedCommand, hash string) (CommandResult, error) {
	if row.hash != hash {
		return CommandResult{}, ErrCommandID
	}
	return row.result, nil
}
func reminder(reason string) CommandResult {
	if reason == "" {
		reason = "可以换个说法，或去首页和经纪人聊。"
	}
	return CommandResult{Status: "reminder", Receipt: "这一句没有执行。" + strings.Join(strings.Fields(reason), " "), Handoff: true}
}

func (s *Commands) snapshot(ctx context.Context, owner int64, ids []string) (Values, []files.Selected, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Values{}, nil, err
	}
	defer tx.Rollback()
	current, err := currentValues(ctx, tx, owner)
	if err != nil {
		return Values{}, nil, err
	}
	selected, err := files.ResolveSelected(ctx, tx, files.Binding{UserID: owner}, ids)
	if err != nil {
		return Values{}, nil, err
	}
	return current, selected, tx.Commit()
}

func (s *Commands) Run(ctx context.Context, owner int64, in CommandInput) (CommandResult, error) {
	in.Text = strings.TrimSpace(in.Text)
	if !commandIDPattern.MatchString(in.ClientCommandID) || in.Text == "" || utf8.RuneCountInString(in.Text) > 2000 || !files.ValidIDs(in.SelectedFileIDs, 11) {
		return CommandResult{}, ErrCommandInput
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return CommandResult{}, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	row, err := lookupCommand(ctx, s.db, owner, in.ClientCommandID)
	if err != nil {
		return CommandResult{}, err
	}
	if row != nil {
		return replay(row, hash)
	}
	before, selected, err := s.snapshot(ctx, owner, in.SelectedFileIDs)
	if err != nil {
		return CommandResult{}, err
	}
	if s.parse == nil {
		return CommandResult{}, llm.ErrNotConfigured
	}
	now := s.now()
	out, err := s.parse(ctx, owner, modelInput(in.Text, before, selected, now))
	if err != nil {
		return CommandResult{}, err
	}
	target, notes, planErr := planCommand(in.Text, before, selected, out, now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CommandResult{}, err
	}
	defer tx.Rollback()
	inserted, err := tx.ExecContext(ctx, `INSERT INTO profile_commands(user_id,client_command_id,request_hash) VALUES(?,?,?) ON CONFLICT(user_id,client_command_id) DO NOTHING`, owner, in.ClientCommandID, hash)
	if err != nil {
		return CommandResult{}, err
	}
	n, err := inserted.RowsAffected()
	if err != nil {
		return CommandResult{}, err
	}
	if n == 0 {
		row, err := lookupCommand(ctx, tx, owner, in.ClientCommandID)
		if err != nil {
			return CommandResult{}, err
		}
		return replay(row, hash)
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT edit_profile"); err != nil {
		return CommandResult{}, err
	}
	var result CommandResult
	var undo *reversal
	if planErr == nil {
		result, undo, planErr = s.apply(ctx, tx, owner, before, target, notes, out.Handoff)
	}
	if planErr != nil {
		reason := problemText(planErr)
		if reason == "" {
			return CommandResult{}, planErr
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO edit_profile"); err != nil {
			return CommandResult{}, err
		}
		result = reminder(reason)
	}
	if _, err := tx.ExecContext(ctx, "RELEASE edit_profile"); err != nil {
		return CommandResult{}, err
	}
	var undoData *string
	if undo != nil {
		data, err := json.Marshal(undo)
		if err != nil {
			return CommandResult{}, err
		}
		undoData = new(string(data))
		if _, err := tx.ExecContext(ctx, `UPDATE profile_commands SET undo_data=NULL WHERE user_id=? AND undo_data IS NOT NULL`, owner); err != nil {
			return CommandResult{}, err
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return CommandResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE profile_commands SET receipt=?,undo_data=? WHERE user_id=? AND client_command_id=?`, string(data), undoData, owner, in.ClientCommandID); err != nil {
		return CommandResult{}, err
	}
	if undo != nil {
		result.UndoID = in.ClientCommandID
	}
	return result, tx.Commit()
}

func (s *Commands) apply(ctx context.Context, tx *sql.Tx, owner int64, before, target Values, notes []string, handoff bool) (CommandResult, *reversal, error) {
	proposed := between(before, target)
	if len(proposed.fields()) == 0 {
		if handoff {
			return reminder(""), nil, nil
		}
		return reminder("当前资料里没有可执行的新改动。"), nil, nil
	}
	current, err := currentValues(ctx, tx, owner)
	if err != nil {
		return CommandResult{}, nil, err
	}
	if !reflect.DeepEqual(before, current) {
		return CommandResult{}, nil, commandProblem("资料刚刚有更新，请按当前资料重试。")
	}
	if err := proposed.save(ctx, tx, owner, current, s.now()); err != nil {
		return CommandResult{}, nil, err
	}
	after, err := currentValues(ctx, tx, owner)
	if err != nil {
		return CommandResult{}, nil, err
	}
	actual := between(current, after)
	fields := actual.fields()
	if len(fields) == 0 {
		return reminder("当前资料已经是这个设置。"), nil, nil
	}
	receipt := fmt.Sprintf("已改%d处：%s。", len(fields), strings.Join(fields, "、"))
	if len(notes) > 2 {
		notes = []string{fmt.Sprintf("%s等%d段，详见排班", notes[0], len(notes))}
	}
	if actual.ExpectedHourlyRateCents != nil {
		notes = append(notes, fmt.Sprintf("挂牌价 ¥%d/时", *actual.ExpectedHourlyRateCents/100))
	}
	if len(notes) > 0 {
		receipt += strings.Join(notes, "，") + "。"
	}
	if handoff {
		receipt += "其他问题可以去首页和经纪人聊。"
	}
	return CommandResult{Status: "applied", Receipt: receipt, ChangedFields: fields, Handoff: handoff}, &reversal{Expected: actual, Restore: between(after, current)}, nil
}

func (s *Commands) Undo(ctx context.Context, owner int64, in UndoInput) (CommandResult, error) {
	if !commandIDPattern.MatchString(in.ClientCommandID) {
		return CommandResult{}, ErrCommandInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CommandResult{}, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `UPDATE profile_commands SET undone=1 WHERE user_id=? AND client_command_id=? AND undo_data IS NOT NULL RETURNING undo_data`, owner, in.ClientCommandID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		row, err := lookupCommand(ctx, tx, owner, in.ClientCommandID)
		if err != nil {
			return CommandResult{}, err
		}
		if row != nil && row.result.Status == "undone" {
			return row.result, nil
		}
		return CommandResult{}, ErrUndoUnavailable
	}
	if err != nil {
		return CommandResult{}, err
	}
	var undo reversal
	if err := json.Unmarshal(raw, &undo); err != nil {
		return CommandResult{}, err
	}
	current, err := currentValues(ctx, tx, owner)
	if err != nil {
		return CommandResult{}, err
	}
	if !undo.Expected.matches(current) {
		return CommandResult{}, ErrUndoConflict
	}
	if err := undo.Restore.save(ctx, tx, owner, current, s.now()); err != nil {
		if problemText(err) != "" {
			return CommandResult{}, ErrUndoConflict
		}
		return CommandResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE profile_commands SET undo_data=NULL WHERE user_id=? AND client_command_id=?`, owner, in.ClientCommandID); err != nil {
		return CommandResult{}, err
	}
	return CommandResult{Status: "undone", Receipt: "已撤销这条指令的修改。"}, tx.Commit()
}
