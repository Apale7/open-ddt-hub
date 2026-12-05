package protocol

import "strings"

const (
	// DefaultUserAgent is the desktop browser User-Agent used for public HTTP requests.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

	// Channel7RoadClassic is the official 7road Classic DDTank (第七大道怀旧版/经典服) channel.
	Channel7RoadClassic = "7road_classic"
	// ChannelQQGameClassic is Tencent QQ Game Hall Classic DDTank (腾讯游戏大厅经典版, appid=10985).
	ChannelQQGameClassic = "qqgame_classic"
	// Channel4399Classic is 4399 Classic DDTank (4399弹弹堂怀旧版, game=ddts).
	Channel4399Classic = "4399_classic"

	// AuthModeBrowserLogin embeds an isolated WebView2 login/server-selection view and hands off to Flash 19.
	AuthModeBrowserLogin = "browser_login"

	// QQGameClassicEntryURL is the canonical verified QQ Game Hall entry URL for Classic DDTank (appid=10985).
	QQGameClassicEntryURL = "https://minigame.qq.com/plat/social_hall/app_frame/index_v4.html?appid=10985&hall=5.16.56082.0"

	// QQGameClassicServerKey is the canonical server_key for QQ Game Hall Classic groups.
	QQGameClassicServerKey = "qqgame_classic"
)

// ChannelOption describes a supported Classic DDTank distribution channel.
type ChannelOption struct {
	ID               string                `json:"id"`
	Name             string                `json:"name"`
	ShortName        string                `json:"short_name"`
	AuthMode         string                `json:"auth_mode"` // "browser_login" or extension modes
	EntryURL         string                `json:"entry_url,omitempty"`
	RequiresServer   bool                  `json:"requires_server"`
	DefaultServerKey string                `json:"default_server_key"`
	PasswordOptional bool                  `json:"password_optional"`
	EditionChannelMeta
	AccountLabel     string                `json:"account_label"`
	AccountHint      string                `json:"account_hint,omitempty"`
	PasswordHint     string                `json:"password_hint,omitempty"`
	Servers          []ClassicServerOption `json:"servers,omitempty"`
}

var registeredChannels = []ChannelOption{
	{
		ID:               Channel7RoadClassic,
		Name:             "第七大道经典服",
		ShortName:        "七道",
		AuthMode:         AuthModeBrowserLogin,
		RequiresServer:   true,
		DefaultServerKey: "classic_4",
		PasswordOptional: true,
		AccountLabel:     "用户名",
		AccountHint:      "输入第七大道官网账号",
		PasswordHint:     "选填：填密码将由本机加密保存并在官网登录页自动预填；留空支持扫码或手动登录",
	},
	{
		ID:               ChannelQQGameClassic,
		Name:             "QQ游戏大厅",
		ShortName:        "腾讯",
		AuthMode:         AuthModeBrowserLogin,
		EntryURL:         QQGameClassicEntryURL,
		RequiresServer:   false,
		DefaultServerKey: QQGameClassicServerKey,
		PasswordOptional: true,
		AccountLabel:     "QQ 号",
		AccountHint:      "输入 QQ 号或标识，用于区分多开账号",
		PasswordHint:     "留空支持扫码 / 快捷登录；填密码将由本机加密保存并在 QQ 登录页自动预填",
	},
	{
		ID:               Channel4399Classic,
		Name:             "4399怀旧版",
		ShortName:        "4399",
		AuthMode:         AuthModeBrowserLogin,
		RequiresServer:   true,
		DefaultServerKey: Default4399ClassicServerKey,
		PasswordOptional: true,
		AccountLabel:     "4399 账号",
		AccountHint:      "输入 4399 用户名 / 手机号，用于区分多开账号",
		PasswordHint:     "选填：填密码将由本机加密保存并在 4399 登录页自动预填；留空支持二维码 / 短信登录",
	},
}

// SupportedChannels returns the ordered list of currently enabled channels exposed to the UI,
// populated with each channel's live/cached server options.
func SupportedChannels() []ChannelOption {
	out := make([]ChannelOption, len(registeredChannels))
	for i, opt := range registeredChannels {
		if opt.RequiresServer {
			opt.Servers = ChannelServers(opt.ID)
		}
		if opt.ID == Channel4399Classic {
			opt.DefaultServerKey = Default4399ClassicKey()
		}
		out[i] = opt
	}
	return out
}

// ChannelServers returns the available server list for the given channel ID (non-blocking, uses memory cache + static fallback).
func ChannelServers(channelID string) []ClassicServerOption {
	switch NormalizeChannelID(channelID) {
	case Channel7RoadClassic:
		return MergedClassicServers()
	case Channel4399Classic:
		return Classic4399Servers()
	default:
		return nil
	}
}

// ResolveChannelServer validates and resolves a server selector within the specified channel.
func ResolveChannelServer(channelID, serverKey string) (ClassicServerOption, bool) {
	switch NormalizeChannelID(channelID) {
	case Channel7RoadClassic:
		return ResolveClassicServer(serverKey)
	case Channel4399Classic:
		return Resolve4399ClassicServer(serverKey)
	default:
		return ClassicServerOption{}, false
	}
}

// ResolveChannelEntryURL resolves the entry / launch URL for a (channel, serverKey) pair.
func ResolveChannelEntryURL(channelID, serverKey string) string {
	ch := NormalizeChannelID(channelID)
	switch ch {
	case Channel7RoadClassic:
		if srv, ok := ResolveClassicServer(serverKey); ok {
			return srv.PlayURL
		}
		if srv, ok := ResolveClassicServer("classic_4"); ok {
			return srv.PlayURL
		}
		return ""
	case ChannelQQGameClassic:
		return QQGameClassicEntryURL
	case Channel4399Classic:
		if srv, ok := Resolve4399ClassicServer(serverKey); ok && srv.PlayURL != "" {
			return srv.PlayURL
		}
		return Build4399ClassicEntryURL(Default4399ClassicServerID)
	default:
		if opt, ok := ResolveChannel(ch); ok {
			return opt.EntryURL
		}
		return ""
	}
}

// NormalizeChannelID canonicalizes an empty channel string to Channel7RoadClassic for backward compatibility.
// Unknown future channel IDs are preserved verbatim in lowercase rather than overwritten.
func NormalizeChannelID(raw string) string {
	ch := strings.ToLower(strings.TrimSpace(raw))
	if ch == "" {
		return Channel7RoadClassic
	}
	return ch
}

// ResolveChannel looks up channel metadata by ID (empty defaults to Channel7RoadClassic).
func ResolveChannel(channelID string) (ChannelOption, bool) {
	ch := NormalizeChannelID(channelID)
	for _, opt := range registeredChannels {
		if opt.ID == ch {
			if opt.RequiresServer {
				opt.Servers = ChannelServers(opt.ID)
			}
			if opt.ID == Channel4399Classic {
				opt.DefaultServerKey = Default4399ClassicKey()
			}
			return opt, true
		}
	}
	return ChannelOption{}, false
}

// ResolveChannelServerDisplay returns user-facing full and short server/channel labels
// for a (channel, serverKey) pair without resetting unknown future channels.
func ResolveChannelServerDisplay(channelID, serverKey string) (fullName, shortName string) {
	ch := NormalizeChannelID(channelID)
	switch ch {
	case Channel7RoadClassic:
		if srv, ok := ResolveClassicServer(serverKey); ok {
			return srv.Name, srv.ShortName
		}
		if s := strings.TrimSpace(serverKey); s != "" {
			return s, s
		}
		return "经典 4 区", "4区"
	case ChannelQQGameClassic:
		return "QQ游戏大厅", "腾讯"
	case Channel4399Classic:
		if srv, ok := Resolve4399ClassicServer(serverKey); ok {
			full := srv.Name
			if !strings.HasPrefix(full, "4399") {
				full = "4399 " + full
			}
			return full, srv.ShortName
		}
		if s := strings.TrimSpace(serverKey); s != "" {
			return "4399 " + s, "4399"
		}
		return "4399怀旧版", "4399"
	default:
		if s := strings.TrimSpace(serverKey); s != "" {
			return s, s
		}
		return ch, ch
	}
}
