package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"time-trading-server/internal/buyrequest"
)

var ErrEditorVersion = errors.New("editor contents have changed")

type buyerTerms struct {
	Draft         buyrequest.BuyRequest
	Pricing       buyrequest.Pricing
	TimeConfirmed bool
}

func termsOf(editor buyrequest.Editor) buyerTerms {
	return buyerTerms{editor.BuyRequest, editor.Pricing, editor.TimeSelection.Confirmed}
}

func editorVersion(contents any) (string, error) {
	data, err := json.Marshal(contents)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func makeEditorCard(kind string, editor, contents any) (Card, error) {
	card, err := makeCard(kind, editor)
	if err != nil {
		return Card{}, err
	}
	card.Version, err = editorVersion(contents)
	return card, err
}

func checkEditorVersion(data json.RawMessage, contents any) error {
	var in struct {
		ExpectedVersion string `json:"expected_version"`
	}
	if err := decodeFields(data, &in); err != nil || in.ExpectedVersion == "" {
		return ErrInvalid
	}
	current, err := editorVersion(contents)
	if err != nil {
		return err
	}
	if in.ExpectedVersion != current {
		return ErrEditorVersion
	}
	return nil
}

func turnVersion(cards []Card) (string, error) {
	if len(cards) == 0 {
		return "", nil
	}
	if cards[0].Type == "seller_profile" {
		return editorVersion(cards[0].Data)
	}
	return cards[0].Version, nil
}
