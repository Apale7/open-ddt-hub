# DDT Hub 本地插件只读 API v1 开发者文档

本文档描述 **DDT Hub / Open DDT Hub** 正式公开的本机只读 HTTP API（`v1`）。标准版、主播版与开源版共享同一份公开接口契约。

该接口面向本机独立运行的第三方小工具（例如多账号看板、角色资料卡、资产汇总、秘境进度统计、状态提醒等），采用纯 `HTTP GET + JSON` 轮询模式，不提供任何游戏控制、发包或设置修改能力。

---

## 1. 如何开启与关闭

本地插件只读 API **默认关闭**（关闭时不监听端口、不生成发现文件、零额外开销）。

1. 打开 DDT Hub / Open DDT Hub 主界面，点击进入 **「设置 → 存储与维护」**。
2. 找到 **「本地插件只读 API (v1)」** 卡片，勾选开启开关即可立即生效（无需重启）。
3. 开启后界面会显示当前的监听地址与发现文件路径；可随时点击：
   - **复制发现路径**：复制 `plugin_api.json` 的完整本机路径；
   - **重置访问令牌**：立即作废旧令牌并原子写入新令牌，用于撤销已接入插件的访问权限；
   - **取消勾选开关**：立即关闭监听端口并删除 `plugin_api.json`。

---

## 2. 服务发现与身份认证

### 2.1 发现文件位置

接口启用期间，程序会在当前数据目录原子写入 `plugin_api.json`（文件权限仅当前用户可读写；程序正常退出或用户关闭开关时自动删除）：

| 运行模式 | 发现文件路径 |
| :--- | :--- |
| 标准模式（默认） | `%AppData%\ddt-hub\plugin_api.json` |
| 自定义数据目录 | 先读取 `%AppData%\ddt-hub\data_dir.json` 中的 `data_dir` 字段，再定位 `<data_dir>\plugin_api.json` |
| 便携模式 | 与可执行文件同级的 `ddthub-data\plugin_api.json` |

### 2.2 `plugin_api.json` 结构

```json
{
  "schema_version": 1,
  "api_version": "v1",
  "app_name": "Open DDT Hub",
  "app_version": "1.7.0",
  "edition": "oss",
  "pid": 12345,
  "base_url": "http://127.0.0.1:54321",
  "api_prefix": "/api/v1",
  "token": "64位十六进制随机只读令牌",
  "started_at": "2026-12-14T15:00:00Z"
}
```

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `schema_version` | `integer` | 发现文件格式版本，当前固定为 `1` |
| `api_version` | `string` | API 主版本标识，当前为 `"v1"` |
| `app_name` | `string` | 应用名称（`"DDT Hub"` 或 `"Open DDT Hub"`） |
| `app_version` | `string` | 客户端语义化版本号 |
| `edition` | `string` | 发行类型：`"standard"`、`"streamer"` 或 `"oss"` |
| `pid` | `integer` | 当前主进程 PID（可用于辅助判断旧发现文件是否已失效） |
| `base_url` | `string` | 本机监听地址，固定绑定 `127.0.0.1` 随机端口（如 `"http://127.0.0.1:54321"`） |
| `api_prefix` | `string` | 接口路径前缀，当前固定为 `"/api/v1"` |
| `token` | `string` | 本次运行生效的独立只读 Bearer 令牌（重启或用户重置令牌后会变化） |
| `started_at` | `string` | 服务启动时间（RFC 3339 UTC） |

### 2.3 鉴权与请求约束

- **监听范围**：仅监听 `127.0.0.1`，不对外网或局域网暴露。
- **HTTP 方法**：所有端点仅允许 `GET`，其他方法返回 `405 Method Not Allowed`。
- **认证请求头**：每个请求都必须携带：
  ```http
  Authorization: Bearer <token>
  ```
- **禁止浏览器跨域调用**：不返回 CORS 响应头；若请求携带非空 `Origin` 请求头，服务端将直接返回 `403 Forbidden`。
- **响应头**：所有响应均携带 `Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store` 与 `X-DDTHub-API-Version: v1`。
- **访问隔离**：该只读令牌仅能访问 `/api/v1/*`，无法调用桌面工作台自身或其他内部能力。

---

## 3. 接口总览

| 方法与路径 | 用途 | 适用场景 |
| :--- | :--- | :--- |
| `GET /api/v1/info` | 查询应用版本、API 版本与可用能力 | 启动握手、能力探测、检查连接是否有效 |
| `GET /api/v1/sessions` | 获取当前所有运行中账号会话的概览列表 | 多账号状态看板、快速巡检 |
| `GET /api/v1/sessions/{session_id}/profile` | 按需获取单个会话的角色资料、货币快照与邮件计数摘要 | 角色资料卡、资产汇总统计 |
| `GET /api/v1/sessions/{session_id}/labyrinth` | 按需获取单个会话的勇士秘境进度与属性统计 | 秘境冲层统计、羁绊套组面板 |

> **路径参数编码**：`{session_id}` 为 `GET /api/v1/sessions` 返回的临时会话 ID，拼接 URL 时建议执行 URL 编码。

---

## 4. 接口详解与字段契约

### 4.1 `GET /api/v1/info`

返回当前运行实例的版本、API 版本、推荐轮询间隔与支持的能力清单。

**返回示例（`200 OK`）**

```json
{
  "api_version": "v1",
  "app_name": "Open DDT Hub",
  "app_version": "1.7.0",
  "edition": "oss",
  "pid": 12345,
  "read_only": true,
  "started_at": "2026-12-14T15:00:00Z",
  "recommended_poll_interval_ms": 2000,
  "capabilities": [
    "sessions",
    "profile",
    "assets",
    "room_summary",
    "labyrinth_summary",
    "mail_summary"
  ],
  "endpoints": [
    "/api/v1/info",
    "/api/v1/sessions",
    "/api/v1/sessions/{session_id}/profile",
    "/api/v1/sessions/{session_id}/labyrinth"
  ]
}
```

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `api_version` | `string` | 固定为 `"v1"` |
| `app_name` | `string` | 应用名称 |
| `app_version` | `string` | 客户端版本号 |
| `edition` | `string` | `"standard"` / `"streamer"` / `"oss"` |
| `pid` | `integer` | 主进程 PID |
| `read_only` | `boolean` | 恒为 `true` |
| `started_at` | `string` | 插件 API 启动时间（RFC 3339 UTC） |
| `recommended_poll_interval_ms` | `integer` | 建议轮询间隔，单位毫秒（当前为 `2000`） |
| `capabilities` | `string[]` | 当前版本已支持的数据能力标识列表 |
| `endpoints` | `string[]` | 当前版本提供的公开端点模板列表 |

---

### 4.2 `GET /api/v1/sessions`

返回当前全部运行中的账号会话概览。已关闭、退出或异常中断的会话不会出现在列表中。

**返回示例（`200 OK`）**

```json
{
  "api_version": "v1",
  "state_revision": 18,
  "updated_at": "2026-12-14T15:05:10Z",
  "active_session_id": "sess_a1b2c3d4e5",
  "session_count": 2,
  "sessions": [
    {
      "session_id": "sess_a1b2c3d4e5",
      "active": true,
      "channel": "7road_classic",
      "server_key": "classic_4",
      "server_name": "经典 4 区",
      "server_short": "4区",
      "status": "in_room",
      "role_id": "42680",
      "role_nick": "经典弹友",
      "grade": 45,
      "fight_power": 18888,
      "channel_no": 1,
      "channel_name": "第一频道",
      "room": {
        "room_no": 102,
        "room_type": 4,
        "mode": "pve",
        "dungeon_name": "啵咕王城",
        "difficulty": "困难",
        "started": false
      },
      "data_status": {
        "profile": "ready",
        "room": "ready",
        "labyrinth": "pending",
        "mail": "ready"
      },
      "updated_at": "2026-12-14T15:05:10Z"
    },
    {
      "session_id": "sess_f6e7d8c9b0",
      "active": false,
      "channel": "qqgame_classic",
      "server_key": "qqgame_classic",
      "server_name": "QQ游戏经典服",
      "server_short": "QQ",
      "status": "connecting",
      "role_id": "",
      "role_nick": "",
      "grade": null,
      "fight_power": null,
      "channel_no": null,
      "channel_name": "",
      "room": null,
      "data_status": {
        "profile": "pending",
        "room": "pending",
        "labyrinth": "pending",
        "mail": "pending"
      },
      "updated_at": "2026-12-14T15:05:08Z"
    }
  ]
}
```

**顶层字段**

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `api_version` | `string` | 固定为 `"v1"` |
| `state_revision` | `integer` | 单调递增的公共状态版本号；若两次轮询该值未变化，说明所有会话概览均无变更 |
| `updated_at` | `string` | 最近一次公共状态变更时间（RFC 3339 UTC） |
| `active_session_id` | `string` | 当前工作台聚焦的会话 ID；无聚焦运行会话时为空字符串 `""` |
| `session_count` | `integer` | `sessions` 数组长度 |
| `sessions` | `object[]` | 运行中会话列表；无在线账号时恒为空数组 `[]`（绝不为 `null`） |

**`sessions[]` 单项字段**

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `session_id` | `string` | 临时运行期会话 ID，账号重启或重登后会重新生成，请勿作为永久账号主键 |
| `active` | `boolean` | 该会话是否为当前工作台焦点窗口 |
| `channel` | `string` | 登录渠道标识，例如 `"7road_classic"`、`"qqgame_classic"`、`"4399_classic"` |
| `server_key` | `string` | 区服稳定标识，例如 `"classic_1_3"`、`"classic_4"`、`"classic_5"`、`"qqgame_classic"`、`"4399_s1"` |
| `server_name` | `string` | 区服展示名称 |
| `server_short` | `string` | 区服简称 |
| `status` | `string` | 粗粒度状态枚举（见下方枚举表） |
| `role_id` | `string` | 角色数字 ID 字符串；本次会话尚未采集到角色资料时为 `""` |
| `role_nick` | `string` | 角色昵称；尚未采集时为 `""` |
| `grade` | `integer \| null` | 角色等级；尚未采集时为 `null`，避免与真实数值混淆 |
| `fight_power` | `integer \| null` | 角色战斗力；尚未采集时为 `null` |
| `channel_no` | `integer \| null` | 游戏内频道编号（1 起始）；未知或未入频道时为 `null` |
| `channel_name` | `string` | 游戏内频道名称（如 `"第一频道"`）；未知时为 `""` |
| `room` | `object \| null` | 当前房间摘要；不在房间或房间状态尚未就绪时为 `null` |
| `data_status` | `object` | 各数据域采集就绪状态（`profile` / `room` / `labyrinth` / `mail`，取值为 `"pending"` 或 `"ready"`） |
| `updated_at` | `string \| null` | 该会话最近一次公共状态更新时间（RFC 3339 UTC） |

**`status` 枚举值**

| 值 | 含义 |
| :--- | :--- |
| `"connecting"` | 正在登录页认证、解析进服参数或加载游戏客户端 |
| `"online"` | 已在线并建立游戏协议连接，当前处于主城/非房间状态 |
| `"in_room"` | 已在线且当前处于游戏房间内（未进入战斗） |
| `"in_battle"` | 已在线且当前处于战斗中 |
| `"unknown"` | 窗口已启动，但游戏 TCP 连接尚未就绪或已断开，暂无法确认房间/战斗状态 |

**`room` 字段（非 `null` 时）**

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `room_no` | `integer` | 房间号 |
| `room_type` | `integer` | 游戏协议原始房间类型编号（如 `4` = 副本，`37` = 勇士秘境） |
| `mode` | `string` | 归类模式：`"pve"`（副本）、`"labyrinth"`（秘境）、`"pvp"`（竞技/自由）、`"other"`（其他） |
| `dungeon_name` | `string` | 副本名称（如 `"啵咕王城"`、`"黑暗堡垒"`）；未选择或非副本时为 `""` |
| `difficulty` | `string` | 副本难度：`"简单"`、`"普通"`、`"困难"`、`"英雄"` 或 `""` |
| `started` | `boolean` | 房间是否处于已开始/匹配状态 |

---

### 4.3 `GET /api/v1/sessions/{session_id}/profile`

按需获取单个会话的角色资料快照、货币资产与邮件计数摘要。

**返回示例（已就绪，`200 OK`）**

```json
{
  "api_version": "v1",
  "session_id": "sess_a1b2c3d4e5",
  "status": "ready",
  "source": "login_snapshot",
  "captured_at": "2026-12-14T15:01:02Z",
  "profile": {
    "role_id": "42680",
    "nickname": "经典弹友",
    "grade": 45,
    "fight_power": 18888,
    "exp": 1234567,
    "vip_level": 6,
    "attributes": {
      "attack": 620,
      "defence": 580,
      "agility": 540,
      "luck": 510,
      "hp": 21500
    },
    "assets": {
      "gold": 999999,
      "money": 1234,
      "gift_token": 567
    },
    "guild": {
      "id": 88,
      "name": "测试公会"
    },
    "combat_record": {
      "wins": 120,
      "total": 200
    }
  },
  "mail_summary": {
    "status": "ready",
    "captured_at": "2026-12-14T15:01:05Z",
    "total": 12,
    "unread": 3,
    "with_attachments": 2,
    "has_new_notify": false
  }
}
```

**返回示例（尚未采集，`200 OK`）**

```json
{
  "api_version": "v1",
  "session_id": "sess_f6e7d8c9b0",
  "status": "pending",
  "source": "login_snapshot",
  "captured_at": null,
  "profile": null,
  "mail_summary": {
    "status": "pending",
    "captured_at": null,
    "total": null,
    "unread": null,
    "with_attachments": null,
    "has_new_notify": false
  }
}
```

**字段说明**

| 字段 | 类型 | 单位 / 说明 |
| :--- | :--- | :--- |
| `status` | `string` | `"pending"`（尚未采集）或 `"ready"`（已采集） |
| `source` | `string` | 当前固定为 `"login_snapshot"`，表示被动采集自本次登录/重载阶段的角色资料响应 |
| `captured_at` | `string \| null` | 角色资料采集时间（RFC 3339 UTC） |
| `profile.role_id` | `string` | 角色 ID |
| `profile.nickname` | `string` | 角色昵称 |
| `profile.grade` | `integer` | 角色等级 |
| `profile.fight_power` | `integer` | 角色战斗力 |
| `profile.exp` | `integer` | 角色经验值（GP） |
| `profile.vip_level` | `integer` | VIP 等级（`0` 表示非 VIP / 0 级） |
| `profile.attributes` | `object` | 角色基础五维：`attack`（攻击）、`defence`（防御）、`agility`（敏捷）、`luck`（幸运）、`hp`（生命值） |
| `profile.assets` | `object` | 登录快照货币：`gold`（金币）、`money`（点券）、`gift_token`（礼金） |
| `profile.guild` | `object` | 公会信息：`id`（公会 ID，无公会时为 `0`）、`name`（公会名，无公会时为 `""`） |
| `profile.combat_record` | `object` | 历史战绩统计：`wins`（胜场）、`total`（总场次） |
| `mail_summary.status` | `string` | `"pending"`（尚未观测到邮箱列表加载）或 `"ready"` |
| `mail_summary.captured_at` | `string \| null` | 最近一次邮箱列表被动采集时间（RFC 3339 UTC） |
| `mail_summary.total` | `integer \| null` | 邮件总数；未采集时为 `null` |
| `mail_summary.unread` | `integer \| null` | 未读邮件数；未采集时为 `null` |
| `mail_summary.with_attachments` | `integer \| null` | 包含金币、点券或物品附件的邮件数；未采集时为 `null` |
| `mail_summary.has_new_notify` | `boolean` | 采集后是否收到新的游戏内新邮件提示（游戏内重新打开邮箱刷新后归 `false`） |

---

### 4.4 `GET /api/v1/sessions/{session_id}/labyrinth`

按需获取单个会话的 **勇士秘境（60 层）** 进度、三系羁绊套组与累计属性统计。

**返回示例（已就绪，`200 OK`）**

```json
{
  "api_version": "v1",
  "session_id": "sess_a1b2c3d4e5",
  "status": "ready",
  "updated_at": "2026-12-14T15:04:30Z",
  "labyrinth": {
    "in_labyrinth": true,
    "cur_floor": 25,
    "max_floor": 60,
    "max_floor_turn_count": 112,
    "fight_count": 1,
    "continue_used": 0,
    "my_rank": 15,
    "suit_counts": {
      "strong_body": 10,
      "frenzy": 10,
      "blood_battle": 5
    },
    "picked_total": 25,
    "remaining_picks": 34,
    "active_suit_ids": [19, 29],
    "has_buff_data": true,
    "totals": {
      "attack_flat": 160,
      "defence_flat": 0,
      "agility_flat": 80,
      "luck_flat": 80,
      "attack_rate": 35,
      "defence_rate": 0,
      "agility_rate": 10,
      "luck_rate": 5,
      "reduce_damage_rate": 8,
      "damage_flat": 270,
      "damage_rate": 12,
      "crit_rate": 12,
      "crit_damage": 16,
      "armor_flat": 0,
      "armor_rate": 0,
      "hp_flat": 800,
      "hp_rate": 8,
      "turn_recover_permille": 5,
      "vampire_permille": 6,
      "add_damage_rate": 3
    }
  }
}
```

**字段与单位说明**

| 字段 | 类型 | 单位 / 说明 |
| :--- | :--- | :--- |
| `status` | `string` | `"pending"`（本次会话尚未打开或进入秘境）或 `"ready"` |
| `updated_at` | `string \| null` | 最近一次秘境状态更新时间（RFC 3339 UTC） |
| `labyrinth.in_labyrinth` | `boolean` | 当前是否处于秘境挑战中 |
| `labyrinth.cur_floor` | `integer` | 当前层数（`0..60`） |
| `labyrinth.max_floor` | `integer` | 历史/本周最高层数（`0..60`） |
| `labyrinth.max_floor_turn_count` | `integer` | 最高层对应总回合数 |
| `labyrinth.fight_count` | `integer` | 已挑战次数 |
| `labyrinth.continue_used` | `integer` | 已使用续关次数 |
| `labyrinth.my_rank` | `integer \| null` | 当前秘境排行榜名次；尚未查看排行榜或无名次时为 `null` |
| `labyrinth.suit_counts` | `object` | 三系已选次数：`strong_body`（强体）、`frenzy`（狂热）、`blood_battle`（血战） |
| `labyrinth.picked_total` | `integer` | 已选增益总次数 |
| `labyrinth.remaining_picks` | `integer` | 距离 60 层通关剩余可选增益次数（总上限 `59` 次） |
| `labyrinth.active_suit_ids` | `integer[]` | 已激活的羁绊档位 ID 列表（无激活时恒为 `[]`） |
| `labyrinth.has_buff_data` | `boolean` | 是否已采集到累计属性加成数据 |
| `labyrinth.totals` | `object \| null` | 累计属性加成（`has_buff_data` 为 `false` 时为 `null`）：`*_flat` 为固定数值、`*_rate` / `crit_rate` / `crit_damage` 为百分比整数（如 `35` 表示 `+35%`）、`turn_recover_permille` 与 `vampire_permille` 为千分比整数（如 `5` 表示 `0.5%`，`6` 表示 `0.6%`） |

---

## 5. 数据刷新、就绪状态与会话生命周期

- **纯被动内存观测**：调用公共 API **不会**向游戏服务器发起任何额外 HTTP/TCP 请求，也不会抓帧或干扰游戏进程。
- **区分未就绪与真实零值**：
  - 尚未采集的数据一律返回 `status: "pending"`，对应的对象或数值字段为 `null`；
  - 已采集的真实零值（如 `gold: 0`、`vip_level: 0`、`unread: 0`）按真实数字返回；
  - 空列表一律返回 `[]`，不返回 `null`。
- **数据鲜度说明**：
  - `profile`（含等级、战力、五维、金币/点券/礼金、公会、战绩）采集自登录或刷新时的游戏响应（`source: "login_snapshot"`），用于展示和统计，并非实时逐帧同步货币变动；
  - `mail_summary` 在游戏客户端自动拉取或用户打开邮箱时更新，收到新邮件时会先将 `has_new_notify` 置为 `true`；
  - `room` 与 `labyrinth` 随游戏内进入/离开房间、进入/退出战斗、打开/推进秘境实时更新。
- **会话失效与清理**：
  - 账号退出、窗口关闭或异常中断时，对应会话立即从 `/api/v1/sessions` 移除，查询其子资源返回 `404 session_not_found`；
  - 游戏内刷新重载或同会话切换角色时，旧角色的资料、房间、秘境与邮件数据会立即作废并回到 `pending` 状态，等待新角色数据就绪；
  - 游戏 TCP 连接断开时，`status` 立即切换为 `"unknown"`，`data_status.room` 回到 `"pending"`，`room` 置为 `null`。

---

## 6. 错误处理

所有非 `2xx` 响应均返回统一 JSON 结构：

```json
{
  "api_version": "v1",
  "error": {
    "code": "session_not_found",
    "message": "session does not exist or has ended"
  }
}
```

| HTTP 状态码 | `error.code` | 常见原因与建议处理 |
| :--- | :--- | :--- |
| `401` | `unauthorized` | 缺少或无效的 `Authorization: Bearer` 令牌（例如用户重置了令牌或重启了 DDT Hub）；请重新读取 `plugin_api.json` |
| `403` | `forbidden_origin` | 请求携带了浏览器 `Origin` 头；请在独立本地进程中直接访问，勿从网页脚本跨域调用 |
| `404` | `session_not_found` | 指定的 `session_id` 不存在或已结束；请重新拉取 `GET /api/v1/sessions` 刷新会话列表 |
| `404` | `not_found` | 请求了不存在的接口路径 |
| `405` | `method_not_allowed` | 使用了非 `GET` 方法（本 API 严格只读） |
| 连接失败 / 超时 | — | DDT Hub 已退出或用户关闭了插件 API；请退避等待并定期重新检测 `plugin_api.json` |

---

## 7. 推荐轮询频率与性能建议

- 推荐按 `/api/v1/info` 返回的 `recommended_poll_interval_ms`（默认 **2000 ms**）轮询 `GET /api/v1/sessions`；一般看板工具保持 **1~3 秒**间隔即可，无需高频刷接口。
- 利用 `/api/v1/sessions` 返回的 `state_revision` 与每个会话的 `data_status`：
  - `state_revision` 未变化时跳过无意义的 UI 重绘与子接口重复拉取；
  - 仅在 `data_status.profile == "ready"` 或会话更新后按需调用 `/profile`；
  - 仅在 `data_status.labyrinth == "ready"` 或页面需要展示秘境面板时按需调用 `/labyrinth`。
- 遇连接拒绝或 `401` 时，不要紧密死循环重试，建议采用 2~5 秒退避并重新读取 `plugin_api.json`。

---

## 8. 向后兼容规则与明确边界

### 8.1 版本与兼容承诺

- `v1` 周期内**只增不减**：可能向已有对象新增可选字段或新增端点，**不会**删除已有字段或变更已有字段的类型、含义与单位。
- 插件解析 JSON 时请忽略未知字段，并在遇到 `null` 或未知枚举字符串时做兜底展示。
- 若未来需要破坏性变更，将启用新的主版本路径（如 `/api/v2`）并提供迁移说明。
- 本兼容性承诺仅覆盖本文档列出的 `/api/v1/*` 公共契约，不对任何未公开接口或程序内部实现承担兼容责任。

### 8.2 不公开的数据与当前限制

出于隐私保护、安全性与定位边界考虑，公共只读 API **明确不提供**：

- 登录账号名、密码、二级密码、Cookie 或游戏会话凭据；
- 原始 TCP/HTTP 数据流、完整内部协议快照或主动代查游戏服务器能力；
- 实时战斗决策信息（回合倒计时、出手时机、风力、战斗单位坐标、实时血量/怒气、翻牌结算细分）；
- 窗口句柄（HWND）、屏幕坐标、游戏操作控制或工作台设置修改能力；
- 聊天消息原文、邮件标题与发件人等隐私内容。

**当前版本（v1）暂未提供的展示项**：背包数量汇总与穿戴装备详情目前暂未开放，后续仅在具备稳定、三版一致的可靠被动数据源时再按需增量扩展。

---

## 9. 最小可运行 Python 示例

仓库内置了零第三方依赖的最小多账号看板示例：[examples/plugin-api-v1/dashboard.py](../examples/plugin-api-v1/dashboard.py)（需 Python 3.8+）。

```powershell
# 实时轮询显示多账号看板（Ctrl+C 退出）
python examples/plugin-api-v1/dashboard.py

# 仅拉取并打印一次当前快照
python examples/plugin-api-v1/dashboard.py --once

# 便携模式或自定义路径时可手动指定 plugin_api.json
python examples/plugin-api-v1/dashboard.py --discovery D:\DDTHub\ddthub-data\plugin_api.json
```
