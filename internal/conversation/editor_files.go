package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/files"
)

type selectedFile struct {
	files.Selected
	Current bool `json:"selected_this_turn,omitempty"`
}

type fileSelection struct {
	Files []selectedFile `json:"files"`
}

func (m Message) selectedIDs() []string {
	var ids []string
	for _, card := range m.Cards {
		if card.Type != "selected_files" {
			continue
		}
		var selection fileSelection
		if json.Unmarshal(card.Data, &selection) == nil {
			for _, file := range selection.Files {
				ids = append(ids, file.FileID)
			}
		}
	}
	return ids
}

func editorSelection(ctx context.Context, tx *sql.Tx, scene string, self Participant, id int64, ids []string) ([]Card, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	binding := files.Binding{UserID: self.UserID}
	switch scene {
	case BuyRequest:
		draft, err := buyrequest.ConversationDraft(ctx, tx, id, self.UserID, self.guestHash)
		if err != nil {
			return nil, err
		}
		binding.DraftID, binding.TargetID, binding.Purpose = draft.ID, draft.TargetUserID, files.Trade
	case TimeListing:
		if self.UserID == 0 {
			return nil, files.ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	items, err := files.ResolveSelected(ctx, tx, binding, ids)
	if err != nil {
		return nil, err
	}
	selection := fileSelection{Files: make([]selectedFile, 0, len(items))}
	for _, item := range items {
		selection.Files = append(selection.Files, selectedFile{Selected: item})
	}
	card, err := makeCard("selected_files", selection)
	return []Card{card}, err
}

func readSelectedFiles(ctx context.Context, tx *sql.Tx, id, inputID int64) ([]selectedFile, error) {
	rows, err := tx.QueryContext(ctx, `SELECT f.value,m.id FROM conversation_messages m,json_each(m.cards) c,json_each(c.value,'$.data.files') f
		WHERE m.conversation_id=? AND m.id<=? AND m.client_message_id IS NOT NULL AND c.value->>'$.type'='selected_files' ORDER BY m.id,f.key`, id, inputID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []selectedFile
	positions := map[string]int{}
	for rows.Next() {
		var raw []byte
		var file selectedFile
		var source int64
		if err := rows.Scan(&raw, &source); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			return nil, err
		}
		file.Current = source == inputID
		if i, ok := positions[file.FileID]; ok {
			result[i] = file
		} else {
			positions[file.FileID] = len(result)
			result = append(result, file)
		}
	}
	return result, rows.Err()
}

func (state replyState) permitsFiles(ids []string, purpose string, bound []string) bool {
	for _, id := range ids {
		if !slices.Contains(bound, id) && !slices.ContainsFunc(state.selected, func(f selectedFile) bool { return f.FileID == id && f.Purpose == purpose }) {
			return false
		}
	}
	return true
}
