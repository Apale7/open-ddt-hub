package protocol

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ddtCodeLabyrinth uint16 = 733 // 0x02DD ePackageType.LABYRINTH (勇士秘境 60-stage secret realm; 中文统一称“秘境”，勿译作“迷宫”)

	labyrinthSubActiveInfo   byte = 1  // S->C open state
	labyrinthSubPlayerInfo   byte = 2  // S->C floor/HP/attempts/continues
	labyrinthSubContinueNext byte = 3  // C->S continue to next stage after picking buff
	labyrinthSubSelectSkill  byte = 5  // S->C 3 buff offers + authoritative [suit1, suit2, suit3] counts
	labyrinthSubSelectResult byte = 6  // C->S pick index (0..3) / S->C confirmed selectedIndex (1..3)
	labyrinthSubRefreshBuff  byte = 9  // C->S refresh offered buffs
	labyrinthSubBuffData     byte = 11 // C->S query / S->C 22 stat totals + active suit skill IDs
	labyrinthSubRank         byte = 18 // C->S query / S->C myRank, myFloor, top list

	LabyrinthRoomType     = 37
	LabyrinthMaxFloor     = 60
	LabyrinthMaxPicks     = 59 // Clearing floor 60 finishes the run without a 60th buff pick (floors 1..59 grant picks).
	LabyrinthSuitMaxCount = 30
)

// LabyrinthBuffSpec describes one entry from WarriorFamSkillList.xml (single buff or suit synergy tier).
type LabyrinthBuffSpec struct {
	ID            int    `json:"id"`
	SuitID        int    `json:"suit_id"`         // 1=强体, 2=狂热, 3=血战
	SkillType     int    `json:"skill_type"`      // 1=single pickable buff, 2=suit synergy tier
	NeedSuitCount int    `json:"need_suit_count"` // 0 for single, 10/15/20/25/30 for synergy tier
	SkillIcon     int    `json:"skill_icon"`      // image/labyrinth/buff/<SkillIcon>.png
	SkillDesc     string `json:"skill_desc"`
	TipsDesc      string `json:"tips_desc"`
}

// LabyrinthTotals holds all accumulated stat bonuses reported by S->C code=733 sub=11
// (and incrementally updated locally on S->C sub=6 during continuous climbing).
type LabyrinthTotals struct {
	AttackFlat          int `json:"attack_flat"`
	DefenceFlat         int `json:"defence_flat,omitempty"`
	AgilityFlat         int `json:"agility_flat"`
	LuckFlat            int `json:"luck_flat"`
	AttackRate          int `json:"attack_rate"`
	DefenceRate         int `json:"defence_rate,omitempty"`
	AgilityRate         int `json:"agility_rate"`
	LuckRate            int `json:"luck_rate"`
	ReduceDamageRate    int `json:"reduce_damage_rate"`
	DamageFlat          int `json:"damage_flat"`
	DamageRate          int `json:"damage_rate"`
	CritRate            int `json:"crit_rate"`
	CritDamage          int `json:"crit_damage"`
	ArmorFlat           int `json:"armor_flat"`
	ArmorRate           int `json:"armor_rate"`
	HPFlat              int `json:"hp_flat"`
	HPRate              int `json:"hp_rate"`
	TurnRecoverPermille int `json:"turn_recover_permille"` // 0.1% units (e.g. 5 = 0.5%)
	VampirePermille     int `json:"vampire_permille"`      // 0.1% units (e.g. 39 = 3.9%)
	AddDamageRate       int `json:"add_damage_rate"`
	Extra20             int `json:"extra_20,omitempty"`
	Extra21             int `json:"extra_21,omitempty"`
}

// LabyrinthState is the passively observed live state of a session's 60-stage WarriorFam Labyrinth run.
type LabyrinthState struct {
	HasData           bool                `json:"has_data"`
	HasBuffData       bool                `json:"has_buff_data"`
	SiteURL           string              `json:"site_url,omitempty"`
	OpenState         int                 `json:"open_state,omitempty"`
	InLabyrinth       bool                `json:"in_labyrinth,omitempty"`
	CurFloor          int                 `json:"cur_floor"`
	MaxFloor          int                 `json:"max_floor,omitempty"`
	MaxFloorTurnCount int                 `json:"max_floor_turn_count,omitempty"`
	CurHP             int                 `json:"cur_hp,omitempty"`
	MaxHP             int                 `json:"max_hp,omitempty"`
	FightCount        int                 `json:"fight_count,omitempty"`
	ContinueUsed      int                 `json:"continue_used,omitempty"`
	MyRank            int                 `json:"my_rank,omitempty"`
	SuitCounts        [3]int              `json:"suit_counts"`                   // [强体(1), 狂热(2), 血战(3)]
	SuitCountSource   string              `json:"suit_count_source,omitempty"`   // "server_select" | "exact_deduced" | "estimated"
	PickedTotal       int                 `json:"picked_total"`                  // SuitCounts[0]+SuitCounts[1]+SuitCounts[2]
	RemainingPicks    int                 `json:"remaining_picks"`               // max(0, 59 - used), since floor 60 clear ends run without a pick
	ActiveSuitIDs     []int               `json:"active_suit_ids,omitempty"`     // Activated SkillType=2 IDs (19..33)
	SingleCounts      map[int]int         `json:"single_counts,omitempty"`       // BuffID(1..18) -> picked count
	Totals            LabyrinthTotals     `json:"totals"`
	Selecting         bool                `json:"selecting,omitempty"`           // Post-stage 3-choice popup currently active
	OfferBuffIDs      []int               `json:"offer_buff_ids,omitempty"`      // Current 3 offered BuffIDs from sub=5
	SelectedIndex     int                 `json:"selected_index,omitempty"`      // 1..3 once confirmed by sub=6
	SelectedBuffID    int                 `json:"selected_buff_id,omitempty"`    // Confirmed BuffID from OfferBuffIDs
	CatalogOverrides  []LabyrinthBuffSpec `json:"catalog_overrides,omitempty"`   // Live XML specs only if changed from default
	AutoOpenSeq       uint64              `json:"auto_open_seq,omitempty"`       // Incremented on panel/selection/entry events
	UpdatedAtMs       int64               `json:"updated_at_ms,omitempty"`
}

// Clone returns a deep copy of LabyrinthState safe for cross-goroutine snapshots.
func (s LabyrinthState) Clone() LabyrinthState {
	cp := s
	if len(s.ActiveSuitIDs) > 0 {
		cp.ActiveSuitIDs = append([]int(nil), s.ActiveSuitIDs...)
	}
	if len(s.OfferBuffIDs) > 0 {
		cp.OfferBuffIDs = append([]int(nil), s.OfferBuffIDs...)
	}
	if len(s.SingleCounts) > 0 {
		cp.SingleCounts = make(map[int]int, len(s.SingleCounts))
		for k, v := range s.SingleCounts {
			cp.SingleCounts[k] = v
		}
	}
	if len(s.CatalogOverrides) > 0 {
		cp.CatalogOverrides = append([]LabyrinthBuffSpec(nil), s.CatalogOverrides...)
	}
	return cp
}

// DefaultLabyrinthCatalog returns the canonical Classic 3.6.2 WarriorFamSkillList.xml definitions.
func DefaultLabyrinthCatalog() []LabyrinthBuffSpec {
	out := make([]LabyrinthBuffSpec, len(defaultLabyrinthCatalog))
	copy(out, defaultLabyrinthCatalog)
	return out
}

var defaultLabyrinthCatalog = []LabyrinthBuffSpec{
	// Suit 1: 强体 (7 single buffs)
	{ID: 1, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 1, SkillDesc: "攻击+80", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 3, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 3, SkillDesc: "敏捷+80", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 4, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 4, SkillDesc: "幸运+80", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 5, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 5, SkillDesc: "攻击+5%", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 6, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 38, SkillDesc: "副本减伤+4%", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 7, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 7, SkillDesc: "敏捷+5%", TipsDesc: "可以用于组建强体技能套组"},
	{ID: 8, SuitID: 1, SkillType: 1, NeedSuitCount: 0, SkillIcon: 8, SkillDesc: "幸运+5%", TipsDesc: "可以用于组建强体技能套组"},
	// Suit 2: 狂热 (4 single buffs)
	{ID: 9, SuitID: 2, SkillType: 1, NeedSuitCount: 0, SkillIcon: 9, SkillDesc: "伤害+45", TipsDesc: "可以用于组建狂热技能套组"},
	{ID: 10, SuitID: 2, SkillType: 1, NeedSuitCount: 0, SkillIcon: 10, SkillDesc: "暴击率+6%", TipsDesc: "可以用于组建狂热技能套组"},
	{ID: 11, SuitID: 2, SkillType: 1, NeedSuitCount: 0, SkillIcon: 11, SkillDesc: "伤害+4%", TipsDesc: "可以用于组建狂热技能套组"},
	{ID: 12, SuitID: 2, SkillType: 1, NeedSuitCount: 0, SkillIcon: 12, SkillDesc: "暴击伤害+8%", TipsDesc: "可以用于组建狂热技能套组"},
	// Suit 3: 血战 (5 single buffs)
	{ID: 13, SuitID: 3, SkillType: 1, NeedSuitCount: 0, SkillIcon: 37, SkillDesc: "副本增伤+3%", TipsDesc: "可以用于组建血战技能套组"},
	{ID: 15, SuitID: 3, SkillType: 1, NeedSuitCount: 0, SkillIcon: 15, SkillDesc: "最大血量+800", TipsDesc: "可以用于组建血战技能套组"},
	{ID: 16, SuitID: 3, SkillType: 1, NeedSuitCount: 0, SkillIcon: 16, SkillDesc: "最大血量+8%", TipsDesc: "可以用于组建血战技能套组"},
	{ID: 17, SuitID: 3, SkillType: 1, NeedSuitCount: 0, SkillIcon: 17, SkillDesc: "回合恢复0.5%血量", TipsDesc: "可以用于组建血战技能套组"},
	{ID: 18, SuitID: 3, SkillType: 1, NeedSuitCount: 0, SkillIcon: 18, SkillDesc: "吸血+0.3%", TipsDesc: "可以用于组建血战技能套组"},
	// Suit 2: 狂热 tiers
	{ID: 19, SuitID: 2, SkillType: 2, NeedSuitCount: 10, SkillIcon: 19, SkillDesc: "狂热", TipsDesc: "狂热10：伤害+225"},
	{ID: 20, SuitID: 2, SkillType: 2, NeedSuitCount: 15, SkillIcon: 20, SkillDesc: "狂热", TipsDesc: "狂热15：暴击率+30%,伤害+225"},
	{ID: 21, SuitID: 2, SkillType: 2, NeedSuitCount: 20, SkillIcon: 21, SkillDesc: "狂热", TipsDesc: "狂热20：伤害+25%,暴击率+30%,伤害+225"},
	{ID: 22, SuitID: 2, SkillType: 2, NeedSuitCount: 25, SkillIcon: 21, SkillDesc: "狂热", TipsDesc: "狂热25：暴击伤害+40%,伤害+25%,暴击率+30%,伤害+225"},
	{ID: 23, SuitID: 2, SkillType: 2, NeedSuitCount: 30, SkillIcon: 22, SkillDesc: "狂热", TipsDesc: "狂热30：暴击伤害+40%,伤害+50%,暴击率+30%,伤害+225"},
	// Suit 3: 血战 tiers
	{ID: 24, SuitID: 3, SkillType: 2, NeedSuitCount: 10, SkillIcon: 32, SkillDesc: "血战", TipsDesc: "血战10：吸血+1.5%"},
	{ID: 25, SuitID: 3, SkillType: 2, NeedSuitCount: 15, SkillIcon: 33, SkillDesc: "血战", TipsDesc: "血战15：副本增伤18%，吸血+1.5%"},
	{ID: 26, SuitID: 3, SkillType: 2, NeedSuitCount: 20, SkillIcon: 34, SkillDesc: "血战", TipsDesc: "血战20：血量上限+40%，副本增伤18%，吸血+1.5%"},
	{ID: 27, SuitID: 3, SkillType: 2, NeedSuitCount: 25, SkillIcon: 35, SkillDesc: "血战", TipsDesc: "血战25：开场扣除60%最大生命值，获得22%副本增伤，血量上限+40%，副本增伤18%，吸血+1.5%"},
	{ID: 28, SuitID: 3, SkillType: 2, NeedSuitCount: 30, SkillIcon: 36, SkillDesc: "血战", TipsDesc: "血战30：开场扣除60%最大生命值，获得22%副本增伤，该伤害每扣除1000点血量，额外增加50点伤害值。血量上限+40%，副本增伤18%，吸血+1.5%"},
	// Suit 1: 强体 tiers
	{ID: 29, SuitID: 1, SkillType: 2, NeedSuitCount: 10, SkillIcon: 27, SkillDesc: "强体", TipsDesc: "强体10：攻击+25%"},
	{ID: 30, SuitID: 1, SkillType: 2, NeedSuitCount: 15, SkillIcon: 28, SkillDesc: "强体", TipsDesc: "强体15：减伤+20%,攻击+25%"},
	{ID: 31, SuitID: 1, SkillType: 2, NeedSuitCount: 20, SkillIcon: 29, SkillDesc: "强体", TipsDesc: "强体20：敏捷+25%,减伤+20%,攻击+25%"},
	{ID: 32, SuitID: 1, SkillType: 2, NeedSuitCount: 25, SkillIcon: 30, SkillDesc: "强体", TipsDesc: "强体25：幸运+25%,敏捷+25%,减伤+20%,攻击+25%"},
	{ID: 33, SuitID: 1, SkillType: 2, NeedSuitCount: 30, SkillIcon: 31, SkillDesc: "强体", TipsDesc: "强体30：幸运+25%,敏捷+25%,减伤+20%,攻击+65%"},
}

var defaultLabyrinthByID = func() map[int]LabyrinthBuffSpec {
	m := make(map[int]LabyrinthBuffSpec, len(defaultLabyrinthCatalog))
	for _, it := range defaultLabyrinthCatalog {
		m[it.ID] = it
	}
	return m
}()

// LabyrinthTracker passively observes ClassicBridge HTTP and TCP events to track WarriorFam Labyrinth
// floor progress, 3-suit synergy counts, 16 single-buff pick counts, and live total stat effects.
type LabyrinthTracker struct {
	mu               sync.Mutex
	roleID           string
	state            LabyrinthState
	catalogByID      map[int]LabyrinthBuffSpec
	selectionApplied bool
	blood25InTotals  bool // tracks whether server includes blood25's +22% add-damage inside sub=11 totals
}

func NewLabyrinthTracker() *LabyrinthTracker {
	cat := make(map[int]LabyrinthBuffSpec, len(defaultLabyrinthCatalog))
	for _, it := range defaultLabyrinthCatalog {
		cat[it.ID] = it
	}
	return &LabyrinthTracker{
		catalogByID: cat,
	}
}

func (t *LabyrinthTracker) State() LabyrinthState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state.Clone()
}

// Reset clears player progress before the old movie's TCP close is reported.
func (t *LabyrinthTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resetRoleLocked()
}

func (t *LabyrinthTracker) resetRoleLocked() {
	t.roleID = ""
	t.state = LabyrinthState{SiteURL: t.state.SiteURL, CatalogOverrides: t.state.CatalogOverrides}
	t.selectionApplied = false
	t.blood25InTotals = false
}

// HandleEvent processes a ClassicBridge StreamEvent and returns (newState, true) whenever LabyrinthState changes.
func (t *LabyrinthTracker) HandleEvent(ev StreamEvent) (LabyrinthState, bool) {
	// Lock-free fast-path rejection for unrelated high-frequency combat/UI events.
	var tcpPkt TCPPacket
	switch ev.Type {
	case EventTCPPacket:
		var ok bool
		tcpPkt, ok = ev.Payload.(TCPPacket)
		if !ok {
			if pktPtr, ok2 := ev.Payload.(*TCPPacket); ok2 && pktPtr != nil {
				tcpPkt = *pktPtr
			} else {
				return LabyrinthState{}, false
			}
		}
		if tcpPkt.Code != ddtCodeLabyrinth &&
			tcpPkt.Code != ddtCodeGameRoom &&
			!(tcpPkt.Code == ddtCodeGameCmd && tcpPkt.Direction == "S->C") &&
			!(tcpPkt.Code == ddtCodeSceneLogin && tcpPkt.Direction == "C->S") {
			return LabyrinthState{}, false
		}
	case EventPlayerProfile, EventConfigLoaded, EventHTTPData, EventTCPClosed:
	default:
		return LabyrinthState{}, false
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	now := ev.Timestamp
	if now.IsZero() {
		now = time.Now()
	}

	changed := false
	switch ev.Type {
	case EventPlayerProfile:
		if p, ok := ev.Payload.(*PlayerProfile); ok && p != nil {
			if id := strings.TrimSpace(p.ID); id != "" {
				if t.roleID != "" && t.roleID != id {
					t.resetRoleLocked()
				}
				t.roleID = id
			}
		}
	case EventConfigLoaded:
		if cfg, ok := ev.Payload.(*ServerConfig); ok && cfg != nil {
			site := strings.TrimSpace(cfg.Site)
			if site != "" && site != t.state.SiteURL {
				t.state.SiteURL = site
				changed = true
			}
		}

	case EventHTTPData:
		if res, ok := ev.Payload.(*XMLRecordResult); ok && res != nil {
			changed = t.applyHTTPXMLLocked(res)
		}

	case EventTCPClosed:
		if t.state.Selecting || t.state.InLabyrinth {
			t.state.Selecting = false
			t.state.InLabyrinth = false
			t.selectionApplied = false
			changed = true
		}

	case EventTCPPacket:
		changed = t.applyTCPPacketLocked(tcpPkt, now)
	}

	if !changed {
		return LabyrinthState{}, false
	}
	t.state.UpdatedAtMs = now.UnixMilli()
	return t.state.Clone(), true
}

func (t *LabyrinthTracker) applyHTTPXMLLocked(res *XMLRecordResult) bool {
	low := strings.ToLower(strings.TrimSpace(res.Endpoint))
	if !strings.Contains(low, "warriorfamskilllist") || len(res.Items) == 0 {
		return false
	}

	parsed := make([]LabyrinthBuffSpec, 0, len(res.Items))
	differs := len(res.Items) != len(defaultLabyrinthCatalog)
	for _, it := range res.Items {
		id, err := strconv.Atoi(pickLabAttr(it, "ID"))
		if err != nil || id <= 0 {
			continue
		}
		suitID, _ := strconv.Atoi(pickLabAttr(it, "SuitID"))
		skillType, _ := strconv.Atoi(pickLabAttr(it, "SkillType"))
		needCnt, _ := strconv.Atoi(pickLabAttr(it, "NeedSuitCount"))
		icon, _ := strconv.Atoi(pickLabAttr(it, "SkillIcon"))
		spec := LabyrinthBuffSpec{
			ID:            id,
			SuitID:        suitID,
			SkillType:     skillType,
			NeedSuitCount: needCnt,
			SkillIcon:     icon,
			SkillDesc:     pickLabAttr(it, "SkillDesc"),
			TipsDesc:      pickLabAttr(it, "TipsDesc"),
		}
		parsed = append(parsed, spec)
		t.catalogByID[id] = spec
		if def, ok := defaultLabyrinthByID[id]; !ok || def != spec {
			differs = true
		}
	}
	if len(parsed) == 0 {
		return false
	}
	sort.Slice(parsed, func(i, j int) bool { return parsed[i].ID < parsed[j].ID })
	if differs {
		t.state.CatalogOverrides = parsed
		return true
	}
	if len(t.state.CatalogOverrides) > 0 {
		t.state.CatalogOverrides = nil
		return true
	}
	return false
}

func pickLabAttr(m map[string]string, key string) string {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (t *LabyrinthTracker) applyTCPPacketLocked(pkt TCPPacket, now time.Time) bool {
	if pkt.Code == ddtCodeSceneLogin && pkt.Direction == "C->S" {
		if t.state.InLabyrinth || t.state.Selecting {
			t.state.InLabyrinth = false
			t.state.Selecting = false
			t.selectionApplied = false
			return true
		}
		return false
	}
	if pkt.Code != ddtCodeGameRoom &&
		!(pkt.Code == ddtCodeGameCmd && pkt.Direction == "S->C") &&
		pkt.Code != ddtCodeLabyrinth {
		return false
	}
	raw, ok := pkt.PayloadBytes()
	if !ok {
		return false
	}

	// Track entering/leaving room type 37 (WarriorFam Labyrinth) via standard GAME_ROOM / GAME_CMD.
	if pkt.Code == ddtCodeGameRoom {
		return t.applyGameRoomLocked(pkt.Direction, raw)
	}
	if pkt.Code == ddtCodeGameCmd && pkt.Direction == "S->C" {
		return t.applyGameCmdLocked(raw)
	}

	sub := raw[0]
	body := raw[1:]
	if pkt.Direction == "C->S" {
		switch sub {
		case labyrinthSubContinueNext: // Clicked "继续挑战"
			if t.state.Selecting {
				t.state.Selecting = false
				t.selectionApplied = false
				return true
			}
		}
		return false
	}

	// S->C code=733
	switch sub {
	case labyrinthSubActiveInfo:
		return t.parseActiveInfoLocked(body)
	case labyrinthSubPlayerInfo:
		return t.parsePlayerInfoLocked(body)
	case labyrinthSubSelectSkill:
		return t.parseSelectSkillLocked(body)
	case labyrinthSubSelectResult:
		return t.parseSelectResultLocked(body)
	case labyrinthSubBuffData:
		return t.parseBuffDataLocked(body)
	case labyrinthSubRank:
		return t.parseRankLocked(body)
	}
	return false
}

func (t *LabyrinthTracker) applyGameRoomLocked(dir string, raw []byte) bool {
	r := newPktReader(raw)
	if dir == "C->S" {
		sub := r.int32()
		if r.err == nil && sub == 5 && (t.state.InLabyrinth || t.state.Selecting) {
			t.state.InLabyrinth = false
			t.state.Selecting = false
			t.selectionApplied = false
			return true
		}
		return false
	}
	sub := r.byte()
	if r.err != nil {
		return false
	}
	if sub == 0 { // GAME_ROOM_CREATE S->C: int32(id), byte(roomType)
		_ = r.int32()
		roomType := int(r.byte())
		if r.err != nil {
			return false
		}
		inLab := roomType == LabyrinthRoomType
		if inLab != t.state.InLabyrinth {
			t.state.InLabyrinth = inLab
			if inLab {
				t.state.HasData = true
				t.state.AutoOpenSeq++
			} else {
				t.state.Selecting = false
				t.selectionApplied = false
			}
			return true
		}
	} else if sub == 5 && (t.state.InLabyrinth || t.state.Selecting) {
		t.state.InLabyrinth = false
		t.state.Selecting = false
		t.selectionApplied = false
		return true
	}
	return false
}

func (t *LabyrinthTracker) applyGameCmdLocked(raw []byte) bool {
	if len(raw) < 5 || raw[0] != 101 { // GAME_CREATE: sub=101, int32(roomType)
		return false
	}
	r := newPktReader(raw[1:])
	roomType := int(r.int32())
	if r.err != nil {
		return false
	}
	inLab := roomType == LabyrinthRoomType
	changed := false
	if inLab != t.state.InLabyrinth {
		t.state.InLabyrinth = inLab
		if inLab {
			t.state.HasData = true
			t.state.AutoOpenSeq++
		}
		changed = true
	}
	if t.state.Selecting {
		t.state.Selecting = false
		t.selectionApplied = false
		changed = true
	}
	return changed
}

func (t *LabyrinthTracker) parseActiveInfoLocked(body []byte) bool {
	r := newPktReader(body)
	_ = r.int32()
	_ = r.int32()
	state := int(r.int32())
	if r.err != nil {
		return false
	}
	if t.state.OpenState == state {
		return false
	}
	t.state.OpenState = state
	return true
}

func (t *LabyrinthTracker) parsePlayerInfoLocked(body []byte) bool {
	r := newPktReader(body)
	maxFloor := int(r.int32())
	maxTurn := int(r.int32())
	_ = r.take(7) // readDate(): int16(year) + 5*byte(month,day,hour,min,sec)
	curFloor := int(r.int32())
	fightCnt := int(r.int32())
	continueUsed := int(r.int32())
	curHP := int(r.int32())
	maxHP := int(r.int32())
	_ = r.utf() // awardState
	if r.err != nil {
		return false
	}

	// If weekly run was reset (curFloor == 0), clear stale buff/suit counters cleanly.
	if curFloor == 0 && (t.state.PickedTotal > 0 || t.state.CurFloor > 0) {
		t.state.SuitCounts = [3]int{}
		t.state.PickedTotal = 0
		t.state.ActiveSuitIDs = nil
		t.state.SingleCounts = nil
		t.state.Totals = LabyrinthTotals{}
		t.state.SuitCountSource = ""
		t.state.HasBuffData = false
		t.state.Selecting = false
		t.state.OfferBuffIDs = nil
		t.state.SelectedIndex = 0
		t.state.SelectedBuffID = 0
		t.selectionApplied = false
	}

	t.state.HasData = true
	t.state.MaxFloor = maxFloor
	t.state.MaxFloorTurnCount = maxTurn
	t.state.CurFloor = curFloor
	t.state.FightCount = fightCnt
	t.state.ContinueUsed = continueUsed
	t.state.CurHP = curHP
	t.state.MaxHP = maxHP
	t.recomputeRemainingLocked()
	return true
}

func (t *LabyrinthTracker) parseSelectSkillLocked(body []byte) bool {
	r := newPktReader(body)
	floor := int(r.int32())
	isRefresh := r.bool()
	offerCnt := int(r.int32())
	if r.err != nil || offerCnt < 0 || offerCnt > 16 {
		return false
	}
	offers := make([]int, 0, offerCnt)
	for i := 0; i < offerCnt; i++ {
		bid := int(r.int32())
		_ = r.int32()
		_ = r.int32()
		_ = r.utf()
		if r.err != nil {
			return false
		}
		offers = append(offers, bid)
	}
	s1 := int(r.int32())
	s2 := int(r.int32())
	s3 := int(r.int32())
	if r.err != nil || s1 < 0 || s2 < 0 || s3 < 0 {
		return false
	}

	t.state.HasData = true
	t.state.HasBuffData = true
	t.state.InLabyrinth = true
	t.state.Selecting = true
	t.state.OfferBuffIDs = offers
	t.state.SelectedIndex = 0
	t.state.SelectedBuffID = 0
	t.selectionApplied = false

	t.state.SuitCounts = [3]int{s1, s2, s3}
	t.state.SuitCountSource = "server_select"
	t.state.PickedTotal = s1 + s2 + s3
	if floor > 0 && floor >= t.state.CurFloor {
		t.state.CurFloor = floor
	}
	t.state.ActiveSuitIDs = computeActiveSuitIDs(t.state.SuitCounts)
	t.recomputeRemainingLocked()

	if !isRefresh {
		t.state.AutoOpenSeq++
	}
	return true
}

func (t *LabyrinthTracker) parseSelectResultLocked(body []byte) bool {
	r := newPktReader(body)
	_ = r.int32() // field1
	_ = r.bool()  // field2
	_ = r.bool()  // field3
	selIdx := int(r.int32())
	if r.err != nil || selIdx <= 0 {
		return false
	}

	t.state.HasData = true
	t.state.SelectedIndex = selIdx
	if selIdx >= 1 && selIdx <= len(t.state.OfferBuffIDs) {
		chosenID := t.state.OfferBuffIDs[selIdx-1]
		t.state.SelectedBuffID = chosenID
		if !t.selectionApplied {
			t.selectionApplied = true
			t.applyPickedBuffLocked(chosenID)
		}
	}
	return true
}

func (t *LabyrinthTracker) applyPickedBuffLocked(buffID int) {
	spec, ok := t.catalogByID[buffID]
	if !ok || spec.SkillType != 1 {
		return
	}

	// Capture active suits BEFORE increment so we can apply exact synergy tier deltas if crossed.
	prevActive := make(map[int]bool, len(t.state.ActiveSuitIDs))
	for _, id := range t.state.ActiveSuitIDs {
		prevActive[id] = true
	}

	if spec.SuitID >= 1 && spec.SuitID <= 3 {
		t.state.SuitCounts[spec.SuitID-1]++
	}
	t.state.PickedTotal = t.state.SuitCounts[0] + t.state.SuitCounts[1] + t.state.SuitCounts[2]
	if t.state.PickedTotal > t.state.CurFloor {
		t.state.CurFloor = t.state.PickedTotal
	}
	if t.state.SingleCounts == nil {
		t.state.SingleCounts = make(map[int]int)
	}
	t.state.SingleCounts[buffID]++

	// Apply single buff delta to Totals.
	applySingleBuffDelta(&t.state.Totals, buffID)

	// Recompute active suit tiers and apply any newly unlocked synergy bonus delta.
	nextActiveList := computeActiveSuitIDs(t.state.SuitCounts)
	t.state.ActiveSuitIDs = nextActiveList
	for _, id := range nextActiveList {
		if !prevActive[id] {
			applySuitTierDelta(&t.state.Totals, id, t.blood25InTotals)
		}
	}
	t.recomputeRemainingLocked()
}

func (t *LabyrinthTracker) parseBuffDataLocked(body []byte) bool {
	r := newPktReader(body)
	var vals [22]int
	for i := 0; i < 22; i++ {
		vals[i] = int(r.int32())
	}
	suitCnt := int(r.int32())
	if r.err != nil || suitCnt < 0 || suitCnt > 64 {
		return false
	}
	suits := make([]int, 0, suitCnt)
	for i := 0; i < suitCnt; i++ {
		suits = append(suits, int(r.int32()))
	}
	if r.err != nil {
		return false
	}
	sort.Ints(suits)

	totals := LabyrinthTotals{
		AttackFlat:          vals[0],
		DefenceFlat:         vals[1],
		AgilityFlat:         vals[2],
		LuckFlat:            vals[3],
		AttackRate:          vals[4],
		DefenceRate:         vals[5],
		AgilityRate:         vals[6],
		LuckRate:            vals[7],
		ReduceDamageRate:    vals[8],
		DamageFlat:          vals[9],
		DamageRate:          vals[10],
		CritRate:            vals[11],
		CritDamage:          vals[12],
		ArmorFlat:           vals[13],
		ArmorRate:           vals[14],
		HPFlat:              vals[15],
		HPRate:              vals[16],
		TurnRecoverPermille: vals[17],
		VampirePermille:     vals[18],
		AddDamageRate:       vals[19],
		Extra20:             vals[20],
		Extra21:             vals[21],
	}

	t.state.HasData = true
	t.state.HasBuffData = true
	t.state.Totals = totals
	t.state.ActiveSuitIDs = suits

	singleCounts, suitCounts, exact, blood25Included := deduceCountsFromBuffData(totals, suits)
	t.blood25InTotals = blood25Included
	t.state.SingleCounts = singleCounts
	t.state.SuitCounts = suitCounts
	t.state.PickedTotal = suitCounts[0] + suitCounts[1] + suitCounts[2]
	if exact {
		t.state.SuitCountSource = "exact_deduced"
	} else {
		t.state.SuitCountSource = "estimated"
	}
	if t.state.PickedTotal > t.state.CurFloor {
		t.state.CurFloor = t.state.PickedTotal
	}
	t.recomputeRemainingLocked()
	t.state.AutoOpenSeq++
	return true
}

func (t *LabyrinthTracker) parseRankLocked(body []byte) bool {
	r := newPktReader(body)
	myRank := int(r.int32())
	myFloor := int(r.int32())
	if r.err != nil {
		return false
	}
	changed := false
	if !t.state.HasData {
		t.state.HasData = true
		changed = true
	}
	if myRank != t.state.MyRank {
		t.state.MyRank = myRank
		changed = true
	}
	if myFloor > 0 && t.state.CurFloor == 0 {
		t.state.CurFloor = myFloor
		t.recomputeRemainingLocked()
		changed = true
	}
	if myFloor > t.state.MaxFloor {
		t.state.MaxFloor = myFloor
		changed = true
	}
	return changed
}

func (t *LabyrinthTracker) recomputeRemainingLocked() {
	used := t.state.PickedTotal
	if !t.state.HasBuffData && t.state.CurFloor > used {
		used = t.state.CurFloor
	}
	rem := LabyrinthMaxPicks - used
	if rem < 0 {
		rem = 0
	}
	t.state.RemainingPicks = rem
}

// deduceCountsFromBuffData mathematically recovers exact per-buff pick counts and 3-suit totals
// from the server's S->C code=733 sub=11 totals + active suit skill IDs.
// Because all 16 single buffs in WarriorFamSkillList.xml map 1-to-1 to orthogonal stat fields,
// subtracting the active synergy tier bonuses yields exact non-negative integer counts with zero remainder.
func deduceCountsFromBuffData(totals LabyrinthTotals, activeSuitIDs []int) (singleCounts map[int]int, suitCounts [3]int, exact bool, blood25InTotals bool) {
	active := make(map[int]bool, len(activeSuitIDs))
	for _, id := range activeSuitIDs {
		active[id] = true
	}

	// Suit 1 (强体) synergy bonuses:
	// ID=29(10): Atk+25%, ID=30(15): ReduceDmg+20%, ID=31(20): Agi+25%, ID=32(25): Luk+25%, ID=33(30): Atk total +65%
	suitAtkRate := 0
	if active[33] {
		suitAtkRate = 65
	} else if active[29] {
		suitAtkRate = 25
	}
	suitReduceDmg := 0
	if active[30] {
		suitReduceDmg = 20
	}
	suitAgiRate := 0
	if active[31] {
		suitAgiRate = 25
	}
	suitLukRate := 0
	if active[32] {
		suitLukRate = 25
	}

	// Suit 2 (狂热) synergy bonuses:
	// ID=19(10): Dmg+225, ID=20(15): Crit+30%, ID=21(20): Dmg+25%, ID=22(25): CritDmg+40%, ID=23(30): Dmg total +50%
	suitDmgFlat := 0
	if active[19] {
		suitDmgFlat = 225
	}
	suitCritRate := 0
	if active[20] {
		suitCritRate = 30
	}
	suitDmgRate := 0
	if active[23] {
		suitDmgRate = 50
	} else if active[21] {
		suitDmgRate = 25
	}
	suitCritDmg := 0
	if active[22] {
		suitCritDmg = 40
	}

	// Suit 3 (血战) synergy bonuses:
	// ID=24(10): Vampire+1.5% (15 permille), ID=25(15): AddDmg+18%, ID=26(20): HP+40%,
	// ID=27(25)/28(30): battle-start -60% HP for +22% AddDmg (mod-3 residue cleanly detects whether +22% is folded into sub=11)
	suitVampire := 0
	if active[24] {
		suitVampire = 15
	}
	suitHPRate := 0
	if active[26] {
		suitHPRate = 40
	}
	suitAddDmg := 0
	if active[27] || active[28] {
		if totals.AddDamageRate >= 40 && (totals.AddDamageRate-40)%3 == 0 {
			suitAddDmg = 40
			blood25InTotals = true
		} else if totals.AddDamageRate >= 18 && (totals.AddDamageRate-18)%3 == 0 {
			suitAddDmg = 18
			blood25InTotals = false
		} else if totals.AddDamageRate >= 40 {
			suitAddDmg = 40
			blood25InTotals = true
		} else {
			suitAddDmg = 18
		}
	} else if active[25] {
		suitAddDmg = 18
	}

	singleCounts = make(map[int]int)
	exact = true
	record := func(buffID, suitIdx, totalVal, suitBonus, step int) {
		net := totalVal - suitBonus
		if net < 0 {
			exact = false
			return
		}
		if net%step != 0 {
			exact = false
		}
		cnt := net / step
		if cnt > 0 {
			singleCounts[buffID] = cnt
			suitCounts[suitIdx] += cnt
		}
	}

	// Suit 1: 强体 (index 0)
	record(1, 0, totals.AttackFlat, 0, 80)
	record(3, 0, totals.AgilityFlat, 0, 80)
	record(4, 0, totals.LuckFlat, 0, 80)
	record(5, 0, totals.AttackRate, suitAtkRate, 5)
	record(6, 0, totals.ReduceDamageRate, suitReduceDmg, 4)
	record(7, 0, totals.AgilityRate, suitAgiRate, 5)
	record(8, 0, totals.LuckRate, suitLukRate, 5)

	// Suit 2: 狂热 (index 1)
	record(9, 1, totals.DamageFlat, suitDmgFlat, 45)
	record(10, 1, totals.CritRate, suitCritRate, 6)
	record(11, 1, totals.DamageRate, suitDmgRate, 4)
	record(12, 1, totals.CritDamage, suitCritDmg, 8)

	// Suit 3: 血战 (index 2)
	record(13, 2, totals.AddDamageRate, suitAddDmg, 3)
	record(15, 2, totals.HPFlat, 0, 800)
	record(16, 2, totals.HPRate, suitHPRate, 8)
	record(17, 2, totals.TurnRecoverPermille, 0, 5)
	record(18, 2, totals.VampirePermille, suitVampire, 3)

	// Cross-check deduced suit counts against activeSuitIDs thresholds
	expectedActive := computeActiveSuitIDs(suitCounts)
	if len(expectedActive) != len(activeSuitIDs) {
		exact = false
	} else {
		for i := range expectedActive {
			if expectedActive[i] != activeSuitIDs[i] {
				exact = false
				break
			}
		}
	}

	if len(singleCounts) == 0 {
		singleCounts = nil
	}
	return singleCounts, suitCounts, exact, blood25InTotals
}

func computeActiveSuitIDs(suitCounts [3]int) []int {
	var out []int
	// Suit 2: 狂热 (19..23)
	for i, th := range []int{10, 15, 20, 25, 30} {
		if suitCounts[1] >= th {
			out = append(out, 19+i)
		}
	}
	// Suit 3: 血战 (24..28)
	for i, th := range []int{10, 15, 20, 25, 30} {
		if suitCounts[2] >= th {
			out = append(out, 24+i)
		}
	}
	// Suit 1: 强体 (29..33)
	for i, th := range []int{10, 15, 20, 25, 30} {
		if suitCounts[0] >= th {
			out = append(out, 29+i)
		}
	}
	sort.Ints(out)
	return out
}

func applySingleBuffDelta(tot *LabyrinthTotals, buffID int) {
	switch buffID {
	case 1:
		tot.AttackFlat += 80
	case 3:
		tot.AgilityFlat += 80
	case 4:
		tot.LuckFlat += 80
	case 5:
		tot.AttackRate += 5
	case 6:
		tot.ReduceDamageRate += 4
	case 7:
		tot.AgilityRate += 5
	case 8:
		tot.LuckRate += 5
	case 9:
		tot.DamageFlat += 45
	case 10:
		tot.CritRate += 6
	case 11:
		tot.DamageRate += 4
	case 12:
		tot.CritDamage += 8
	case 13:
		tot.AddDamageRate += 3
	case 15:
		tot.HPFlat += 800
	case 16:
		tot.HPRate += 8
	case 17:
		tot.TurnRecoverPermille += 5
	case 18:
		tot.VampirePermille += 3
	}
}

func applySuitTierDelta(tot *LabyrinthTotals, tierID int, blood25InTotals bool) {
	switch tierID {
	// 强体
	case 29:
		tot.AttackRate += 25
	case 30:
		tot.ReduceDamageRate += 20
	case 31:
		tot.AgilityRate += 25
	case 32:
		tot.LuckRate += 25
	case 33:
		tot.AttackRate += 40 // 25% -> 65%
	// 狂热
	case 19:
		tot.DamageFlat += 225
	case 20:
		tot.CritRate += 30
	case 21:
		tot.DamageRate += 25
	case 22:
		tot.CritDamage += 40
	case 23:
		tot.DamageRate += 25 // 25% -> 50%
	// 血战
	case 24:
		tot.VampirePermille += 15
	case 25:
		tot.AddDamageRate += 18
	case 26:
		tot.HPRate += 40
	case 27:
		if blood25InTotals {
			tot.AddDamageRate += 22
		}
	}
}
