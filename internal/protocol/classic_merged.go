package protocol

import "strings"

// ClassicServerOption represents one of the 3 merged 7road Classic DDTank server choices.
// Note: Official Classic servers 1, 2, and 3 are merged into the same realm and share server 1's endpoint.
type ClassicServerOption struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	ShortName  string `json:"short_name"`
	EndpointID string `json:"endpoint_id"`
	PlayURL    string `json:"play_url"`
}

var mergedClassicServers = []ClassicServerOption{
	{
		Key:        "classic_1_3",
		Name:       "经典 1~3 区",
		ShortName:  "1-3区",
		EndpointID: "4048",
		PlayURL:    "https://www.wan.com/game/play/id/4048.html",
	},
	{
		Key:        "classic_4",
		Name:       "经典 4 区",
		ShortName:  "4区",
		EndpointID: "11141",
		PlayURL:    "https://www.wan.com/game/play/id/11141.html",
	},
	{
		Key:        "classic_5",
		Name:       "经典 5 区",
		ShortName:  "5区",
		EndpointID: "11309",
		PlayURL:    "https://www.wan.com/game/play/id/11309.html",
	},
}

// MergedClassicServers returns the 3 canonical 7road Classic server entries (1~3 merged, 4, 5).
func MergedClassicServers() []ClassicServerOption {
	out := make([]ClassicServerOption, len(mergedClassicServers))
	copy(out, mergedClassicServers)
	return out
}

// ResolveClassicServer maps a server key, official play ID (including legacy 2/3 IDs),
// or short name to one of the 3 canonical ClassicServerOption values.
func ResolveClassicServer(selector string) (ClassicServerOption, bool) {
	q := strings.ToLower(strings.TrimSpace(selector))
	switch q {
	case "classic_1_3", "1-3", "1~3", "1-3区", "经典1~3区", "经典 1~3 区", "1", "1区", "4048", "6659", "8665":
		return mergedClassicServers[0], true
	case "classic_4", "4", "4区", "经典4区", "经典 4 区", "11141":
		return mergedClassicServers[1], true
	case "classic_5", "5", "5区", "经典5区", "经典 5 区", "11309":
		return mergedClassicServers[2], true
	}
	for _, s := range mergedClassicServers {
		if strings.EqualFold(s.Key, q) || strings.EqualFold(s.Name, q) || strings.EqualFold(s.EndpointID, q) {
			return s, true
		}
	}
	return ClassicServerOption{}, false
}
