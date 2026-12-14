package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"ddt-hub/internal/protocol"
)

func TestSpeedBattleSyncLegacyPreferences(t *testing.T) {
	// Legacy store without bg_sync_default_migrated promotes old default "off" -> "smart" once.
	t.Run("legacy_off_promoted_to_smart", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "store.json")
		data := `{"version":4,"preferences":{"background_sync_mode":"off","speed_enabled":false}}`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Preferences().BackgroundSyncMode; got != "smart" {
			t.Fatalf("expected legacy off promoted to smart, got %q", got)
		}
		// Explicitly choosing "off" after migration is preserved across reloads.
		if _, err := s.UpdatePreferences(func(p *Preferences) { p.BackgroundSyncMode = "off" }); err != nil {
			t.Fatal(err)
		}
		s2, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := s2.Preferences().BackgroundSyncMode; got != "off" {
			t.Fatalf("expected explicit off preserved after migration, got %q", got)
		}
	})

	for _, mode := range []string{"off", "smart", "always"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.json")
			data := `{"version":4,"bg_sync_default_migrated":true,"preferences":{"background_sync_mode":"` + mode + `","speed_enabled":false}}`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			open := func(want bool) *Store {
				t.Helper()
				s, err := OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				p := s.Preferences()
				if p.SpeedBattleSync != want || p.BackgroundSyncMode != mode || p.SpeedEnabled {
					t.Fatalf("guard=%v mode=%q speed=%v", p.SpeedBattleSync, p.BackgroundSyncMode, p.SpeedEnabled)
				}
				return s
			}
			s := open(true)
			if _, err := s.UpdatePreferences(func(p *Preferences) { p.SpeedBattleSync = false }); err != nil {
				t.Fatal(err)
			}
			open(false)
		})
	}
}

func TestPowerTableCustomizationOverridesCustomAndHidden(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Preferences().BackgroundSyncMode; got != "smart" {
		t.Fatalf("expected fresh store background_sync_mode=smart, got %q", got)
	}
	if st.Preferences().SpeedDisclaimerAccepted {
		t.Fatal("expected speed_disclaimer_accepted default false")
	}

	v1, v2 := 15.5, 99.25
	powers := make([]*float64, 20)
	powers[0] = &v1
	powers[19] = &v2

	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.PowerTableHiddenBuiltins = []string{"70", "invalid_id", "70"}
		p.PowerTableOverrides = map[string]PowerMethodConfig{
			"65":      {ID: "65", Label: "65°自用", WindNote: "0.44风", Powers: powers},
			"unknown": {ID: "unknown", Label: "ignored", Powers: powers},
		}
		p.PowerTableCustomMethods = []PowerMethodConfig{
			{ID: "my_lob", Label: "满抛表", WindNote: "顺+逆-", Powers: powers},
		}
		p.PowerTableMethods = []string{"70", "65", "custom_my_lob"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.PowerTableHiddenBuiltins) != 1 || updated.PowerTableHiddenBuiltins[0] != "70" {
		t.Fatalf("unexpected hidden builtins: %v", updated.PowerTableHiddenBuiltins)
	}
	if len(updated.PowerTableOverrides) != 1 || updated.PowerTableOverrides["65"].Label != "65°自用" {
		t.Fatalf("unexpected overrides: %+v", updated.PowerTableOverrides)
	}
	if len(updated.PowerTableCustomMethods) != 1 || updated.PowerTableCustomMethods[0].ID != "custom_my_lob" {
		t.Fatalf("unexpected custom methods: %+v", updated.PowerTableCustomMethods)
	}
	// Hidden built-in "70" must be excluded from active selection while custom ID is preserved.
	if len(updated.PowerTableMethods) != 2 || updated.PowerTableMethods[0] != "65" || updated.PowerTableMethods[1] != "custom_my_lob" {
		t.Fatalf("unexpected active methods: %v", updated.PowerTableMethods)
	}

	// Reload from disk and verify persistence + restore hidden built-in.
	st2, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	p2 := st2.Preferences()
	if len(p2.PowerTableCustomMethods) != 1 || p2.PowerTableOverrides["65"].Powers[0] == nil || *p2.PowerTableOverrides["65"].Powers[0] != 15.5 {
		t.Fatalf("reloaded custom/override data mismatch: %+v", p2)
	}
	restored, err := st2.UpdatePreferences(func(p *Preferences) {
		p.PowerTableHiddenBuiltins = nil
		p.PowerTableMethods = append(p.PowerTableMethods, "70")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.PowerTableHiddenBuiltins) != 0 || len(restored.PowerTableMethods) != 3 || restored.PowerTableMethods[0] != "70" {
		t.Fatalf("unexpected restored state: hidden=%v methods=%v", restored.PowerTableHiddenBuiltins, restored.PowerTableMethods)
	}
}

func TestStoreDPAPIEncryptionAndGroupCRUD(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")

	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}

	grp, err := st.CreateGroup("一至三区测试组", "classic_1_3")
	if err != nil {
		t.Fatalf("CreateGroup failed: %v", err)
	}
	if grp.ServerKey != "classic_1_3" {
		t.Fatalf("unexpected server key %q", grp.ServerKey)
	}

	secretPass := "SuperSecret#2026!"
	acc, err := st.CreateAccount(grp.ID, "player_001", secretPass, "大号烈火")
	if err != nil {
		t.Fatalf("CreateAccount failed: %v", err)
	}
	if !acc.HasPassword || acc.Remark != "大号烈火" {
		t.Fatalf("unexpected account view: %+v", acc)
	}

	// Ensure plaintext password never appears on disk
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store.json: %v", err)
	}
	if strings.Contains(string(rawDisk), secretPass) {
		t.Fatalf("plaintext password leaked to disk!")
	}

	// Re-open from disk and decrypt via DPAPI
	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	view, plainPwd, srv, err := st2.ResolveCredentials(acc.ID)
	if err != nil {
		t.Fatalf("ResolveCredentials failed: %v", err)
	}
	if view.Username != "player_001" || plainPwd != secretPass {
		t.Fatalf("credential mismatch: user=%q pwdMatch=%v", view.Username, plainPwd == secretPass)
	}
	if srv.EndpointID != "4048" {
		t.Fatalf("expected merged 1~3 server to resolve to endpoint 4048, got %s", srv.EndpointID)
	}

	// Clear remark fallback behavior
	updated, err := st2.UpdateAccount(acc.ID, "", "", "", "", true)
	if err != nil {
		t.Fatalf("UpdateAccount clear remark failed: %v", err)
	}
	if updated.Remark != "" {
		t.Fatalf("expected cleared remark, got %q", updated.Remark)
	}

	snap := st2.Snapshot()
	if len(snap.Servers) != 3 {
		t.Fatalf("expected exactly 3 merged classic servers, got %d", len(snap.Servers))
	}
}

func TestStoreSpeedPreferencesAndPresetsPersistence(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	def := st.Preferences()
	if def.SpeedEnabled || def.SpeedMultiplier != 2.0 || def.HotkeyToggleSpeed != "Alt+S" || def.SpeedScope != "all" || !def.SpeedPresetHotkeys {
		t.Fatalf("unexpected default speed prefs: %+v", def)
	}
	wantDef := []float64{2, 5, 10, 256, 0.5, 0.25}
	if len(def.SpeedPresets) != len(wantDef) {
		t.Fatalf("unexpected default speed presets: %v", def.SpeedPresets)
	}
	for i := range wantDef {
		if def.SpeedPresets[i] != wantDef[i] {
			t.Fatalf("default preset[%d] = %v, want %v (full=%v)", i, def.SpeedPresets[i], wantDef[i], def.SpeedPresets)
		}
	}

	// Custom presets preserve exact user order (deduplicated keeping first occurrence, normalized, capped at 9).
	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.SpeedEnabled = true
		p.SpeedMultiplier = 0.126 // <1 -> rounds to 0.13 (2 decimals)
		p.SpeedPresetHotkeys = false
		p.SpeedPresets = []float64{10, 0.5, 2.36, 0.5, 500, 0.002}
	})
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if updated.SpeedMultiplier != 0.13 || updated.SpeedPresetHotkeys {
		t.Fatalf("expected <1 multiplier normalized to 0.13 and preset hotkeys false, got %+v", updated)
	}
	wantPresets := []float64{10, 0.5, 2.4, 256, 0.01}
	if len(updated.SpeedPresets) != len(wantPresets) {
		t.Fatalf("expected presets %v, got %v", wantPresets, updated.SpeedPresets)
	}
	for i := range wantPresets {
		if updated.SpeedPresets[i] != wantPresets[i] {
			t.Fatalf("preset[%d] = %v, want %v (full=%v)", i, updated.SpeedPresets[i], wantPresets[i], updated.SpeedPresets)
		}
	}

	// Reopening store from disk resets SpeedEnabled=false for cold-start safety while preserving multiplier, order & hotkey toggle.
	stReload, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reload OpenStore: %v", err)
	}
	reloaded := stReload.Preferences()
	if reloaded.SpeedEnabled {
		t.Fatalf("expected cold-start SpeedEnabled=false, got true")
	}
	if reloaded.SpeedMultiplier != 0.13 || reloaded.SpeedPresetHotkeys || len(reloaded.SpeedPresets) != len(wantPresets) {
		t.Fatalf("expected saved SpeedMultiplier, SpeedPresetHotkeys & SpeedPresets preserved, got %+v", reloaded)
	}
	for i := range wantPresets {
		if reloaded.SpeedPresets[i] != wantPresets[i] {
			t.Fatalf("reloaded preset[%d] = %v, want %v", i, reloaded.SpeedPresets[i], wantPresets[i])
		}
	}

	// Legacy store.json missing speed_preset_hotkeys inherits default true while keeping existing preset order intact.
	legacyPath := filepath.Join(dir, "legacy_speed.json")
	legacyJSON := `{"version":2,"default_groups_seeded":true,"preferences":{"speed_presets":[0.5,2,8]}}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy speed json: %v", err)
	}
	stLegacy, err := OpenStore(legacyPath)
	if err != nil {
		t.Fatalf("OpenStore legacy speed: %v", err)
	}
	legPref := stLegacy.Preferences()
	if !legPref.SpeedPresetHotkeys || len(legPref.SpeedPresets) != 3 || legPref.SpeedPresets[0] != 0.5 || legPref.SpeedPresets[2] != 8 {
		t.Fatalf("expected legacy speed prefs preserved with SpeedPresetHotkeys=true, got %+v", legPref)
	}
}

func TestDefaultGroupsSeedingAndUserDeletionRespect(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")

	// 1. Brand-new store automatically seeds 3 7road Classic + QQ游戏大厅 + 2 4399 Classic default groups
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore fresh: %v", err)
	}
	snap := st.Snapshot()
	if len(snap.Groups) != 6 {
		t.Fatalf("expected 6 seeded default groups, got %d: %+v", len(snap.Groups), snap.Groups)
	}
	wantKeys := []string{"classic_1_3", "classic_4", "classic_5", "qqgame_classic", "4399_s1", "4399_s3"}
	wantNames := []string{"经典 1~3 区", "经典 4 区", "经典 5 区", "QQ游戏大厅", "4399 1-2服", "4399 3服"}
	wantChannels := []string{"7road_classic", "7road_classic", "7road_classic", "qqgame_classic", "4399_classic", "4399_classic"}
	for i := range wantKeys {
		if snap.Groups[i].ServerKey != wantKeys[i] || snap.Groups[i].Name != wantNames[i] || snap.Groups[i].Channel != wantChannels[i] {
			t.Fatalf("group[%d] = (%q, %q, %q), want (%q, %q, %q)",
				i, snap.Groups[i].Name, snap.Groups[i].Channel, snap.Groups[i].ServerKey, wantNames[i], wantChannels[i], wantKeys[i])
		}
	}

	// 2. User deletes ALL groups -> reopening store must NOT forcefully re-insert deleted groups
	for _, g := range snap.Groups {
		if err := st.DeleteGroup(g.ID); err != nil {
			t.Fatalf("DeleteGroup(%s): %v", g.ID, err)
		}
	}
	stAfterDel, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore after deleting all groups: %v", err)
	}
	if got := len(stAfterDel.Snapshot().Groups); got != 0 {
		t.Fatalf("expected 0 groups preserved after user deleted all groups, got %d", got)
	}

	// 3. Adding an account or batch with server_key when 0 groups exist auto-creates the group cleanly
	acc, err := stAfterDel.CreateAccountInServer("", "classic_5", "u_five", "pwd5", "五区新号")
	if err != nil {
		t.Fatalf("CreateAccountInServer fallback: %v", err)
	}
	batchRes, err := stAfterDel.BatchCreateAccounts("", "classic_4", []BatchAccountInput{
		{Username: "b1", Password: "p1", Remark: "一队"},
		{Username: "b2", Password: "p2", Remark: "二队"},
	})
	if err != nil || len(batchRes) != 2 {
		t.Fatalf("BatchCreateAccounts fallback: err=%v len=%d", err, len(batchRes))
	}
	snapAuto := stAfterDel.Snapshot()
	if len(snapAuto.Groups) != 2 || len(snapAuto.Accounts) != 3 {
		t.Fatalf("expected 2 auto-created groups and 3 accounts, got groups=%d accounts=%d",
			len(snapAuto.Groups), len(snapAuto.Accounts))
	}
	if acc.GroupID == "" {
		t.Fatalf("expected non-empty auto-created GroupID")
	}

	// 4. Legacy store.json without default_groups_seeded and empty groups:[] gets seeded once
	legacyPath := filepath.Join(dir, "legacy_empty.json")
	if err := os.WriteFile(legacyPath, []byte(`{"version":1,"groups":[],"accounts":[]}`), 0o600); err != nil {
		t.Fatalf("write legacy store: %v", err)
	}
	stLegacy, err := OpenStore(legacyPath)
	if err != nil {
		t.Fatalf("OpenStore legacy empty: %v", err)
	}
	if got := len(stLegacy.Snapshot().Groups); got != 6 {
		t.Fatalf("expected legacy empty store to seed 6 default groups, got %d", got)
	}
}

func TestReorderGroupsAndGroupAccountsPersistence(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	snap := st.Snapshot()
	if len(snap.Groups) != 6 {
		t.Fatalf("expected 6 seeded groups, got %d", len(snap.Groups))
	}
	g0, g1, g2, g3 := snap.Groups[0].ID, snap.Groups[1].ID, snap.Groups[2].ID, snap.Groups[3].ID

	// Add interleaved accounts across two groups
	a1, err := st.CreateAccount(g0, "a1", "p1", "G0-1")
	if err != nil {
		t.Fatalf("CreateAccount a1: %v", err)
	}
	b1, err := st.CreateAccount(g1, "b1", "p1", "G1-1")
	if err != nil {
		t.Fatalf("CreateAccount b1: %v", err)
	}
	a2, err := st.CreateAccount(g0, "a2", "p2", "G0-2")
	if err != nil {
		t.Fatalf("CreateAccount a2: %v", err)
	}
	a3, err := st.CreateAccount(g0, "a3", "p3", "G0-3")
	if err != nil {
		t.Fatalf("CreateAccount a3: %v", err)
	}
	b2, err := st.CreateAccount(g1, "b2", "p2", "G1-2")
	if err != nil {
		t.Fatalf("CreateAccount b2: %v", err)
	}

	// Reorder groups: [g3, g2, g0, g1]
	if err := st.ReorderGroups([]string{g3, g2, g0, g1}); err != nil {
		t.Fatalf("ReorderGroups: %v", err)
	}
	// Reorder accounts in g0: [a3, a1, a2]
	if err := st.ReorderGroupAccounts(g0, []string{a3.ID, a1.ID, a2.ID}); err != nil {
		t.Fatalf("ReorderGroupAccounts: %v", err)
	}

	// Reopen from disk to verify persistence
	reloaded, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore reload: %v", err)
	}
	gotSnap := reloaded.Snapshot()

	if gotSnap.Groups[0].ID != g3 || gotSnap.Groups[1].ID != g2 || gotSnap.Groups[2].ID != g0 || gotSnap.Groups[3].ID != g1 {
		t.Fatalf("unexpected group order after reload: %+v", gotSnap.Groups)
	}

	var g0Accs, g1Accs []string
	for _, acc := range gotSnap.Accounts {
		switch acc.GroupID {
		case g0:
			g0Accs = append(g0Accs, acc.ID)
		case g1:
			g1Accs = append(g1Accs, acc.ID)
		}
	}
	if len(g0Accs) != 3 || g0Accs[0] != a3.ID || g0Accs[1] != a1.ID || g0Accs[2] != a2.ID {
		t.Fatalf("unexpected g0 account order: %v (want [%s %s %s])", g0Accs, a3.ID, a1.ID, a2.ID)
	}
	if len(g1Accs) != 2 || g1Accs[0] != b1.ID || g1Accs[1] != b2.ID {
		t.Fatalf("expected g1 accounts untouched in relative order, got %v", g1Accs)
	}
}

func TestHeightGuidesPreferencesAndUnifiedHotkeyToggle(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	def := st.Preferences()
	if def.HeightGuidesEnabled || def.HeightGuidesDivisions != 3 || def.HotkeyToggleGuides != "Alt+G" {
		t.Fatalf("unexpected default height guide prefs: %+v", def)
	}

	for _, div := range []int{3, 4, 5, 6} {
		updated, err := st.UpdatePreferences(func(p *Preferences) {
			p.HeightGuidesEnabled = true
			p.HeightGuidesDivisions = div
		})
		if err != nil {
			t.Fatalf("UpdatePreferences(div=%d): %v", div, err)
		}
		if !updated.HeightGuidesEnabled || updated.HeightGuidesDivisions != div {
			t.Fatalf("expected height_guides_enabled=true div=%d, got %+v", div, updated)
		}
	}

	// Out-of-range division modes normalize to 3
	norm, err := st.UpdatePreferences(func(p *Preferences) {
		p.HeightGuidesDivisions = 7
	})
	if err != nil || norm.HeightGuidesDivisions != 3 {
		t.Fatalf("expected invalid division 7 normalized to 3, got %+v err=%v", norm, err)
	}

	// Unified hotkey preserves whichever guide subset the user enabled in Settings:
	// 1. Height-only -> hide -> height-only restored
	_, _ = st.UpdatePreferences(func(p *Preferences) {
		p.GuidesEnabled = false
		p.HeightGuidesEnabled = true
	})
	off1, err := st.ToggleGuidesByHotkey()
	if err != nil || off1.GuidesEnabled || off1.HeightGuidesEnabled {
		t.Fatalf("expected both guides off after hotkey toggle, got %+v err=%v", off1, err)
	}
	// Reload from disk before toggling back on to verify mask persistence across restarts
	stReload, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore reload: %v", err)
	}
	on1, err := stReload.ToggleGuidesByHotkey()
	if err != nil || on1.GuidesEnabled || !on1.HeightGuidesEnabled {
		t.Fatalf("expected height-only restored after hotkey toggle, got %+v err=%v", on1, err)
	}

	// 2. Both enabled -> hide -> both restored
	_, _ = stReload.UpdatePreferences(func(p *Preferences) {
		p.GuidesEnabled = true
		p.HeightGuidesEnabled = true
	})
	off2, err := stReload.ToggleGuidesByHotkey()
	if err != nil || off2.GuidesEnabled || off2.HeightGuidesEnabled {
		t.Fatalf("expected both guides off, got %+v err=%v", off2, err)
	}
	on2, err := stReload.ToggleGuidesByHotkey()
	if err != nil || !on2.GuidesEnabled || !on2.HeightGuidesEnabled {
		t.Fatalf("expected both guides restored, got %+v err=%v", on2, err)
	}

	// 3. Fresh store with neither enabled defaults hotkey toggle to horizontal guides
	fresh, err := OpenStore(filepath.Join(dir, "fresh.json"))
	if err != nil {
		t.Fatalf("OpenStore fresh: %v", err)
	}
	onFresh, err := fresh.ToggleGuidesByHotkey()
	if err != nil || !onFresh.GuidesEnabled || onFresh.HeightGuidesEnabled {
		t.Fatalf("expected fresh toggle to turn on horizontal guides only, got %+v err=%v", onFresh, err)
	}
}

func TestMultiChannelMigrationAndQQGameOptionalPassword(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")

	// 1. Seed a legacy store.json containing:
	//    - a legacy 7road group without "channel" field
	//    - a future unknown channel group with custom server_key ("s999") that MUST NOT be reset to classic_4!
	legacyJSON := `{
  "version": 1,
  "default_groups_seeded": true,
  "groups": [
    {"id": "grp_legacy", "name": "老七道分组", "server_key": "classic_1_3", "sort_order": 1},
    {"id": "grp_future", "name": "未来4399怀旧服", "channel": "4399_classic", "server_key": "s999_custom", "sort_order": 2}
  ],
  "accounts": [
    {"id": "acc_legacy", "group_id": "grp_legacy", "username": "old7road", "enc_password": "", "sort_order": 1}
  ]
}`
	if err := os.WriteFile(storePath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy store.json: %v", err)
	}

	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore migration failed: %v", err)
	}
	snap := st.Snapshot()
	if len(snap.Channels) != 3 {
		t.Fatalf("expected 3 supported channels in snapshot, got %d", len(snap.Channels))
	}
	if len(snap.Groups) != 3 {
		t.Fatalf("expected 2 migrated groups (already having a 4399 group) + 1 auto-seeded QQ游戏大厅 group, got %d: %+v", len(snap.Groups), snap.Groups)
	}
	if snap.Groups[0].Channel != "7road_classic" || snap.Groups[0].ServerKey != "classic_1_3" {
		t.Fatalf("legacy group failed to migrate to 7road_classic: %+v", snap.Groups[0])
	}
	if snap.Groups[1].Channel != "4399_classic" || snap.Groups[1].ServerKey != "s999_custom" {
		t.Fatalf("custom 4399 channel server_key was mutated! got %+v", snap.Groups[1])
	}
	if snap.Groups[2].Channel != "qqgame_classic" || snap.Groups[2].Name != "QQ游戏大厅" || snap.Groups[2].ServerKey != "qqgame_classic" {
		t.Fatalf("expected auto-seeded default QQ游戏大厅 group on upgrade, got %+v", snap.Groups[2])
	}
	// Deleting the auto-seeded QQ游戏大厅 group must persist across reopen (never re-inserted).
	if err := st.DeleteGroup(snap.Groups[2].ID); err != nil {
		t.Fatalf("DeleteGroup(auto QQ): %v", err)
	}
	stReopen, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen after deleting auto QQ group: %v", err)
	}
	if got := len(stReopen.Snapshot().Groups); got != 2 {
		t.Fatalf("expected deleted QQ游戏大厅 group to stay deleted across reopen, got %d", got)
	}
	st = stReopen
	if len(snap.Accounts) != 1 || snap.Accounts[0].Channel != "7road_classic" {
		t.Fatalf("legacy account failed to inherit 7road_classic channel: %+v", snap.Accounts)
	}

	// 2. QQGame classic group & passwordless / password-prefill accounts
	qqGrp, err := st.CreateGroupWithChannel("腾讯主力", "qqgame_classic", "")
	if err != nil {
		t.Fatalf("CreateGroupWithChannel(qqgame): %v", err)
	}
	if qqGrp.Channel != "qqgame_classic" || qqGrp.ServerKey != "qqgame_classic" {
		t.Fatalf("unexpected qqgame group: %+v", qqGrp)
	}

	// Passwordless QQ account (QR / quick login)
	qqScan, err := st.CreateAccountWithChannel(qqGrp.ID, "qqgame_classic", "", "10001", "", "扫码大号")
	if err != nil {
		t.Fatalf("CreateAccountWithChannel passwordless QQ failed: %v", err)
	}
	if qqScan.HasPassword || qqScan.Channel != "qqgame_classic" {
		t.Fatalf("expected passwordless qqgame account, got %+v", qqScan)
	}
	credsScan, err := st.ResolveLaunchCredentials(qqScan.ID)
	if err != nil {
		t.Fatalf("ResolveLaunchCredentials(qqScan): %v", err)
	}
	if credsScan.Password != "" || credsScan.Channel.ID != "qqgame_classic" {
		t.Fatalf("unexpected qqScan launch creds: %+v", credsScan)
	}

	// Password-prefill QQ account (DPAPI encrypted)
	qqSecret := "QQPrefill#Secret99"
	qqPwd, err := st.CreateAccountWithChannel(qqGrp.ID, "qqgame_classic", "", "10002", qqSecret, "预填小号")
	if err != nil {
		t.Fatalf("CreateAccountWithChannel password QQ failed: %v", err)
	}
	if !qqPwd.HasPassword {
		t.Fatalf("expected HasPassword=true for password-prefill QQ account")
	}
	rawDisk, _ := os.ReadFile(storePath)
	if strings.Contains(string(rawDisk), qqSecret) {
		t.Fatalf("QQ password leaked in plaintext to store.json!")
	}
	credsPwd, err := st.ResolveLaunchCredentials(qqPwd.ID)
	if err != nil || credsPwd.Password != qqSecret {
		t.Fatalf("failed to decrypt QQ prefill password: err=%v match=%v", err, credsPwd.Password == qqSecret)
	}

	// Clearing QQ password switches account cleanly back to scan-only
	cleared, err := st.UpdateAccountWithOptions(qqPwd.ID, "", "", "", "", false, true)
	if err != nil || cleared.HasPassword {
		t.Fatalf("expected clearPassword=true to remove saved password: err=%v view=%+v", err, cleared)
	}

	if chs := st.Snapshot().Channels; len(chs) > 0 && !chs[0].PasswordOptional {
		// Reject switching a QQ group containing passwordless accounts to 7road_classic
		if _, err := st.UpdateGroupWithChannel(qqGrp.ID, "", "7road_classic", "classic_4", nil); err == nil {
			t.Fatalf("expected error switching group with passwordless accounts to 7road_classic")
		}

		// Reject moving a passwordless QQ account into a 7road_classic group without providing password
		if _, err := st.UpdateAccountWithOptions(qqScan.ID, "grp_legacy", "", "", "", false, false); err == nil {
			t.Fatalf("expected error moving passwordless account into 7road_classic group")
		}
	}

	// Auto-create QQ group via BatchCreateAccountsWithChannel when groupID==""
	stFresh, err := OpenStore(filepath.Join(dir, "qq_batch.json"))
	if err != nil {
		t.Fatalf("OpenStore qq_batch: %v", err)
	}
	batchViews, err := stFresh.BatchCreateAccountsWithChannel("", "qqgame_classic", "", []BatchAccountInput{
		{Username: "888001", Password: "", Remark: "扫码1"},
		{Username: "888002", Password: "pwd", Remark: "预填2"},
	})
	if err != nil || len(batchViews) != 2 {
		t.Fatalf("BatchCreateAccountsWithChannel(qqgame) failed: err=%v views=%+v", err, batchViews)
	}
	if batchViews[0].HasPassword || !batchViews[1].HasPassword || batchViews[0].Channel != "qqgame_classic" {
		t.Fatalf("unexpected batch QQ views: %+v", batchViews)
	}
}

func Test4399DefaultMigrationDeletionRespectAndCRUD(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "phase1_store.json")

	// 1. Existing Phase-1 store.json (already seeded 7road + qqgame, no 4399 yet)
	phase1JSON := `{
  "version": 1,
  "default_groups_seeded": true,
  "seeded_channels": ["7road_classic", "qqgame_classic"],
  "groups": [
    {"id": "grp_7r", "name": "经典 4 区", "channel": "7road_classic", "server_key": "classic_4", "sort_order": 1},
    {"id": "grp_qq", "name": "QQ游戏大厅", "channel": "qqgame_classic", "server_key": "qqgame_classic", "sort_order": 2}
  ],
  "accounts": []
}`
	if err := os.WriteFile(storePath, []byte(phase1JSON), 0o600); err != nil {
		t.Fatalf("write phase1 store: %v", err)
	}

	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore phase1 migration: %v", err)
	}
	snap := st.Snapshot()
	if len(snap.Groups) != 4 {
		t.Fatalf("expected 2 existing + 2 migrated 4399 groups, got %d: %+v", len(snap.Groups), snap.Groups)
	}
	if snap.Groups[2].Channel != "4399_classic" || snap.Groups[2].ServerKey != "4399_s1" || snap.Groups[2].Name != "4399 1-2服" {
		t.Fatalf("unexpected migrated 4399 S1 group: %+v", snap.Groups[2])
	}
	if snap.Groups[3].Channel != "4399_classic" || snap.Groups[3].ServerKey != "4399_s3" || snap.Groups[3].Name != "4399 3服" {
		t.Fatalf("unexpected migrated 4399 S3 group: %+v", snap.Groups[3])
	}

	// 2. Deleting the auto-migrated 4399 default groups must persist across reopen (never resurrected)
	if err := st.DeleteGroup(snap.Groups[2].ID); err != nil {
		t.Fatalf("DeleteGroup 4399 S1: %v", err)
	}
	if err := st.DeleteGroup(snap.Groups[3].ID); err != nil {
		t.Fatalf("DeleteGroup 4399 S3: %v", err)
	}
	stReopen, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen after deleting 4399 groups: %v", err)
	}
	if got := len(stReopen.Snapshot().Groups); got != 2 {
		t.Fatalf("expected deleted 4399 default groups to stay deleted, got %d", got)
	}

	// 3. 4399 group CRUD & server validation
	if _, err := stReopen.CreateGroupWithChannel("非法区", "4399_classic", "invalid_realm"); err == nil {
		t.Fatalf("expected invalid 4399 server_key to be rejected")
	}
	g4399S1, err := stReopen.CreateGroupWithChannel("4399一二区主力", "4399_classic", "S1")
	if err != nil {
		t.Fatalf("CreateGroupWithChannel(4399 S1): %v", err)
	}
	if g4399S1.Channel != "4399_classic" || g4399S1.ServerKey != "4399_s1" {
		t.Fatalf("expected normalized 4399_s1 group, got %+v", g4399S1)
	}

	// Passwordless 4399 account (QR / SMS login)
	accQR, err := stReopen.CreateAccountWithChannel(g4399S1.ID, "4399_classic", "", "ddts_qr_user", "", "扫码大号")
	if err != nil {
		t.Fatalf("CreateAccountWithChannel 4399 QR failed: %v", err)
	}
	if accQR.HasPassword || accQR.Channel != "4399_classic" {
		t.Fatalf("unexpected passwordless 4399 account: %+v", accQR)
	}
	credsQR, err := stReopen.ResolveLaunchCredentials(accQR.ID)
	if err != nil {
		t.Fatalf("ResolveLaunchCredentials(4399 QR): %v", err)
	}
	if credsQR.Password != "" || credsQR.ServerKey != "4399_s1" || credsQR.EndpointID != "S1" ||
		credsQR.PlayURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S1" {
		t.Fatalf("unexpected 4399 QR launch creds: %+v", credsQR)
	}

	// Password-prefill 4399 account (DPAPI encrypted, never plaintext on disk)
	secret4399 := "4399Secret!888"
	accPwd, err := stReopen.CreateAccountWithChannel(g4399S1.ID, "4399_classic", "", "ddts_pwd_user", secret4399, "预填小号")
	if err != nil {
		t.Fatalf("CreateAccountWithChannel 4399 pwd failed: %v", err)
	}
	if !accPwd.HasPassword {
		t.Fatalf("expected HasPassword=true for 4399 password account")
	}
	rawDisk, _ := os.ReadFile(storePath)
	if strings.Contains(string(rawDisk), secret4399) {
		t.Fatalf("4399 password leaked in plaintext to store.json!")
	}
	credsPwd, err := stReopen.ResolveLaunchCredentials(accPwd.ID)
	if err != nil || credsPwd.Password != secret4399 {
		t.Fatalf("failed to decrypt 4399 prefill password: err=%v match=%v", err, credsPwd.Password == secret4399)
	}

	// Clearing 4399 password switches cleanly back to QR/SMS mode
	cleared, err := stReopen.UpdateAccountWithOptions(accPwd.ID, "", "", "", "", false, true)
	if err != nil || cleared.HasPassword {
		t.Fatalf("expected clearPassword=true to clear 4399 password: err=%v view=%+v", err, cleared)
	}

	if chs := stReopen.Snapshot().Channels; len(chs) > 0 && !chs[0].PasswordOptional {
		// Switching 4399 group containing passwordless accounts to 7road_classic must be rejected
		if _, err := stReopen.UpdateGroupWithChannel(g4399S1.ID, "", "7road_classic", "classic_4", nil); err == nil {
			t.Fatalf("expected error switching 4399 group with passwordless accounts to 7road_classic")
		}
	}

	// Auto-create 4399 group per server_key when groupID==""
	batch4399, err := stReopen.BatchCreateAccountsWithChannel("", "4399_classic", "4399_s3", []BatchAccountInput{
		{Username: "u4399_a", Password: "", Remark: "三服扫码"},
		{Username: "u4399_b", Password: "p43", Remark: "三服预填"},
	})
	if err != nil || len(batch4399) != 2 {
		t.Fatalf("BatchCreateAccountsWithChannel(4399 S3) failed: err=%v views=%+v", err, batch4399)
	}
	if batch4399[0].GroupID == g4399S1.ID {
		t.Fatalf("expected 4399_s3 batch to auto-create its own S3 group rather than reusing S1 group")
	}
	credsB0, err := stReopen.ResolveLaunchCredentials(batch4399[0].ID)
	if err != nil || credsB0.ServerKey != "4399_s3" || credsB0.PlayURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S3" {
		t.Fatalf("unexpected auto-created 4399_s3 credentials: err=%v creds=%+v", err, credsB0)
	}
}

func TestPowerTablePreferencesAndCollisionMigration(t *testing.T) {
	dir := t.TempDir()
	freshPath := filepath.Join(dir, "fresh.json")
	st, err := OpenStore(freshPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	def := st.Preferences()
	if def.PowerTableEnabled || def.PowerTableMode != "dock" || !def.PowerTableShowNotes || !def.PowerTableFloatTopmost || def.HotkeyTogglePowerTable != "Alt+T" {
		t.Fatalf("unexpected default power table prefs: %+v", def)
	}
	if len(def.PowerTableMethods) != 6 {
		t.Fatalf("expected 6 default power methods, got %v", def.PowerTableMethods)
	}

	// Custom subset normalizes to canonical descending order and deduplicates
	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.PowerTableEnabled = true
		p.PowerTableMode = "float"
		p.PowerTableFloatLayout = "wide"
		p.PowerTableMethods = []string{"20", "65", "invalid_id", "20", "high_lob"}
	})
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	wantOrder := []string{"high_lob", "65", "20"}
	if len(updated.PowerTableMethods) != len(wantOrder) {
		t.Fatalf("got methods %v, want %v", updated.PowerTableMethods, wantOrder)
	}
	for i := range wantOrder {
		if updated.PowerTableMethods[i] != wantOrder[i] {
			t.Fatalf("method[%d] = %q, want %q", i, updated.PowerTableMethods[i], wantOrder[i])
		}
	}

	// Explicit empty slice []string{} is preserved (not overwritten with default)
	emptyPref, err := st.UpdatePreferences(func(p *Preferences) {
		p.PowerTableMethods = []string{}
	})
	if err != nil || len(emptyPref.PowerTableMethods) != 0 {
		t.Fatalf("expected explicit empty methods preserved, got %v err=%v", emptyPref.PowerTableMethods, err)
	}

	// Legacy store where user already bound Alt+T to prev_session must auto-clear HotkeyTogglePowerTable to avoid conflict
	collisionPath := filepath.Join(dir, "collision.json")
	legacyCollision := `{
  "version": 1,
  "default_groups_seeded": true,
  "preferences": {
    "hotkey_prev_session": "Alt+T"
  }
}`
	if err := os.WriteFile(collisionPath, []byte(legacyCollision), 0o600); err != nil {
		t.Fatalf("write collision json: %v", err)
	}
	stCol, err := OpenStore(collisionPath)
	if err != nil {
		t.Fatalf("OpenStore collision: %v", err)
	}
	colPref := stCol.Preferences()
	if colPref.HotkeyTogglePowerTable != "" {
		t.Fatalf("expected colliding default Alt+T cleared on migration, got %q", colPref.HotkeyTogglePowerTable)
	}
}

func TestSecondaryPasswordStorageAndSecurity(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	g4, err := st.CreateGroup("四区好友", "classic_4")
	if err != nil {
		t.Fatalf("CreateGroup g4: %v", err)
	}
	g5, err := st.CreateGroup("五区好友", "classic_5")
	if err != nil {
		t.Fatalf("CreateGroup g5: %v", err)
	}

	sec4 := "SecPin#4488"
	sec5 := "SecPin#5599"

	// Same login username across servers has independent per-account secondary passwords.
	a4, err := st.CreateAccountFull(g4.ID, "7road_classic", "", "shared_hero", "LoginPwd!1", "四区大号", "  "+sec4+" \n")
	if err != nil {
		t.Fatalf("CreateAccountFull a4: %v", err)
	}
	a5, err := st.CreateAccountFull(g5.ID, "7road_classic", "", "shared_hero", "", "五区小号", sec5)
	if err != nil {
		t.Fatalf("CreateAccountFull a5: %v", err)
	}
	aNoSec, err := st.CreateAccountFull(g4.ID, "7road_classic", "", "plain_hero", "LoginPwd!2", "无二级密码", "")
	if err != nil {
		t.Fatalf("CreateAccountFull aNoSec: %v", err)
	}

	if !a4.HasSecondaryPassword || !a5.HasSecondaryPassword || aNoSec.HasSecondaryPassword {
		t.Fatalf("unexpected HasSecondaryPassword flags: a4=%v a5=%v aNoSec=%v",
			a4.HasSecondaryPassword, a5.HasSecondaryPassword, aNoSec.HasSecondaryPassword)
	}

	// Verify zero plaintext leakage on disk or in UI snapshot JSON.
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store.json: %v", err)
	}
	if strings.Contains(string(rawDisk), sec4) || strings.Contains(string(rawDisk), sec5) {
		t.Fatalf("plaintext secondary password leaked into store.json!")
	}
	snapBytes, err := json.Marshal(st.Snapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(snapBytes), sec4) || strings.Contains(string(snapBytes), sec5) {
		t.Fatalf("plaintext secondary password leaked into Snapshot JSON!")
	}

	// Re-open from disk and verify independent decryption.
	stReload, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	got4, err := stReload.ResolveSecondaryPassword(a4.ID)
	if err != nil || got4 != sec4 {
		t.Fatalf("ResolveSecondaryPassword(a4): err=%v match=%v", err, got4 == sec4)
	}
	got5, err := stReload.ResolveSecondaryPassword(a5.ID)
	if err != nil || got5 != sec5 {
		t.Fatalf("ResolveSecondaryPassword(a5): err=%v match=%v", err, got5 == sec5)
	}
	if _, err := stReload.ResolveSecondaryPassword(aNoSec.ID); err == nil {
		t.Fatalf("expected error resolving unset secondary password")
	}

	// Updating remark only must preserve existing secondary password.
	kept, err := stReload.UpdateAccountFull(a4.ID, "", "", "", "四区改名", false, false, "", false)
	if err != nil || !kept.HasSecondaryPassword {
		t.Fatalf("expected secondary password preserved on remark update: err=%v view=%+v", err, kept)
	}
	if gotAfter, err := stReload.ResolveSecondaryPassword(a4.ID); err != nil || gotAfter != sec4 {
		t.Fatalf("expected secondary password unchanged after remark update: err=%v match=%v", err, gotAfter == sec4)
	}

	// Updating with a new secondary password overwrites only this account.
	sec4New := "NewSec#7700"
	changed, err := stReload.UpdateAccountFull(a4.ID, "", "", "", "", false, false, " "+sec4New+" ", false)
	if err != nil || !changed.HasSecondaryPassword {
		t.Fatalf("UpdateAccountFull new secondary password failed: err=%v view=%+v", err, changed)
	}
	if gotNew, err := stReload.ResolveSecondaryPassword(a4.ID); err != nil || gotNew != sec4New {
		t.Fatalf("expected updated secondary password on a4: err=%v match=%v", err, gotNew == sec4New)
	}
	if got5Still, err := stReload.ResolveSecondaryPassword(a5.ID); err != nil || got5Still != sec5 {
		t.Fatalf("updating a4 secondary password must not mutate a5: err=%v match=%v", err, got5Still == sec5)
	}

	// Clearing secondary password removes it cleanly.
	cleared, err := stReload.UpdateAccountFull(a4.ID, "", "", "", "", false, false, "", true)
	if err != nil || cleared.HasSecondaryPassword {
		t.Fatalf("expected HasSecondaryPassword=false after clear: err=%v view=%+v", err, cleared)
	}
	if _, err := stReload.ResolveSecondaryPassword(a4.ID); err == nil {
		t.Fatalf("expected error resolving cleared secondary password")
	}
}

func TestStoreSidebarModulesNormalizationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	if got := st.Preferences().SidebarModules; got != nil {
		t.Fatalf("expected default SidebarModules nil, got %+v", got)
	}

	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.SidebarModules = map[string]bool{
			" Speed ":     false,
			"labyrinth":   false,
			"power_table": true,
			"invalid key": false,
			"":            false,
			"bad/path":    false,
		}
	})
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if len(updated.SidebarModules) != 3 {
		t.Fatalf("expected 3 valid module keys, got %+v", updated.SidebarModules)
	}
	if updated.SidebarModules["speed"] != false || updated.SidebarModules["labyrinth"] != false || !updated.SidebarModules["power_table"] {
		t.Fatalf("unexpected normalized SidebarModules: %+v", updated.SidebarModules)
	}

	// Mutating returned copy must not affect internal store state.
	updated.SidebarModules["speed"] = true
	if st.Preferences().SidebarModules["speed"] != false {
		t.Fatalf("returned SidebarModules map leaked internal reference")
	}

	// Re-open from disk and verify persistence.
	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	reloaded := st2.Preferences().SidebarModules
	if len(reloaded) != 3 || reloaded["speed"] != false || reloaded["labyrinth"] != false || !reloaded["power_table"] {
		t.Fatalf("reloaded SidebarModules mismatch: %+v", reloaded)
	}
}

func TestStoreHomeLayoutPersistenceAndNormalization(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	want := "sidebar"
	if runtime.GOOS == "darwin" {
		want = "launchpad"
	}
	if got := st.Preferences().HomeLayout; got != want {
		t.Fatalf("expected default HomeLayout=%s, got %q", want, got)
	}

	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.HomeLayout = " LAUNCHPAD "
	})
	if err != nil {
		t.Fatalf("UpdatePreferences launchpad: %v", err)
	}
	if updated.HomeLayout != "launchpad" {
		t.Fatalf("expected normalized HomeLayout=launchpad, got %q", updated.HomeLayout)
	}

	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := st2.Preferences().HomeLayout; got != "launchpad" {
		t.Fatalf("expected persisted HomeLayout=launchpad, got %q", got)
	}

	fallback, err := st2.UpdatePreferences(func(p *Preferences) {
		p.HomeLayout = "unknown_mode"
	})
	if err != nil {
		t.Fatalf("UpdatePreferences fallback: %v", err)
	}
	if fallback.HomeLayout != "sidebar" {
		t.Fatalf("expected invalid HomeLayout to normalize to sidebar, got %q", fallback.HomeLayout)
	}
}

func TestStoreCloseActionPersistenceAndNormalization(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	if got := st.Preferences().CloseAction; got != "ask" {
		t.Fatalf("expected default CloseAction=ask, got %q", got)
	}

	updated, err := st.UpdatePreferences(func(p *Preferences) {
		p.CloseAction = " TRAY "
	})
	if err != nil {
		t.Fatalf("UpdatePreferences tray: %v", err)
	}
	if updated.CloseAction != "tray" {
		t.Fatalf("expected normalized CloseAction=tray, got %q", updated.CloseAction)
	}

	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := st2.Preferences().CloseAction; got != "tray" {
		t.Fatalf("expected persisted CloseAction=tray, got %q", got)
	}

	fallback, err := st2.UpdatePreferences(func(p *Preferences) {
		p.CloseAction = "invalid_action"
	})
	if err != nil {
		t.Fatalf("UpdatePreferences fallback: %v", err)
	}
	if fallback.CloseAction != "ask" {
		t.Fatalf("expected invalid CloseAction to normalize to ask, got %q", fallback.CloseAction)
	}
}

func TestStoreRoleIDPersistenceAndCleanup(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	g4, err := st.CreateGroupWithChannel("测试4区", protocol.Channel7RoadClassic, "classic_4")
	if err != nil {
		t.Fatalf("CreateGroup g4: %v", err)
	}
	g5, err := st.CreateGroupWithChannel("测试5区", protocol.Channel7RoadClassic, "classic_5")
	if err != nil {
		t.Fatalf("CreateGroup g5: %v", err)
	}
	acc, err := st.CreateAccount(g4.ID, "player_a", "Secret#123", "测试大号")
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	st.UpdateAccountProfile(acc.ID, " 880123 ", "弹弹高手", 70, 99999)

	// Re-open from disk and verify RoleID persists.
	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	var loaded *AccountView
	for _, a := range st2.Snapshot().Accounts {
		if a.ID == acc.ID {
			cp := a
			loaded = &cp
			break
		}
	}
	if loaded == nil || loaded.RoleID != "880123" || loaded.RoleNick != "弹弹高手" || loaded.RoleGrade != 70 {
		t.Fatalf("expected persisted RoleID=880123, got %+v", loaded)
	}

	// Updating remark only preserves RoleID.
	kept, err := st2.UpdateAccount(acc.ID, "", "", "", "新备注", false)
	if err != nil || kept.RoleID != "880123" {
		t.Fatalf("remark-only update should keep RoleID, err=%v view=%+v", err, kept)
	}

	// Changing username clears stale RoleID and role metadata.
	renamed, err := st2.UpdateAccount(acc.ID, "", "player_b", "", "", false)
	if err != nil || renamed.RoleID != "" || renamed.RoleNick != "" {
		t.Fatalf("username rename should clear stale RoleID/RoleNick, err=%v view=%+v", err, renamed)
	}

	// Moving account to a different server clears stale RoleID.
	st2.UpdateAccountProfile(acc.ID, "880999", "新角色", 65, 50000)
	moved, err := st2.UpdateAccount(acc.ID, g5.ID, "", "", "", false)
	if err != nil || moved.RoleID != "" || moved.RoleNick != "" {
		t.Fatalf("cross-server move should clear stale RoleID/RoleNick, err=%v view=%+v", err, moved)
	}

	// Editing group's server_key clears RoleID for accounts in that group.
	st2.UpdateAccountProfile(acc.ID, "550111", "五区角色", 60, 40000)
	if _, err := st2.UpdateGroup(g5.ID, "", "classic_1_3", nil); err != nil {
		t.Fatalf("UpdateGroup server change: %v", err)
	}
	for _, a := range st2.Snapshot().Accounts {
		if a.ID == acc.ID && (a.RoleID != "" || a.RoleNick != "") {
			t.Fatalf("group server change should clear account RoleID/RoleNick, got %+v", a)
		}
	}
}

func TestChatAlertPreferencesDefaultOnAndNormalization(t *testing.T) {
	dir := t.TempDir()

	// Legacy store.json missing chat_alert_* keys must inherit ChatAlertEnabled = true.
	legacyPath := filepath.Join(dir, "legacy.json")
	legacyJSON := `{"version":3,"default_groups_seeded":true,"preferences":{"flash_quality":"high"}}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy json: %v", err)
	}
	st, err := OpenStore(legacyPath)
	if err != nil {
		t.Fatalf("OpenStore legacy: %v", err)
	}
	p := st.Preferences()
	if !p.ChatAlertEnabled || p.ChatAlertDirection != "auto" || p.ChatAlertStyle != "native" || p.ChatAlertWidth != 236 || p.ChatAlertOpacity != 92 || p.ChatAlertBlur != 12 || p.ChatAlertDurationSec != 7 {
		t.Fatalf("unexpected legacy-migrated chat alert defaults: %+v", p)
	}

	// Explicit disable & out-of-range values persist & clamp cleanly.
	updated, err := st.UpdatePreferences(func(pf *Preferences) {
		pf.ChatAlertEnabled = false
		pf.ChatAlertDirection = "LEFT"
		pf.ChatAlertStyle = "slim"
		pf.ChatAlertWidth = 999
		pf.ChatAlertOpacity = 20
		pf.ChatAlertBlur = 99
		pf.ChatAlertContrast = 500
		pf.ChatAlertDurationSec = 1
		pf.ChatAlertClickMode = "passthrough"
		pf.ChatAlertIncludeRoom = true
		pf.ChatAlertIncludeGuild = true
	})
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if updated.ChatAlertEnabled || updated.ChatAlertDirection != "left" || updated.ChatAlertStyle != "slim" ||
		updated.ChatAlertWidth != 360 || updated.ChatAlertOpacity != 45 || updated.ChatAlertBlur != 18 ||
		updated.ChatAlertContrast != 130 || updated.ChatAlertDurationSec != 3 || updated.ChatAlertClickMode != "passthrough" ||
		!updated.ChatAlertIncludeRoom || !updated.ChatAlertIncludeGuild {
		t.Fatalf("unexpected clamped chat alert prefs: %+v", updated)
	}

	st2, err := OpenStore(legacyPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if st2.Preferences().ChatAlertEnabled {
		t.Fatalf("expected persisted ChatAlertEnabled=false to survive reload")
	}
}

func TestFlashQualityV4OneTimeMigration(t *testing.T) {
	dir := t.TempDir()

	// 1. Existing v3 store with "best" must migrate once to "high" and bump version to 4.
	v3BestPath := filepath.Join(dir, "v3_best.json")
	if err := os.WriteFile(v3BestPath, []byte(`{"version":3,"default_groups_seeded":true,"preferences":{"flash_quality":"best"}}`), 0o600); err != nil {
		t.Fatalf("write v3 best json: %v", err)
	}
	st, err := OpenStore(v3BestPath)
	if err != nil {
		t.Fatalf("OpenStore v3 best: %v", err)
	}
	if got := st.Preferences().FlashQuality; got != "high" {
		t.Fatalf("expected v3 best migrated to high, got %q", got)
	}

	// 2. After v4 migration, an explicit user switch back to "best" must persist permanently.
	if _, err := st.UpdatePreferences(func(p *Preferences) { p.FlashQuality = "best" }); err != nil {
		t.Fatalf("UpdatePreferences back to best: %v", err)
	}
	stReload, err := OpenStore(v3BestPath)
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	if got := stReload.Preferences().FlashQuality; got != "best" {
		t.Fatalf("expected explicit post-v4 best choice to persist across reload, got %q", got)
	}

	// 3. Existing v3 store with "low" or "medium" must remain untouched during v4 migration.
	v3MedPath := filepath.Join(dir, "v3_med.json")
	if err := os.WriteFile(v3MedPath, []byte(`{"version":3,"default_groups_seeded":true,"preferences":{"flash_quality":"medium"}}`), 0o600); err != nil {
		t.Fatalf("write v3 medium json: %v", err)
	}
	stMed, err := OpenStore(v3MedPath)
	if err != nil {
		t.Fatalf("OpenStore v3 medium: %v", err)
	}
	if got := stMed.Preferences().FlashQuality; got != "medium" {
		t.Fatalf("expected v3 medium to remain medium, got %q", got)
	}
}

func TestStoreCompactWindowBoundsPersistenceAndFloor(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Compact shrunk sizes down to the strict DIP minimum must persist cleanly across reloads.
	for _, tc := range [][2]int{{360, 320}, {379, 192}, {600, 360}, {800, 480}} {
		got, err := st.UpdatePreferences(func(p *Preferences) {
			p.WindowWidth = tc[0]
			p.WindowHeight = tc[1]
		})
		if err != nil {
			t.Fatalf("UpdatePreferences(%v): %v", tc, err)
		}
		if got.WindowWidth != tc[0] || got.WindowHeight != tc[1] {
			t.Fatalf("compact bounds %v were unexpectedly clamped to %dx%d", tc, got.WindowWidth, got.WindowHeight)
		}
		reloaded, err := OpenStore(storePath)
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		rp := reloaded.Preferences()
		if rp.WindowWidth != tc[0] || rp.WindowHeight != tc[1] {
			t.Fatalf("reloaded compact bounds mismatch: got %dx%d, want %v", rp.WindowWidth, rp.WindowHeight, tc)
		}
	}

	// Corrupt/sub-minimum bounds must still fall back to safe defaults.
	def := DefaultPreferences()
	got, err := st.UpdatePreferences(func(p *Preferences) {
		p.WindowWidth = MinSavedWindowWidthDIP - 1
		p.WindowHeight = MinSavedWindowHeightDIP - 1
	})
	if err != nil {
		t.Fatalf("UpdatePreferences sub-minimum: %v", err)
	}
	if got.WindowWidth != def.WindowWidth || got.WindowHeight != def.WindowHeight {
		t.Fatalf("sub-minimum bounds did not fall back to defaults: got %dx%d, want %dx%d",
			got.WindowWidth, got.WindowHeight, def.WindowWidth, def.WindowHeight)
	}
}
