package account

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
)

type unknownStoreFields struct {
	root     map[string]json.RawMessage
	prefs    map[string]json.RawMessage
	groups   map[string]map[string]json.RawMessage
	teams    map[string]map[string]json.RawMessage
	accounts map[string]map[string]json.RawMessage
}

func (u *unknownStoreFields) isEmpty() bool {
	return len(u.root) == 0 && len(u.prefs) == 0 && len(u.groups) == 0 && len(u.teams) == 0 && len(u.accounts) == 0
}

func (u *unknownStoreFields) pruneGroup(groupID string) {
	if len(u.groups) == 0 {
		return
	}
	delete(u.groups, groupID)
	if len(u.groups) == 0 {
		u.groups = nil
	}
}

func (u *unknownStoreFields) pruneAccounts(accountIDs ...string) {
	if len(u.accounts) == 0 || len(accountIDs) == 0 {
		return
	}
	for _, id := range accountIDs {
		delete(u.accounts, id)
	}
	if len(u.accounts) == 0 {
		u.accounts = nil
	}
}

var (
	knownKeysOnce     sync.Once
	knownRootKeys     map[string]struct{}
	knownPrefKeys     map[string]struct{}
	knownGroupKeys    map[string]struct{}
	knownTeamKeys    map[string]struct{}
	knownAccountKeys  map[string]struct{}
)

func initKnownKeys() {
	knownKeysOnce.Do(func() {
		knownRootKeys = collectStructJSONKeys(reflect.TypeOf(storeFile{}))
		knownPrefKeys = collectStructJSONKeys(reflect.TypeOf(Preferences{}))
		knownGroupKeys = collectStructJSONKeys(reflect.TypeOf(Group{}))
		knownTeamKeys = collectStructJSONKeys(reflect.TypeOf(Team{}))
		knownAccountKeys = collectStructJSONKeys(reflect.TypeOf(AccountRecord{}))
	})
}

func collectStructJSONKeys(t reflect.Type) map[string]struct{} {
	out := make(map[string]struct{})
	walkStructJSONKeys(t, out)
	return out
}

func walkStructJSONKeys(t reflect.Type, out map[string]struct{}) {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Ptr {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				walkStructJSONKeys(ft, out)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		out[name] = struct{}{}
	}
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cp := make(json.RawMessage, len(raw))
	copy(cp, raw)
	return cp
}

func extractUnknownMapKeys(obj map[string]json.RawMessage, known map[string]struct{}) map[string]json.RawMessage {
	var extra map[string]json.RawMessage
	for k, v := range obj {
		if _, ok := known[k]; ok {
			continue
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage)
		}
		extra[k] = cloneRawMessage(v)
	}
	return extra
}

func extractUnknownSliceByID(rawSlice json.RawMessage, known map[string]struct{}) map[string]map[string]json.RawMessage {
	trimmed := bytes.TrimSpace(rawSlice)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil
	}
	var out map[string]map[string]json.RawMessage
	for _, item := range items {
		rawID, ok := item["id"]
		if !ok {
			continue
		}
		var id string
		if err := json.Unmarshal(rawID, &id); err != nil || strings.TrimSpace(id) == "" {
			continue
		}
		extra := extractUnknownMapKeys(item, known)
		if len(extra) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]map[string]json.RawMessage)
		}
		out[id] = extra
	}
	return out
}

// captureUnknownStoreFields records JSON keys unrecognized by the current build across top-level,
// preferences, groups, and accounts so future/other-edition fields survive load-modify-save cycles.
func captureUnknownStoreFields(raw []byte) unknownStoreFields {
	initKnownKeys()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil || len(root) == 0 {
		return unknownStoreFields{}
	}
	var unk unknownStoreFields
	unk.root = extractUnknownMapKeys(root, knownRootKeys)
	if rawPrefs, ok := root["preferences"]; ok {
		var prefObj map[string]json.RawMessage
		if err := json.Unmarshal(rawPrefs, &prefObj); err == nil {
			unk.prefs = extractUnknownMapKeys(prefObj, knownPrefKeys)
		}
	}
	if rawGroups, ok := root["groups"]; ok {
		unk.groups = extractUnknownSliceByID(rawGroups, knownGroupKeys)
	}
	if rawTeams, ok := root["teams"]; ok {
		unk.teams = extractUnknownSliceByID(rawTeams, knownTeamKeys)
	}
	if rawAccounts, ok := root["accounts"]; ok {
		unk.accounts = extractUnknownSliceByID(rawAccounts, knownAccountKeys)
	}
	return unk
}

func mergeUnknownIntoSliceByID(rawSlice json.RawMessage, extraByID map[string]map[string]json.RawMessage, known map[string]struct{}) (json.RawMessage, error) {
	if len(extraByID) == 0 {
		return rawSlice, nil
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(rawSlice, &items); err != nil {
		return rawSlice, nil
	}
	changed := false
	for _, item := range items {
		rawID, ok := item["id"]
		if !ok {
			continue
		}
		var id string
		if err := json.Unmarshal(rawID, &id); err != nil || id == "" {
			continue
		}
		extra := extraByID[id]
		if len(extra) == 0 {
			continue
		}
		for k, v := range extra {
			if _, isKnown := known[k]; isKnown {
				continue
			}
			item[k] = v
			changed = true
		}
	}
	if !changed {
		return rawSlice, nil
	}
	merged, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(merged), nil
}

// marshalStoreFileWithUnknown serializes data while re-attaching preserved unknown fields.
func marshalStoreFileWithUnknown(data storeFile, unk unknownStoreFields, compact bool) ([]byte, error) {
	if unk.isEmpty() {
		if compact {
			return json.Marshal(data)
		}
		return json.MarshalIndent(data, "", "  ")
	}
	initKnownKeys()
	baseBytes, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(baseBytes, &root); err != nil {
		return nil, err
	}
	for k, v := range unk.root {
		if _, isKnown := knownRootKeys[k]; isKnown {
			continue
		}
		root[k] = v
	}
	if len(unk.prefs) > 0 {
		var prefObj map[string]json.RawMessage
		if rawPrefs, ok := root["preferences"]; ok {
			_ = json.Unmarshal(rawPrefs, &prefObj)
		}
		if prefObj == nil {
			prefObj = make(map[string]json.RawMessage, len(unk.prefs))
		}
		for k, v := range unk.prefs {
			if _, isKnown := knownPrefKeys[k]; isKnown {
				continue
			}
			prefObj[k] = v
		}
		mergedPrefs, err := json.Marshal(prefObj)
		if err != nil {
			return nil, err
		}
		root["preferences"] = json.RawMessage(mergedPrefs)
	}
	if len(unk.groups) > 0 {
		if rawGroups, ok := root["groups"]; ok {
			mergedGroups, err := mergeUnknownIntoSliceByID(rawGroups, unk.groups, knownGroupKeys)
			if err != nil {
				return nil, err
			}
			root["groups"] = mergedGroups
		}
	}
	if len(unk.accounts) > 0 {
		if rawAccounts, ok := root["accounts"]; ok {
			mergedAccounts, err := mergeUnknownIntoSliceByID(rawAccounts, unk.accounts, knownAccountKeys)
			if err != nil {
				return nil, err
			}
			root["accounts"] = mergedAccounts
		}
	}
	if len(unk.teams) > 0 {
		merged, err := mergeUnknownIntoSliceByID(root["teams"], unk.teams, knownTeamKeys)
		if err != nil {
			return nil, err
		}
		root["teams"] = merged
	}
	if compact {
		return json.Marshal(root)
	}
	return json.MarshalIndent(root, "", "  ")
}
