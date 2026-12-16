#!/usr/bin/env python3
"""DDT Hub 本地插件只读 API v1 最小多账号看板示例（零第三方依赖，Python 3.8+）。

用法:
  python examples/plugin-api-v1/dashboard.py
  python examples/plugin-api-v1/dashboard.py --once
  python examples/plugin-api-v1/dashboard.py --discovery path/to/plugin_api.json
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, Dict, Optional, Tuple

STATUS_LABELS = {
    "connecting": "连接中",
    "online": "在线",
    "in_room": "房间中",
    "in_battle": "战斗中",
    "unknown": "未知",
}


def resolve_discovery_path(explicit_path: str = "") -> Path:
    """按优先级解析 plugin_api.json 路径：显式参数 -> data_dir.json 指针 -> 默认 AppData 目录。"""
    if explicit_path:
        return Path(explicit_path).expanduser()

    appdata = os.environ.get("APPDATA", "")
    default_dir = Path(appdata) / "ddt-hub" if appdata else Path.home() / "ddt-hub"

    pointer = default_dir / "data_dir.json"
    if pointer.is_file():
        try:
            ptr_data = json.loads(pointer.read_text(encoding="utf-8"))
            custom_dir = str(ptr_data.get("data_dir", "")).strip()
            if custom_dir:
                return Path(custom_dir) / "plugin_api.json"
        except (OSError, ValueError):
            pass

    return default_dir / "plugin_api.json"


def load_discovery(path: Path) -> Dict[str, Any]:
    raw = path.read_text(encoding="utf-8")
    data = json.loads(raw)
    if not isinstance(data, dict) or not data.get("base_url") or not data.get("token"):
        raise ValueError("发现文件缺少 base_url 或 token 字段")
    return data


def api_get(base_url: str, token: str, path: str, timeout: float = 3.0) -> Tuple[int, Dict[str, Any]]:
    url = base_url.rstrip("/") + path
    req = urllib.request.Request(
        url,
        method="GET",
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/json",
        },
    )
    # 明确绕过系统 HTTP 代理直连 127.0.0.1
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=timeout) as resp:
            body = json.loads(resp.read().decode("utf-8"))
            return resp.status, body
    except urllib.error.HTTPError as exc:
        raw_err = exc.read().decode("utf-8", errors="replace")
        try:
            err_body = json.loads(raw_err)
        except ValueError:
            err_body = {"error": {"code": f"http_{exc.code}", "message": raw_err}}
        return exc.code, err_body


def format_room(room: Optional[Dict[str, Any]]) -> str:
    if not room:
        return "-"
    parts = [f"#{room.get('room_no', 0)}"]
    if room.get("dungeon_name"):
        parts.append(str(room["dungeon_name"]))
    if room.get("difficulty"):
        parts.append(str(room["difficulty"]))
    if room.get("mode") == "labyrinth" and not room.get("dungeon_name"):
        parts.append("勇士秘境")
    if room.get("started"):
        parts.append("进行中")
    return " ".join(parts)


def render_dashboard(
    info: Dict[str, Any],
    sessions_resp: Dict[str, Any],
    profiles: Dict[str, Dict[str, Any]],
    labyrinths: Dict[str, Dict[str, Any]],
) -> str:
    lines = [
        f"=== {info.get('app_name', 'DDT Hub')} v{info.get('app_version', '?')} "
        f"({info.get('edition', '?')}) · Plugin API {info.get('api_version', 'v1')} ===",
        f"在线会话: {sessions_resp.get('session_count', 0)} | "
        f"版本修订: {sessions_resp.get('state_revision', 0)} | "
        f"更新时间: {sessions_resp.get('updated_at', '-')}",
        "",
    ]
    sessions = sessions_resp.get("sessions") or []
    if not sessions:
        lines.append("当前没有运行中的游戏账号会话。")
        return "\n".join(lines)

    total_gold = 0
    total_money = 0
    total_gift = 0
    asset_accounts = 0

    for s in sessions:
        sid = str(s.get("session_id", ""))
        star = "*" if s.get("active") else " "
        nick = s.get("role_nick") or "(等待角色资料)"
        status_cn = STATUS_LABELS.get(str(s.get("status", "")), str(s.get("status", "未知")))
        grade = f"Lv.{s['grade']}" if s.get("grade") is not None else "Lv.-"
        fp = f"战力:{s['fight_power']}" if s.get("fight_power") is not None else "战力:-"
        ch = s.get("channel_name") or (f"频道{s['channel_no']}" if s.get("channel_no") else "-")
        room_str = format_room(s.get("room"))

        lines.append(
            f"[{star}] {nick} | {s.get('server_short') or s.get('server_name', '-')} | "
            f"{status_cn} | {grade} | {fp} | {ch} | 房间: {room_str}"
        )

        prof_wrap = profiles.get(sid)
        if prof_wrap and prof_wrap.get("status") == "ready" and prof_wrap.get("profile"):
            p = prof_wrap["profile"]
            assets = p.get("assets") or {}
            attrs = p.get("attributes") or {}
            mail = prof_wrap.get("mail_summary") or {}
            gold = int(assets.get("gold", 0))
            money = int(assets.get("money", 0))
            gift = int(assets.get("gift_token", 0))
            total_gold += gold
            total_money += money
            total_gift += gift
            asset_accounts += 1

            mail_text = "邮件:等待采集"
            if mail.get("status") == "ready":
                mail_text = (
                    f"邮件:{mail.get('total', 0)} "
                    f"(未读:{mail.get('unread', 0)}, 附件:{mail.get('with_attachments', 0)})"
                )
                if mail.get("has_new_notify"):
                    mail_text += " [有新邮件]"

            lines.append(
                f"    属性: 攻{attrs.get('attack', 0)} 防{attrs.get('defence', 0)} "
                f"敏{attrs.get('agility', 0)} 幸{attrs.get('luck', 0)} 血{attrs.get('hp', 0)} | "
                f"资产(登录快照): 金币{gold} 点券{money} 礼金{gift} | {mail_text}"
            )

        lab_wrap = labyrinths.get(sid)
        if lab_wrap and lab_wrap.get("status") == "ready" and lab_wrap.get("labyrinth"):
            lab = lab_wrap["labyrinth"]
            suits = lab.get("suit_counts") or {}
            rank_str = f"第{lab['my_rank']}名" if lab.get("my_rank") is not None else "未上榜"
            lines.append(
                f"    秘境: 当前{lab.get('cur_floor', 0)}层 / 最高{lab.get('max_floor', 0)}层 | "
                f"套组 强体{suits.get('strong_body', 0)} 狂热{suits.get('frenzy', 0)} 血战{suits.get('blood_battle', 0)} | "
                f"剩余可选:{lab.get('remaining_picks', 0)} | 排名:{rank_str}"
            )

    if asset_accounts > 0:
        lines.append("")
        lines.append(
            f"汇总（{asset_accounts} 个已就绪账号登录快照）: "
            f"金币={total_gold}  点券={total_money}  礼金={total_gift}"
        )
    return "\n".join(lines)


def poll_once(base_url: str, token: str, api_prefix: str) -> Tuple[bool, int, str]:
    """执行一次完整采集；返回 (成功, 建议轮询毫秒数, 渲染文本或错误描述)。"""
    status, info = api_get(base_url, token, f"{api_prefix}/info")
    if status != 200:
        err = (info.get("error") or {}).get("code", f"http_{status}")
        return False, 2000, f"读取 /info 失败 ({status} {err})"

    poll_ms = int(info.get("recommended_poll_interval_ms") or 2000)
    status, sess_resp = api_get(base_url, token, f"{api_prefix}/sessions")
    if status != 200:
        err = (sess_resp.get("error") or {}).get("code", f"http_{status}")
        return False, poll_ms, f"读取 /sessions 失败 ({status} {err})"

    profiles: Dict[str, Dict[str, Any]] = {}
    labyrinths: Dict[str, Dict[str, Any]] = {}

    for s in sess_resp.get("sessions") or []:
        sid = str(s.get("session_id", ""))
        if not sid:
            continue
        ds = s.get("data_status") or {}
        esc_id = urllib.parse.quote(sid, safe="")
        if ds.get("profile") == "ready" or ds.get("mail") == "ready":
            p_status, p_body = api_get(base_url, token, f"{api_prefix}/sessions/{esc_id}/profile")
            if p_status == 200:
                profiles[sid] = p_body
        if ds.get("labyrinth") == "ready":
            l_status, l_body = api_get(base_url, token, f"{api_prefix}/sessions/{esc_id}/labyrinth")
            if l_status == 200:
                labyrinths[sid] = l_body

    return True, poll_ms, render_dashboard(info, sess_resp, profiles, labyrinths)


def main() -> int:
    parser = argparse.ArgumentParser(description="DDT Hub 本地插件只读 API v1 最小多账号看板示例")
    parser.add_argument("--discovery", default="", help="手动指定 plugin_api.json 路径")
    parser.add_argument("--once", action="store_true", help="仅拉取并输出一次快照后退出")
    parser.add_argument("--interval", type=float, default=0.0, help="自定义轮询秒数（默认使用服务端推荐值）")
    args = parser.parse_args()

    disc_path = resolve_discovery_path(args.discovery)
    if args.once:
        try:
            disc = load_discovery(disc_path)
            ok, _, output = poll_once(
                str(disc["base_url"]),
                str(disc["token"]),
                str(disc.get("api_prefix", "/api/v1")),
            )
        except (OSError, ValueError, urllib.error.URLError) as exc:
            print(f"[错误] 无法连接本地插件 API ({disc_path}): {exc}", file=sys.stderr)
            return 1
        print(output)
        return 0 if ok else 1

    print(f"正在监听发现文件: {disc_path}（按 Ctrl+C 退出）")
    try:
        while True:
            try:
                disc = load_discovery(disc_path)
                ok, rec_ms, output = poll_once(
                    str(disc["base_url"]),
                    str(disc["token"]),
                    str(disc.get("api_prefix", "/api/v1")),
                )
                wait_sec = args.interval if args.interval > 0 else max(1.0, rec_ms / 1000.0)
                if os.name == "nt":
                    os.system("cls")
                else:
                    print("\033[2J\033[H", end="")
                print(output)
                if not ok:
                    time.sleep(max(2.0, wait_sec))
                else:
                    time.sleep(wait_sec)
            except FileNotFoundError:
                print(f"[等待] 未找到 {disc_path}，请先在设置中开启「本地插件只读 API (v1)」...")
                time.sleep(3.0)
            except (OSError, ValueError, urllib.error.URLError) as exc:
                print(f"[重连] 连接中断或令牌已变更，稍后重新发现: {exc}")
                time.sleep(3.0)
    except KeyboardInterrupt:
        print("\n已退出看板。")
        return 0


if __name__ == "__main__":
    raise SystemExit(main())
