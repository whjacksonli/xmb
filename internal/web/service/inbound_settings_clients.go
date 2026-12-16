package service

import (
	"encoding/json"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/database/model"
	"github.com/whjacksonli/xmb/v2/internal/util/common"
)

func ParseInboundSettingsClients(settings string) ([]model.Client, error) {
	trimmed := strings.TrimSpace(settings)
	if trimmed == "" || trimmed == "null" {
		return nil, common.NewError("inbound settings is empty")
	}

	var payload struct {
		Clients json.RawMessage `json:"clients"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, err
	}
	if len(payload.Clients) == 0 || string(payload.Clients) == "null" {
		return nil, nil
	}

	var clients []model.Client
	if err := json.Unmarshal(payload.Clients, &clients); err != nil {
		return nil, err
	}
	return clients, nil
}

func settingsField(settings, key string) any {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(settings), &top) != nil {
		return nil
	}
	var value any
	_ = json.Unmarshal(top[key], &value)
	return value
}

func settingsObject(settings string) (map[string]any, bool) {
	var fields map[string]any
	if json.Unmarshal([]byte(settings), &fields) != nil {
		return nil, false
	}
	return fields, true
}

func encodeSettings(fields map[string]any) (string, error) {
	out, err := json.MarshalIndent(fields, "", "  ")
	return string(out), err
}

func rewriteSettingsClients(settings string, edit func(clients []any) bool) (string, bool) {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(settings), &parsed); err != nil {
		return settings, false
	}
	clients, ok := parsed["clients"].([]any)
	if !ok || !edit(clients) {
		return settings, false
	}
	out, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return settings, false
	}
	return string(out), true
}

func stampClientTimestamps(clients, stored []any, now int64) bool {
	storedCreated := make(map[string]int64, len(stored))
	storedUpdated := make(map[string]int64, len(stored))
	for _, entry := range stored {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		email, ok := m["email"].(string)
		if !ok {
			continue
		}
		switch v := m["created_at"].(type) {
		case float64:
			storedCreated[email] = int64(v)
		case int64:
			storedCreated[email] = v
		}
		switch v := m["updated_at"].(type) {
		case float64:
			storedUpdated[email] = int64(v)
		case int64:
			storedUpdated[email] = v
		}
	}
	changed := false
	for _, entry := range clients {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		email, _ := m["email"].(string)
		if _, has := m["created_at"]; !has {
			if v := storedCreated[email]; v > 0 {
				m["created_at"] = v
			} else {
				m["created_at"] = now
			}
			changed = true
		}
		if _, has := m["updated_at"]; !has {
			if v := storedUpdated[email]; v > 0 {
				m["updated_at"] = v
				changed = true
			}
		}
	}
	return changed
}
