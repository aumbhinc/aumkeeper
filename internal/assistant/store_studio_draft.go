package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// StoreStudioDraft is proposed public copy only. It cannot set workspace,
// publication state, slug, contact details, prices or checkout configuration.
type StoreStudioDraft struct {
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
}

// DecodeStoreStudioDraft validates untrusted model output. The caller must
// still render using escaped templates and obtain merchant approval.
func DecodeStoreStudioDraft(raw json.RawMessage) (StoreStudioDraft, error) {
	var draft StoreStudioDraft
	invalid := errors.New("assistant: invalid storefront draft")
	if len(raw) > 16384 || !utf8.Valid(raw) {
		return draft, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&draft); err != nil {
		return StoreStudioDraft{}, invalid
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return StoreStudioDraft{}, invalid
	}
	draft.DisplayName = strings.TrimSpace(draft.DisplayName)
	draft.Description = strings.TrimSpace(draft.Description)
	if !validStoreCopy(draft.DisplayName, 100) || !validStoreCopy(draft.Description, 1000) {
		return StoreStudioDraft{}, invalid
	}
	return draft, nil
}

func validStoreCopy(s string, limit int) bool {
	if s == "" || utf8.RuneCountInString(s) > limit || strings.ContainsAny(s, "<>") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
