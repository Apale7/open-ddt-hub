package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStorePreservesUnknownFieldsAcrossLoadModifySave(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")

	// Seed a store.json containing future schema fields across top-level, preferences, groups, and accounts.
	initial := map[string]any{
		"version":               5,
		"default_groups_seeded": true,
		"seeded_channels":       []string{"7road_classic", "qqgame_classic", "4399_classic"},
		"future_root_section": map[string]any{
			"enabled": true,
			"items":   []string{"alpha", "beta"},
		},
		"groups": []map[string]any{
			{
				"id":                "grp_keep",
				"name":              "经典 4 区",
				"channel":           "7road_classic",
				"server_key":        "classic_4",
				"collapsed":         false,
				"sort_order":        1,
				"future_group_icon": "star",
			},
			{
				"id":                "grp_drop",
				"name":              "待删除分组",
				"channel":           "7road_classic",
				"server_key":        "classic_5",
				"collapsed":         false,
				"sort_order":        2,
				"future_group_icon": "trash",
			},
		},
		"accounts": []map[string]any{
			{
				"id":                "acc_keep",
				"group_id":          "grp_keep",
				"channel":           "7road_classic",
				"username":          "tester_a",
				"remark":            "大号",
				"sort_order":        1,
				"future_acct_badge": "vip99",
			},
		},
		"preferences": map[string]any{
			"flash_quality":      "high",
			"font_enhance":       true,
			"future_pref_flag":   true,
			"future_pref_nested": map[string]any{"threshold": 42},
		},
	}
	rawIn, err := json.MarshalIndent(initial, "", "  ")
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(storePath, rawIn, 0o600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Modify a known preference & delete grp_drop to force saveLocked().
	if _, err := st.UpdatePreferences(func(p *Preferences) {
		p.GlobalMute = true
	}); err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if err := st.DeleteGroup("grp_drop"); err != nil {
		t.Fatalf("DeleteGroup: %v", err)
	}

	rawOut, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read saved store.json: %v", err)
	}
	var saved map[string]any
	if err := json.Unmarshal(rawOut, &saved); err != nil {
		t.Fatalf("parse saved store.json: %v", err)
	}

	// Version 5 must NOT be regressed back to 4.
	if ver, _ := saved["version"].(float64); int(ver) != 5 {
		t.Fatalf("expected version=5 preserved, got %v", saved["version"])
	}

	// Top-level unknown object preserved.
	futureRoot, ok := saved["future_root_section"].(map[string]any)
	if !ok || futureRoot["enabled"] != true {
		t.Fatalf("expected future_root_section preserved, got %#v", saved["future_root_section"])
	}

	// Preferences unknown fields preserved alongside updated known field.
	prefs, ok := saved["preferences"].(map[string]any)
	if !ok {
		t.Fatalf("missing preferences object")
	}
	if prefs["global_mute"] != true {
		t.Fatalf("expected global_mute=true, got %#v", prefs["global_mute"])
	}
	if prefs["future_pref_flag"] != true {
		t.Fatalf("expected future_pref_flag preserved, got %#v", prefs["future_pref_flag"])
	}
	nested, ok := prefs["future_pref_nested"].(map[string]any)
	if !ok || nested["threshold"] != float64(42) {
		t.Fatalf("expected future_pref_nested preserved, got %#v", prefs["future_pref_nested"])
	}

	// Group & account unknown fields preserved for surviving items.
	groups, _ := saved["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("expected 1 remaining group, got %d", len(groups))
	}
	g0, _ := groups[0].(map[string]any)
	if g0["id"] != "grp_keep" || g0["future_group_icon"] != "star" {
		t.Fatalf("expected grp_keep future_group_icon=star preserved, got %#v", g0)
	}
	accounts, _ := saved["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("expected 1 remaining account, got %d", len(accounts))
	}
	a0, _ := accounts[0].(map[string]any)
	if a0["id"] != "acc_keep" || a0["future_acct_badge"] != "vip99" {
		t.Fatalf("expected acc_keep future_acct_badge=vip99 preserved, got %#v", a0)
	}
}
