package account

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"ddt-hub/internal/protocol"
)

const (
	tangoPreviewTTL        = 20 * time.Minute
	tangoMaxCachedPreviews = 3
)

// TangoDetectResult reports whether the default local Tango browser account config exists.
type TangoDetectResult struct {
	Path          string `json:"path"`
	Exists        bool   `json:"exists"`
	Size          int64  `json:"size,omitempty"`
	ModTimeUnixMs int64  `json:"mod_time_ms,omitempty"`
}

// TangoUnsupportedURL summarizes entries whose launch URL did not map to a supported Classic server.
// Only sanitized base URLs (never query credentials) are exposed.
type TangoUnsupportedURL struct {
	BaseURL      string   `json:"base_url"`
	Count        int      `json:"count"`
	SampleGroups []string `json:"sample_groups,omitempty"`
}

// TangoPreviewAccount is the password-free preview projection for one deduplicated account inside a Tango group.
type TangoPreviewAccount struct {
	Key             string `json:"key"`
	Username        string `json:"username"`
	Remark          string `json:"remark"`
	HasPassword     bool   `json:"has_password"`
	AlreadyInTarget bool   `json:"already_in_target"`
	ExistsInChannel bool   `json:"exists_in_channel"`
	DuplicateMerged int    `json:"duplicate_merged,omitempty"`
}

// TangoPreviewGroup represents one target group discovered from accouts2.dat.
type TangoPreviewGroup struct {
	Key                   string                `json:"key"`
	Name                  string                `json:"name"`
	Channel               string                `json:"channel"`
	ServerKey             string                `json:"server_key"`
	ServerName            string                `json:"server_name"`
	ServerShort           string                `json:"server_short"`
	MatchedGroupID        string                `json:"matched_group_id,omitempty"`
	MatchedGroupName      string                `json:"matched_group_name,omitempty"`
	RawCount              int                   `json:"raw_count"`
	DedupRemoved          int                   `json:"dedup_removed"`
	ExistingInTargetCount int                   `json:"existing_in_target_count"`
	Accounts              []TangoPreviewAccount `json:"accounts"`
}

// TangoPreviewResponse is returned to the UI for interactive group/account selection (strictly zero passwords).
type TangoPreviewResponse struct {
	PreviewID             string                `json:"preview_id"`
	FilePath              string                `json:"file_path"`
	TotalRawRows          int                   `json:"total_raw_rows"`
	TotalDedupRemoved     int                   `json:"total_dedup_removed"`
	TotalValidAccounts    int                   `json:"total_valid_accounts"`
	UniqueChannelAccounts int                   `json:"unique_channel_accounts"`
	InvalidCount          int                   `json:"invalid_count"`
	UnsupportedCount      int                   `json:"unsupported_count"`
	UnsupportedURLs       []TangoUnsupportedURL `json:"unsupported_urls,omitempty"`
	Groups                []TangoPreviewGroup   `json:"groups"`
}

// TangoImportCommitRequest commits only the user-checked accounts from a prior preview session.
type TangoImportCommitRequest struct {
	PreviewID              string   `json:"preview_id"`
	SelectedAccountKeys    []string `json:"selected_account_keys"`
	MergeExistingGroups    bool     `json:"merge_existing_groups"`
	SkipExistingInGroup    bool     `json:"skip_existing_in_group"`
	UpdateExistingPassword bool     `json:"update_existing_password"`
	CollapseImportedGroups bool     `json:"collapse_imported_groups"`
}

// TangoImportResult summarizes what was created/merged/skipped after committing a Tango import.
type TangoImportResult struct {
	GroupsCreated      int `json:"groups_created"`
	GroupsMerged       int `json:"groups_merged"`
	AccountsImported   int `json:"accounts_imported"`
	AccountsSkipped    int `json:"accounts_skipped"`
	CredentialsSaved   int `json:"credentials_saved"`
	CredentialsUpdated int `json:"credentials_updated"`
}

type tangoParsedAccount struct {
	key             string
	username        string
	password        string // transient plaintext kept only inside backend preview cache; never serialized
	remark          string
	duplicateMerged int
}

type tangoParsedGroup struct {
	key          string
	name         string
	channel      string
	serverKey    string
	serverName   string
	serverShort  string
	rawCount     int
	dedupRemoved int
	accounts     []tangoParsedAccount
}

type tangoParsedConfig struct {
	filePath              string
	totalRawRows          int
	totalDedupRemoved     int
	totalValidAccounts    int
	uniqueChannelAccounts int
	invalidCount          int
	unsupportedCount      int
	unsupportedURLs       []TangoUnsupportedURL
	groups                []tangoParsedGroup
}

type tangoPreviewEntry struct {
	id        string
	createdAt time.Time
	parsed    *tangoParsedConfig
}

var (
	tangoCacheMu sync.Mutex
	tangoCache   = make(map[string]*tangoPreviewEntry)
)

// DefaultTangoConfigPath returns the standard Tango browser account config path (%LocalAppData%\TGGAME\accouts2.dat).
func DefaultTangoConfigPath() string {
	if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
		return filepath.Join(localApp, "TGGAME", "accouts2.dat")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "AppData", "Local", "TGGAME", "accouts2.dat")
	}
	return ""
}

// DetectTangoConfig checks if the default local Tango browser configuration file exists.
func DetectTangoConfig() TangoDetectResult {
	p := DefaultTangoConfigPath()
	res := TangoDetectResult{Path: p}
	if p == "" {
		return res
	}
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		res.Exists = true
		res.Size = info.Size()
		res.ModTimeUnixMs = info.ModTime().UnixMilli()
	}
	return res
}

func decodeTangoBytes(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("配置文件为空")
	}
	// UTF-16 LE BOM
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], binary.LittleEndian), nil
	}
	// UTF-16 BE BOM
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], binary.BigEndian), nil
	}
	// UTF-8 BOM
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return string(raw[3:]), nil
	}
	// Heuristic: BOM-less UTF-16 LE (many zero bytes at odd positions)
	sampleLen := len(raw)
	if sampleLen > 256 {
		sampleLen = 256
	}
	if sampleLen >= 8 && len(raw)%2 == 0 {
		oddZeros := 0
		pairs := sampleLen / 2
		for i := 1; i < sampleLen; i += 2 {
			if raw[i] == 0 {
				oddZeros++
			}
		}
		if oddZeros*3 >= pairs {
			return decodeUTF16(raw, binary.LittleEndian), nil
		}
	}
	if !utf8.Valid(raw) {
		return "", errors.New("无法识别的配置文件编码（请确认选择的是糖果浏览器 accouts2.dat 文件）")
	}
	return string(raw), nil
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(b[i*2 : i*2+2])
	}
	return string(utf16.Decode(u16))
}

func unbraceTangoValue(s string) string {
	v := strings.TrimSpace(s)
	if len(v) >= 2 && v[0] == '{' && v[len(v)-1] == '}' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

func decodeTangoPassword(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return "", false
		}
	}
	if !utf8.Valid(b) {
		return "", false
	}
	for _, ch := range b {
		if ch < 0x20 || ch == 0x7F {
			return "", false
		}
	}
	return string(b), true
}

func parseTangoConfigBytes(filePath string, raw []byte) (*tangoParsedConfig, error) {
	text, err := decodeTangoBytes(raw)
	if err != nil {
		return nil, err
	}

	type rawEntry struct {
		name     string
		platform string
		url      string
		username string
		pwd      string
		pagenote string
	}

	var (
		encryVal string
		entries  []rawEntry
		cur      *rawEntry
	)

	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, line := range lines {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			if strings.EqualFold(s, "[GAMEFORM]") {
				entries = append(entries, rawEntry{})
				cur = &entries[len(entries)-1]
			} else {
				cur = nil
			}
			continue
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(s[:eq]))
		v := s[eq+1:]
		if cur == nil {
			if k == "encry" {
				encryVal = strings.TrimSpace(v)
			}
			continue
		}
		switch k {
		case "name":
			cur.name = v
		case "platform":
			cur.platform = v
		case "url":
			cur.url = v
		case "username":
			cur.username = v
		case "pwd":
			cur.pwd = v
		case "pagenote":
			cur.pagenote = v
		}
	}

	if encryVal != "" {
		return nil, errors.New("该糖果配置文件启用了主密码加密保护，请先在糖果浏览器中关闭配置加密后再导入")
	}
	if len(entries) == 0 {
		return nil, errors.New("未在配置文件中识别到 [GAMEFORM] 账号条目，请确认选择的是糖果浏览器 accouts2.dat 文件")
	}

	type groupBuild struct {
		grp      tangoParsedGroup
		accIndex map[string]int // lower(username) -> index in grp.accounts
	}
	type unsupBuild struct {
		baseURL      string
		count        int
		sampleGroups []string
		seenGroups   map[string]bool
	}

	var (
		groupOrder      []string
		groupsByKey     = make(map[string]*groupBuild)
		groupNameScopes = make(map[string]map[string]bool) // rawName -> set of channel|serverKey
		unsupByBase     = make(map[string]*unsupBuild)
		uniqueChanUsers = make(map[string]bool)
		res             = &tangoParsedConfig{
			filePath:     filePath,
			totalRawRows: len(entries),
		}
	)

	for _, e := range entries {
		grpName := unbraceTangoValue(e.name)
		username := unbraceTangoValue(e.username)
		remark := unbraceTangoValue(e.pagenote)
		cleanURL := unbraceTangoValue(e.url)

		resolved, ok := protocol.ResolveClassicURL(cleanURL)
		if !ok {
			res.unsupportedCount++
			bu := resolved.BaseURL
			if bu == "" {
				bu = "(无效或空链接)"
			}
			ub, exists := unsupByBase[bu]
			if !exists {
				ub = &unsupBuild{baseURL: bu, seenGroups: make(map[string]bool)}
				unsupByBase[bu] = ub
			}
			ub.count++
			if grpName != "" && !ub.seenGroups[grpName] && len(ub.sampleGroups) < 3 {
				ub.seenGroups[grpName] = true
				ub.sampleGroups = append(ub.sampleGroups, grpName)
			}
			continue
		}

		if username == "" {
			res.invalidCount++
			continue
		}

		plainPwd, pwdOK := decodeTangoPassword(e.pwd)
		if !pwdOK {
			res.invalidCount++
			continue
		}

		if grpName == "" {
			grpName = resolved.ServerName
		}

		scope := resolved.Channel + "|" + resolved.ServerKey
		if groupNameScopes[grpName] == nil {
			groupNameScopes[grpName] = make(map[string]bool)
		}
		groupNameScopes[grpName][scope] = true

		gKey := grpName + "\x00" + scope
		gb, exists := groupsByKey[gKey]
		if !exists {
			gb = &groupBuild{
				grp: tangoParsedGroup{
					key:         fmt.Sprintf("tg_%d", len(groupOrder)+1),
					name:        grpName,
					channel:     resolved.Channel,
					serverKey:   resolved.ServerKey,
					serverName:  resolved.ServerName,
					serverShort: resolved.ServerShort,
				},
				accIndex: make(map[string]int),
			}
			groupsByKey[gKey] = gb
			groupOrder = append(groupOrder, gKey)
		}
		gb.grp.rawCount++

		lu := strings.ToLower(username)
		uniqueChanUsers[credKey(resolved.Channel, username)] = true

		if idx, dup := gb.accIndex[lu]; dup {
			gb.grp.dedupRemoved++
			res.totalDedupRemoved++
			gb.grp.accounts[idx].duplicateMerged++
			if gb.grp.accounts[idx].remark == "" && remark != "" {
				gb.grp.accounts[idx].remark = remark
			}
			if plainPwd != "" {
				gb.grp.accounts[idx].password = plainPwd
			}
			continue
		}

		accKey := fmt.Sprintf("%s_a%d", gb.grp.key, len(gb.grp.accounts)+1)
		gb.accIndex[lu] = len(gb.grp.accounts)
		gb.grp.accounts = append(gb.grp.accounts, tangoParsedAccount{
			key:      accKey,
			username: username,
			password: plainPwd,
			remark:   remark,
		})
	}

	res.groups = make([]tangoParsedGroup, 0, len(groupOrder))
	for _, gKey := range groupOrder {
		gb := groupsByKey[gKey]
		if len(groupNameScopes[gb.grp.name]) > 1 && gb.grp.serverShort != "" {
			gb.grp.name = fmt.Sprintf("%s (%s)", gb.grp.name, gb.grp.serverShort)
		}
		res.totalValidAccounts += len(gb.grp.accounts)
		res.groups = append(res.groups, gb.grp)
	}
	res.uniqueChannelAccounts = len(uniqueChanUsers)

	if len(unsupByBase) > 0 {
		res.unsupportedURLs = make([]TangoUnsupportedURL, 0, len(unsupByBase))
		for _, ub := range unsupByBase {
			res.unsupportedURLs = append(res.unsupportedURLs, TangoUnsupportedURL{
				BaseURL:      ub.baseURL,
				Count:        ub.count,
				SampleGroups: ub.sampleGroups,
			})
		}
		sort.Slice(res.unsupportedURLs, func(i, j int) bool {
			if res.unsupportedURLs[i].Count != res.unsupportedURLs[j].Count {
				return res.unsupportedURLs[i].Count > res.unsupportedURLs[j].Count
			}
			return res.unsupportedURLs[i].BaseURL < res.unsupportedURLs[j].BaseURL
		})
	}

	return res, nil
}

func wipeParsedPasswords(p *tangoParsedConfig) {
	if p == nil {
		return
	}
	for gi := range p.groups {
		for ai := range p.groups[gi].accounts {
			p.groups[gi].accounts[ai].password = ""
		}
	}
}

func putTangoPreviewCache(parsed *tangoParsedConfig) string {
	id := newID("tgp")
	now := time.Now()
	tangoCacheMu.Lock()
	defer tangoCacheMu.Unlock()

	for k, e := range tangoCache {
		if now.Sub(e.createdAt) > tangoPreviewTTL {
			wipeParsedPasswords(e.parsed)
			delete(tangoCache, k)
		}
	}
	for len(tangoCache) >= tangoMaxCachedPreviews {
		var oldestKey string
		var oldestTime time.Time
		for k, e := range tangoCache {
			if oldestKey == "" || e.createdAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.createdAt
			}
		}
		if oldestKey == "" {
			break
		}
		wipeParsedPasswords(tangoCache[oldestKey].parsed)
		delete(tangoCache, oldestKey)
	}
	tangoCache[id] = &tangoPreviewEntry{
		id:        id,
		createdAt: now,
		parsed:    parsed,
	}
	return id
}

func getTangoPreviewCache(id string) (*tangoParsedConfig, bool) {
	tangoCacheMu.Lock()
	defer tangoCacheMu.Unlock()
	e, ok := tangoCache[id]
	if !ok {
		return nil, false
	}
	if time.Since(e.createdAt) > tangoPreviewTTL {
		wipeParsedPasswords(e.parsed)
		delete(tangoCache, id)
		return nil, false
	}
	return e.parsed, true
}

// ResolveTangoConfigPath normalizes a user-supplied file or directory path into a concrete accouts2.dat path.
// It strips surrounding quotes, expands %ENV% variables, and if given a directory (e.g. Tango's "用户数据目录"),
// automatically locates accouts2.dat inside it.
func ResolveTangoConfigPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if len(p) >= 2 && ((p[0] == '"' && p[len(p)-1] == '"') || (p[0] == '\'' && p[len(p)-1] == '\'')) {
		p = strings.TrimSpace(p[1 : len(p)-1])
	}
	if p == "" {
		p = DefaultTangoConfigPath()
	}
	if p == "" {
		return "", errors.New("未指定糖果配置文件路径")
	}
	p = expandWinEnvVars(p)
	p = filepath.Clean(p)

	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("未找到糖果配置文件或目录: %s", p)
		}
		return "", fmt.Errorf("无法访问路径 %s: %w", p, err)
	}
	if !info.IsDir() {
		return p, nil
	}

	candidates := []string{
		filepath.Join(p, "accouts2.dat"),
		filepath.Join(p, "TGGAME", "accouts2.dat"),
		filepath.Join(p, "accounts2.dat"),
	}
	for _, cand := range candidates {
		if ci, cErr := os.Stat(cand); cErr == nil && !ci.IsDir() {
			return cand, nil
		}
	}
	return "", fmt.Errorf("该目录下未找到 accouts2.dat 配置文件: %s", p)
}

func expandWinEnvVars(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '%' {
			end := strings.IndexByte(s[i+1:], '%')
			if end > 0 {
				varName := s[i+1 : i+1+end]
				if val := os.Getenv(varName); val != "" {
					b.WriteString(val)
					i += end + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// PreviewTangoConfig parses a local Tango browser accouts2.dat file (or user data directory containing it)
// and builds a password-free preview matched against the current Store.
func (s *Store) PreviewTangoConfig(filePath string) (*TangoPreviewResponse, error) {
	resolvedPath, err := ResolveTangoConfigPath(filePath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(resolvedPath)
	if err != nil {
		return nil, fmt.Errorf("读取糖果配置文件失败: %w", err)
	}
	return s.PreviewTangoConfigBytes(resolvedPath, raw)
}

// PreviewTangoConfigBytes parses raw Tango config bytes and caches the preview session in memory.
func (s *Store) PreviewTangoConfigBytes(filePath string, raw []byte) (*TangoPreviewResponse, error) {
	parsed, err := parseTangoConfigBytes(filePath, raw)
	if err != nil {
		return nil, err
	}

	previewID := putTangoPreviewCache(parsed)

	// Build comparison indices against current store without mutating anything.
	s.mu.RLock()
	type grpMatchKey struct {
		nameLower string
		channel   string
		serverKey string
	}
	existingGroups := make(map[grpMatchKey]Group, len(s.data.Groups))
	for _, g := range s.data.Groups {
		k := grpMatchKey{
			nameLower: strings.ToLower(strings.TrimSpace(g.Name)),
			channel:   protocol.NormalizeChannelID(g.Channel),
			serverKey: strings.ToLower(strings.TrimSpace(g.ServerKey)),
		}
		if _, exists := existingGroups[k]; !exists {
			existingGroups[k] = g
		}
	}
	existingAccInGroup := make(map[string]map[string]bool)
	existingInChannel := make(map[string]bool)
	for _, a := range s.data.Accounts {
		lu := strings.ToLower(strings.TrimSpace(a.Username))
		if lu == "" {
			continue
		}
		if existingAccInGroup[a.GroupID] == nil {
			existingAccInGroup[a.GroupID] = make(map[string]bool)
		}
		existingAccInGroup[a.GroupID][lu] = true
		existingInChannel[credKey(a.Channel, a.Username)] = true
	}
	s.mu.RUnlock()

	previewGroups := make([]TangoPreviewGroup, 0, len(parsed.groups))
	for _, g := range parsed.groups {
		mk := grpMatchKey{
			nameLower: strings.ToLower(strings.TrimSpace(g.name)),
			channel:   protocol.NormalizeChannelID(g.channel),
			serverKey: strings.ToLower(strings.TrimSpace(g.serverKey)),
		}
		matched, hasMatch := existingGroups[mk]

		pAccs := make([]TangoPreviewAccount, 0, len(g.accounts))
		existingCnt := 0
		for _, a := range g.accounts {
			lu := strings.ToLower(strings.TrimSpace(a.username))
			alreadyInTarget := hasMatch && existingAccInGroup[matched.ID][lu]
			if alreadyInTarget {
				existingCnt++
			}
			existsInCh := existingInChannel[credKey(g.channel, a.username)]
			pAccs = append(pAccs, TangoPreviewAccount{
				Key:             a.key,
				Username:        a.username,
				Remark:          a.remark,
				HasPassword:     a.password != "",
				AlreadyInTarget: alreadyInTarget,
				ExistsInChannel: existsInCh,
				DuplicateMerged: a.duplicateMerged,
			})
		}

		pg := TangoPreviewGroup{
			Key:                   g.key,
			Name:                  g.name,
			Channel:               g.channel,
			ServerKey:             g.serverKey,
			ServerName:            g.serverName,
			ServerShort:           g.serverShort,
			RawCount:              g.rawCount,
			DedupRemoved:          g.dedupRemoved,
			ExistingInTargetCount: existingCnt,
			Accounts:              pAccs,
		}
		if hasMatch {
			pg.MatchedGroupID = matched.ID
			pg.MatchedGroupName = matched.Name
		}
		previewGroups = append(previewGroups, pg)
	}

	return &TangoPreviewResponse{
		PreviewID:             previewID,
		FilePath:              parsed.filePath,
		TotalRawRows:          parsed.totalRawRows,
		TotalDedupRemoved:     parsed.totalDedupRemoved,
		TotalValidAccounts:    parsed.totalValidAccounts,
		UniqueChannelAccounts: parsed.uniqueChannelAccounts,
		InvalidCount:          parsed.invalidCount,
		UnsupportedCount:      parsed.unsupportedCount,
		UnsupportedURLs:       parsed.unsupportedURLs,
		Groups:                previewGroups,
	}, nil
}

// CommitTangoImport imports only the user-selected accounts from a previewed Tango config.
// Unique channel credentials are DPAPI-encrypted concurrently outside the store mutex and written once atomically.
func (s *Store) CommitTangoImport(req TangoImportCommitRequest) (*TangoImportResult, error) {
	parsed, ok := getTangoPreviewCache(strings.TrimSpace(req.PreviewID))
	if !ok || parsed == nil {
		return nil, errors.New("导入预览已过期，请重新读取糖果配置文件")
	}
	if len(req.SelectedAccountKeys) == 0 {
		return nil, errors.New("请至少勾选一个要导入的账号")
	}

	selectedSet := make(map[string]bool, len(req.SelectedAccountKeys))
	for _, k := range req.SelectedAccountKeys {
		if k = strings.TrimSpace(k); k != "" {
			selectedSet[k] = true
		}
	}

	type selectedGroup struct {
		src      tangoParsedGroup
		accounts []tangoParsedAccount
	}
	var chosen []selectedGroup
	plainToEncrypt := make(map[string]string)

	// Snapshot which channel credentials already exist so we avoid unnecessary DPAPI work when UpdateExistingPassword=false.
	s.mu.RLock()
	existingCredKeys := make(map[string]bool, len(s.credByKey))
	for k, enc := range s.credByKey {
		if enc != "" {
			existingCredKeys[k] = true
		}
	}
	s.mu.RUnlock()

	for _, g := range parsed.groups {
		var accs []tangoParsedAccount
		for _, a := range g.accounts {
			if !selectedSet[a.key] {
				continue
			}
			accs = append(accs, a)
			if a.password != "" {
				ck := credKey(g.channel, a.username)
				if req.UpdateExistingPassword || !existingCredKeys[ck] {
					plainToEncrypt[ck] = a.password
				}
			}
		}
		if len(accs) > 0 {
			chosen = append(chosen, selectedGroup{src: g, accounts: accs})
		}
	}
	if len(chosen) == 0 {
		return nil, errors.New("未匹配到任何已勾选的账号")
	}

	// Encrypt all unique channel passwords concurrently outside Store.mu.
	encMap, err := encryptSecretsConcurrent(plainToEncrypt)
	if err != nil {
		return nil, fmt.Errorf("加密导入密码失败: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	type grpMatchKey struct {
		nameLower string
		channel   string
		serverKey string
	}
	existingGroups := make(map[grpMatchKey]string, len(s.data.Groups))
	maxGrpOrd := 0
	for _, g := range s.data.Groups {
		if g.SortOrder > maxGrpOrd {
			maxGrpOrd = g.SortOrder
		}
		k := grpMatchKey{
			nameLower: strings.ToLower(strings.TrimSpace(g.Name)),
			channel:   protocol.NormalizeChannelID(g.Channel),
			serverKey: strings.ToLower(strings.TrimSpace(g.ServerKey)),
		}
		if _, exists := existingGroups[k]; !exists {
			existingGroups[k] = g.ID
		}
	}

	existingInGroup := make(map[string]map[string]bool)
	maxAccOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxAccOrd {
			maxAccOrd = a.SortOrder
		}
		lu := strings.ToLower(strings.TrimSpace(a.Username))
		if lu == "" {
			continue
		}
		if existingInGroup[a.GroupID] == nil {
			existingInGroup[a.GroupID] = make(map[string]bool)
		}
		existingInGroup[a.GroupID][lu] = true
	}

	res := &TangoImportResult{}
	updatedCreds := make(map[string]bool)

	for _, cg := range chosen {
		chOpt, ok := protocol.ResolveChannel(cg.src.channel)
		if !ok {
			continue
		}
		resolvedSrvKey, err := normalizeGroupServerKey(chOpt, cg.src.serverKey)
		if err != nil {
			continue
		}

		// Determine target group (merge or create)
		var targetGroupID string
		mk := grpMatchKey{
			nameLower: strings.ToLower(strings.TrimSpace(cg.src.name)),
			channel:   chOpt.ID,
			serverKey: strings.ToLower(strings.TrimSpace(resolvedSrvKey)),
		}
		if req.MergeExistingGroups {
			if existingID, found := existingGroups[mk]; found {
				targetGroupID = existingID
				res.GroupsMerged++
			}
		}
		if targetGroupID == "" {
			maxGrpOrd++
			collapsed := req.CollapseImportedGroups && len(cg.accounts) >= 12
			newGrp := Group{
				ID:        newID("grp"),
				Name:      cg.src.name,
				Channel:   chOpt.ID,
				ServerKey: resolvedSrvKey,
				Collapsed: collapsed,
				SortOrder: maxGrpOrd,
			}
			s.data.Groups = append(s.data.Groups, newGrp)
			targetGroupID = newGrp.ID
			existingGroups[mk] = newGrp.ID
			res.GroupsCreated++
		}

		if existingInGroup[targetGroupID] == nil {
			existingInGroup[targetGroupID] = make(map[string]bool)
		}

		for _, a := range cg.accounts {
			lu := strings.ToLower(strings.TrimSpace(a.username))
			ck := credKey(chOpt.ID, a.username)

			// Upsert shared channel credential if encrypted
			if enc := encMap[ck]; enc != "" && !updatedCreds[ck] {
				if s.credByKey[ck] != "" {
					if req.UpdateExistingPassword {
						s.credByKey[ck] = enc
						res.CredentialsUpdated++
					}
				} else {
					s.credByKey[ck] = enc
					res.CredentialsSaved++
				}
				updatedCreds[ck] = true
			}

			if req.SkipExistingInGroup && existingInGroup[targetGroupID][lu] {
				res.AccountsSkipped++
				continue
			}
			if !chOpt.PasswordOptional && !s.hasPasswordLocked(chOpt.ID, a.username) {
				res.AccountsSkipped++
				continue
			}

			maxAccOrd++
			s.data.Accounts = append(s.data.Accounts, AccountRecord{
				ID:        newID("acc"),
				GroupID:   targetGroupID,
				Channel:   chOpt.ID,
				Username:  a.username,
				Remark:    a.remark,
				SortOrder: maxAccOrd,
			})
			existingInGroup[targetGroupID][lu] = true
			res.AccountsImported++
		}
	}

	s.syncCredentialsSliceLocked()
	s.catalogRev++
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return res, nil
}
