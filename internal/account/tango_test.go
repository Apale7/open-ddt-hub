package account

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	buf := bytes.NewBuffer(make([]byte, 0, 2+len(u16)*2))
	buf.Write([]byte{0xFF, 0xFE})
	for _, r := range u16 {
		_ = binary.Write(buf, binary.LittleEndian, r)
	}
	return buf.Bytes()
}

func TestSingleChannelCredentialVaultMigrationSyncAndGC(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")

	// 1. Seed a legacy v1 store.json where two 7road groups carry duplicated per-account enc_password fields.
	encV1, err := ProtectSecret("LegacyPass#1")
	if err != nil {
		t.Fatalf("ProtectSecret: %v", err)
	}
	v1JSON := `{
  "version": 1,
  "default_groups_seeded": true,
  "seeded_channels": ["7road_classic", "qqgame_classic", "4399_classic"],
  "groups": [
    {"id": "grp_4", "name": "经典 4 区", "channel": "7road_classic", "server_key": "classic_4", "sort_order": 1},
    {"id": "grp_5", "name": "经典 5 区", "channel": "7road_classic", "server_key": "classic_5", "sort_order": 2}
  ],
  "accounts": [
    {"id": "acc_1", "group_id": "grp_4", "username": "SharedHero", "enc_password": "` + encV1 + `", "remark": "四区主力", "sort_order": 1},
    {"id": "acc_2", "group_id": "grp_5", "username": "sharedhero", "enc_password": "` + encV1 + `", "remark": "五区小号", "sort_order": 2}
  ]
}`
	if err := os.WriteFile(storePath, []byte(v1JSON), 0o600); err != nil {
		t.Fatalf("write v1 store: %v", err)
	}

	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore migrate v1->v2: %v", err)
	}

	// Verify migrated file stores only 1 shared credential and zero per-account enc_password.
	diskRaw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read migrated store: %v", err)
	}
	var parsed storeFile
	if err := json.Unmarshal(diskRaw, &parsed); err != nil {
		t.Fatalf("unmarshal migrated store: %v", err)
	}
	if parsed.Version != 2 {
		t.Fatalf("expected migrated version=2, got %d", parsed.Version)
	}
	if len(parsed.Credentials) != 1 {
		t.Fatalf("expected 1 deduplicated channel credential, got %d: %+v", len(parsed.Credentials), parsed.Credentials)
	}
	for _, a := range parsed.Accounts {
		if a.EncryptedPassword != "" {
			t.Fatalf("expected per-account enc_password cleared after migration, found on %s", a.ID)
		}
	}

	// 2. Updating password on grp_4 account automatically updates grp_5 account in the same channel!
	if _, err := st.UpdateAccount("acc_1", "", "", "NewSyncedPass#2", "", false); err != nil {
		t.Fatalf("UpdateAccount sync password: %v", err)
	}
	c1, err := st.ResolveLaunchCredentials("acc_1")
	if err != nil || c1.Password != "NewSyncedPass#2" {
		t.Fatalf("acc_1 creds mismatch: err=%v ok=%v", err, c1.Password == "NewSyncedPass#2")
	}
	c2, err := st.ResolveLaunchCredentials("acc_2")
	if err != nil || c2.Password != "NewSyncedPass#2" {
		t.Fatalf("expected acc_2 in classic_5 to share synced password, err=%v ok=%v", err, c2.Password == "NewSyncedPass#2")
	}

	// 3. Adding same-channel user into classic_1_3 with empty password reuses shared credential seamlessly.
	grp13, err := st.CreateGroup("一至三区", "classic_1_3")
	if err != nil {
		t.Fatalf("CreateGroup classic_1_3: %v", err)
	}
	a3, err := st.CreateAccount(grp13.ID, "SharedHero", "", "一三区号")
	if err != nil || !a3.HasPassword {
		t.Fatalf("expected CreateAccount with blank pwd to reuse same-channel credential: err=%v acc=%+v", err, a3)
	}
	c3, err := st.ResolveLaunchCredentials(a3.ID)
	if err != nil || c3.Password != "NewSyncedPass#2" {
		t.Fatalf("a3 reused creds mismatch: err=%v ok=%v", err, c3.Password == "NewSyncedPass#2")
	}

	// 4. ImportAccountsFromChannel copies accounts into a new 7road group without passwords & skips duplicates.
	_, err = st.CreateAccount("grp_4", "ExtraUser", "ExtraPwd!9", "四区副号")
	if err != nil {
		t.Fatalf("CreateAccount ExtraUser: %v", err)
	}
	impRes, err := st.ImportAccountsFromChannel("grp_5", "", "", []ChannelImportItem{
		{Username: "SharedHero", Remark: "重复会被跳过"},
		{Username: "ExtraUser", Remark: "从四区复用"},
	}, true)
	if err != nil {
		t.Fatalf("ImportAccountsFromChannel: %v", err)
	}
	if impRes.Imported != 1 || impRes.Skipped != 1 || len(impRes.Accounts) != 1 {
		t.Fatalf("unexpected channel import result: %+v", impRes)
	}
	cImp, err := st.ResolveLaunchCredentials(impRes.Accounts[0].ID)
	if err != nil || cImp.Password != "ExtraPwd!9" || cImp.ServerKey != "classic_5" {
		t.Fatalf("imported account launch creds mismatch: err=%v srv=%q", err, cImp.ServerKey)
	}

	// 5. Deleting accounts keeps credential alive while referenced, then GCs when the last reference is deleted.
	if err := st.DeleteAccount("acc_1"); err != nil {
		t.Fatalf("DeleteAccount acc_1: %v", err)
	}
	if cStill, err := st.ResolveLaunchCredentials("acc_2"); err != nil || cStill.Password != "NewSyncedPass#2" {
		t.Fatalf("expected shared credential preserved after deleting one group entry: err=%v", err)
	}
	if err := st.DeleteAccount("acc_2"); err != nil {
		t.Fatalf("DeleteAccount acc_2: %v", err)
	}
	if err := st.DeleteAccount(a3.ID); err != nil {
		t.Fatalf("DeleteAccount a3: %v", err)
	}
	diskAfterGC, _ := os.ReadFile(storePath)
	var afterGC storeFile
	_ = json.Unmarshal(diskAfterGC, &afterGC)
	for _, cred := range afterGC.Credentials {
		if strings.EqualFold(cred.Username, "SharedHero") {
			t.Fatalf("expected unreferenced SharedHero credential to be garbage-collected, still present: %+v", cred)
		}
	}

	// 6. SetAllGroupsCollapsed atomically toggles every group & increments CatalogRev.
	revBefore := st.CatalogRev()
	if err := st.SetAllGroupsCollapsed(true); err != nil {
		t.Fatalf("SetAllGroupsCollapsed(true): %v", err)
	}
	if st.CatalogRev() <= revBefore {
		t.Fatalf("expected CatalogRev incremented after collapse-all")
	}
	for _, g := range st.Snapshot().Groups {
		if !g.Collapsed {
			t.Fatalf("expected group %s collapsed=true", g.Name)
		}
	}
}

func TestTangoPreviewAndSelectiveDedupImport(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// Pre-seed one existing group & account to test MatchedGroupID / AlreadyInTarget / ExistsInChannel
	existingGrp, err := st.CreateGroup("七道4区", "classic_4")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if _, err := st.CreateAccount(existingGrp.ID, "u_existing", "OldPwd#1", "已有号"); err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	secret1 := "TangoSecret!111"
	secret2 := "TangoSecret!222"
	secret3 := "TangoSecret!333"
	secret4399 := "Tango4399!444"

	tangoText := strings.Join([]string{
		"encry=",
		"version=0",
		"",
		"[GAMEFORM]",
		"name=七道4区",
		"platform=wan.com",
		"url={http://www.wan.com/game/play/id/11140.html?username=u_existing&pwd=" + b64(secret1) + "}",
		"username=u_existing",
		"pwd=" + b64(secret1),
		"pagenote={4区 已有号备注}",
		"",
		"[GAMEFORM]",
		"name=七道4区",
		"platform=wan.com",
		"url={http://www.wan.com/game/play/id/11140.html?username=u_dup}",
		"username=u_dup",
		"pwd=" + b64(secret2),
		"pagenote=",
		"",
		"[GAMEFORM]",
		"name=七道4区",
		"platform=wan.com",
		"url={http://www.wan.com/game/play/id/11140.html?username=u_dup}",
		"username=u_dup",
		"pwd=" + b64(secret2),
		"pagenote={重复条目 保留非空备注}",
		"",
		"[GAMEFORM]",
		"name=七道5区",
		"platform=wan.com",
		"url={http://www.wan.com/game/play/id/11308.html?username=u_dup}",
		"username=u_dup",
		"pwd=" + b64(secret2),
		"pagenote=五区同号",
		"",
		"[GAMEFORM]",
		"name=七道5区",
		"platform=wan.com",
		"url={http://www.wan.com/game/play/id/11308.html?username=u_five_only}",
		"username={u_five_only}",
		"pwd=" + b64(secret3),
		"pagenote=仅五区",
		"",
		"[GAMEFORM]",
		"name=4399网页游戏",
		"platform=4399.com",
		"url={http://web.4399.com/stat/togame.php?target=ddts&server_id=S1&_tg=123}",
		"username=p4399_one",
		"pwd=" + b64(secret4399),
		"pagenote=4399大号",
		"",
		"[GAMEFORM]",
		"name=未知游戏",
		"platform=other.com",
		"url={http://example.com/game/play.html?username=x&pwd=secret_never_leak}",
		"username=x",
		"pwd=" + b64("never_leak"),
		"pagenote=",
	}, "\r\n")

	tangoPath := filepath.Join(dir, "accouts2.dat")
	if err := os.WriteFile(tangoPath, encodeUTF16LEWithBOM(tangoText), 0o600); err != nil {
		t.Fatalf("write tango dat: %v", err)
	}

	preview, err := st.PreviewTangoConfig(tangoPath)
	if err != nil {
		t.Fatalf("PreviewTangoConfig: %v", err)
	}

	// Ensure zero passwords or base64 secrets leak anywhere in the preview JSON payload!
	previewJSON, _ := json.Marshal(preview)
	previewStr := string(previewJSON)
	for _, forbidden := range []string{secret1, secret2, secret3, secret4399, b64(secret1), b64(secret2), "secret_never_leak"} {
		if strings.Contains(previewStr, forbidden) {
			t.Fatalf("password/secret leaked into preview JSON: %q", forbidden)
		}
	}

	if preview.TotalRawRows != 7 || preview.TotalDedupRemoved != 1 || preview.TotalValidAccounts != 5 || preview.UnsupportedCount != 1 {
		t.Fatalf("unexpected preview counts: %+v", preview)
	}
	if len(preview.Groups) != 3 {
		t.Fatalf("expected 3 supported groups, got %d: %+v", len(preview.Groups), preview.Groups)
	}
	if preview.Groups[0].MatchedGroupID != existingGrp.ID || preview.Groups[0].ServerKey != "classic_4" || preview.Groups[0].DedupRemoved != 1 {
		t.Fatalf("unexpected group[0] preview: %+v", preview.Groups[0])
	}
	// Verify brace-stripped remark and non-empty remark preserved on intra-group dedup
	if preview.Groups[0].Accounts[0].Remark != "4区 已有号备注" || !preview.Groups[0].Accounts[0].AlreadyInTarget {
		t.Fatalf("unexpected group[0].Accounts[0]: %+v", preview.Groups[0].Accounts[0])
	}
	if preview.Groups[0].Accounts[1].Remark != "重复条目 保留非空备注" || preview.Groups[0].Accounts[1].DuplicateMerged != 1 {
		t.Fatalf("unexpected group[0].Accounts[1]: %+v", preview.Groups[0].Accounts[1])
	}
	if preview.Groups[1].ServerKey != "classic_5" || preview.Groups[1].Accounts[1].Username != "u_five_only" {
		t.Fatalf("unexpected group[1] preview: %+v", preview.Groups[1])
	}
	if preview.Groups[2].Channel != "4399_classic" || preview.Groups[2].ServerKey != "4399_s1" {
		t.Fatalf("unexpected group[2] 4399 preview: %+v", preview.Groups[2])
	}

	// Selective commit: select ALL of group 0 (including already-existing u_existing + u_dup) and ONLY u_dup from group 1;
	// leave u_five_only and 4399 group UNCHECKED!
	selected := []string{
		preview.Groups[0].Accounts[0].Key,
		preview.Groups[0].Accounts[1].Key,
		preview.Groups[1].Accounts[0].Key,
	}
	res, err := st.CommitTangoImport(TangoImportCommitRequest{
		PreviewID:              preview.PreviewID,
		SelectedAccountKeys:    selected,
		MergeExistingGroups:    true,
		SkipExistingInGroup:    true,
		UpdateExistingPassword: true,
		CollapseImportedGroups: true,
	})
	if err != nil {
		t.Fatalf("CommitTangoImport: %v", err)
	}
	if res.GroupsMerged != 1 || res.GroupsCreated != 1 || res.AccountsImported != 2 || res.AccountsSkipped != 1 {
		t.Fatalf("unexpected commit result: %+v", res)
	}

	// Verify u_existing had its password updated to secret1, u_dup shares secret2 across classic_4 & classic_5,
	// and unchecked u_five_only / p4399_one were NOT imported!
	snap := st.Snapshot()
	var accExistingID, accDup4ID, accDup5ID string
	for _, a := range snap.Accounts {
		switch {
		case a.Username == "u_existing":
			accExistingID = a.ID
		case a.Username == "u_dup" && a.GroupID == existingGrp.ID:
			accDup4ID = a.ID
		case a.Username == "u_dup" && a.GroupID != existingGrp.ID:
			accDup5ID = a.ID
		case a.Username == "u_five_only" || a.Username == "p4399_one":
			t.Fatalf("unchecked account %q should not have been imported!", a.Username)
		}
	}
	if accExistingID == "" || accDup4ID == "" || accDup5ID == "" {
		t.Fatalf("missing expected imported accounts: existing=%q dup4=%q dup5=%q", accExistingID, accDup4ID, accDup5ID)
	}
	if c, err := st.ResolveLaunchCredentials(accExistingID); err != nil || c.Password != secret1 {
		t.Fatalf("expected u_existing password updated to secret1: err=%v match=%v", err, c.Password == secret1)
	}
	if c, err := st.ResolveLaunchCredentials(accDup4ID); err != nil || c.Password != secret2 || c.ServerKey != "classic_4" {
		t.Fatalf("expected u_dup classic_4 creds valid: err=%v srv=%q", err, c.ServerKey)
	}
	if c, err := st.ResolveLaunchCredentials(accDup5ID); err != nil || c.Password != secret2 || c.ServerKey != "classic_5" {
		t.Fatalf("expected u_dup classic_5 creds valid: err=%v srv=%q", err, c.ServerKey)
	}

	// Verify encrypted Tango config (encry=1) is rejected cleanly with user-friendly message
	encTango := encodeUTF16LEWithBOM("encry=1\r\nversion=0\r\n[GAMEFORM]\r\nname=g\r\n")
	if _, err := st.PreviewTangoConfigBytes("enc.dat", encTango); err == nil || !strings.Contains(err.Error(), "加密") {
		t.Fatalf("expected encrypted Tango config rejected cleanly, got err=%v", err)
	}

	// Verify directory-path & quoted-path tolerance (pasting Tango's "用户数据目录" without trailing accouts2.dat)
	for _, rawInput := range []string{
		dir,
		dir + string(filepath.Separator),
		`"` + dir + `"`,
		`"` + tangoPath + `"`,
	} {
		gotPath, err := ResolveTangoConfigPath(rawInput)
		if err != nil || !strings.EqualFold(gotPath, tangoPath) {
			t.Fatalf("ResolveTangoConfigPath(%q) = (%q, %v), want %q", rawInput, gotPath, err, tangoPath)
		}
	}
	// Parent directory containing TGGAME/accouts2.dat
	parentDir := t.TempDir()
	tgSub := filepath.Join(parentDir, "TGGAME")
	if err := os.MkdirAll(tgSub, 0o700); err != nil {
		t.Fatalf("mkdir TGGAME: %v", err)
	}
	subDat := filepath.Join(tgSub, "accouts2.dat")
	if err := os.WriteFile(subDat, encodeUTF16LEWithBOM(tangoText), 0o600); err != nil {
		t.Fatalf("write sub dat: %v", err)
	}
	if gotPath, err := ResolveTangoConfigPath(parentDir); err != nil || !strings.EqualFold(gotPath, subDat) {
		t.Fatalf("ResolveTangoConfigPath(parentDir) = (%q, %v), want %q", gotPath, err, subDat)
	}
	// Preview directly from directory path succeeds and returns the resolved file_path
	dirPrev, err := st.PreviewTangoConfig(tgSub)
	if err != nil || !strings.EqualFold(dirPrev.FilePath, subDat) {
		t.Fatalf("PreviewTangoConfig(dir) failed: err=%v path=%q", err, dirPrev.FilePath)
	}
	// Empty directory without accouts2.dat yields a clear error
	emptyDir := t.TempDir()
	if _, err := ResolveTangoConfigPath(emptyDir); err == nil || !strings.Contains(err.Error(), "accouts2.dat") {
		t.Fatalf("expected missing accouts2.dat error for empty dir, got %v", err)
	}
}

func TestScale1200AccountsConcurrentImportAndCompactStore(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.json")
	st, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	b64Pwd := base64.StdEncoding.EncodeToString([]byte("ScalePwd#2026"))
	var sb strings.Builder
	sb.WriteString("encry=\r\nversion=0\r\n\r\n")

	// Build 1,200 entries across 20 groups (with intra-group duplicates + cross-server shared users)
	serverIDs := []string{"8665", "11140", "11308"}
	for g := 0; g < 20; g++ {
		srvID := serverIDs[g%len(serverIDs)]
		for a := 0; a < 60; a++ {
			// Every 6th row repeats the previous username in the same group (200 intra-group dups)
			userIdx := a
			if a%6 == 5 {
				userIdx = a - 1
			}
			// Reuse usernames across groups of different servers so channel credential dedup is exercised
			globalUser := (g%5)*100 + userIdx
			sb.WriteString("[GAMEFORM]\r\n")
			sb.WriteString("name=压测分组")
			sb.WriteString(string(rune('A' + g)))
			sb.WriteString("\r\nplatform=wan.com\r\n")
			sb.WriteString("url={http://www.wan.com/game/play/id/" + srvID + ".html}\r\n")
			sb.WriteString("username=scale_u_" + strings.TrimSpace(string(rune('0'+(globalUser/100)))) + "_" + string(rune('0'+(globalUser/10)%10)) + string(rune('0'+globalUser%10)) + "\r\n")
			sb.WriteString("pwd=" + b64Pwd + "\r\n")
			sb.WriteString("pagenote=备注\r\n\r\n")
		}
	}

	prev, err := st.PreviewTangoConfigBytes("scale.dat", encodeUTF16LEWithBOM(sb.String()))
	if err != nil {
		t.Fatalf("PreviewTangoConfigBytes scale: %v", err)
	}
	if prev.TotalRawRows != 1200 || prev.TotalDedupRemoved != 200 || prev.TotalValidAccounts != 1000 || len(prev.Groups) != 20 {
		t.Fatalf("unexpected scale preview summary: raw=%d dedup=%d valid=%d groups=%d",
			prev.TotalRawRows, prev.TotalDedupRemoved, prev.TotalValidAccounts, len(prev.Groups))
	}

	var allKeys []string
	for _, g := range prev.Groups {
		for _, a := range g.Accounts {
			allKeys = append(allKeys, a.Key)
		}
	}
	res, err := st.CommitTangoImport(TangoImportCommitRequest{
		PreviewID:              prev.PreviewID,
		SelectedAccountKeys:    allKeys,
		MergeExistingGroups:    true,
		SkipExistingInGroup:    true,
		UpdateExistingPassword: true,
		CollapseImportedGroups: true,
	})
	if err != nil {
		t.Fatalf("CommitTangoImport scale: %v", err)
	}
	if res.AccountsImported != 1000 || res.GroupsCreated != 20 {
		t.Fatalf("unexpected scale commit result: %+v", res)
	}
	if res.CredentialsSaved >= 1000 {
		t.Fatalf("expected channel-level credential dedup (< 1000 unique creds), got %d", res.CredentialsSaved)
	}

	// Verify compact JSON encoding kicks in (>= 200 accounts) and reloads cleanly
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store.json: %v", err)
	}
	if bytes.Contains(rawDisk, []byte("\n  ")) {
		t.Fatalf("expected compact JSON persistence for 1,000 accounts")
	}

	st2, err := OpenStore(storePath)
	if err != nil {
		t.Fatalf("reload 1000-account store: %v", err)
	}
	snap := st2.Snapshot()
	if len(snap.Accounts) != 1000 {
		t.Fatalf("expected 1000 reloaded accounts, got %d", len(snap.Accounts))
	}
	// Verify all imported large groups (>=12 accounts) were saved collapsed
	collapsedCount := 0
	for _, g := range snap.Groups {
		if strings.HasPrefix(g.Name, "压测分组") && g.Collapsed {
			collapsedCount++
		}
	}
	if collapsedCount != 20 {
		t.Fatalf("expected all 20 large imported groups collapsed, got %d", collapsedCount)
	}
}
