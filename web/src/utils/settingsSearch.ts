export interface SettingsSearchEntry {
  id: string
  tab: string
  subTab?: string
  tabLabel: string
  subTabLabel?: string
  title: string
  desc: string
  keywords: string[]
}

export function buildSettingsSearchIndex(opts: {
  streamer: boolean
  hasProCapture: boolean
  isMacOS?: boolean
  hideChatAlerts?: boolean
  streamerEntries?: SettingsSearchEntry[]
  extraEntries?: SettingsSearchEntry[]
}): SettingsSearchEntry[] {
  const streamingLabel = opts.streamer ? '直播与玩法' : '直播与录屏'
  const liveCaptureDesc = opts.streamer
    ? '零开销区域采集（自动支持上帝视角/第一视角与隐藏辅助线）与纯 GPU 显存直出「直播画布」切换'
    : opts.hasProCapture
      ? '零开销区域采集（自动支持截图录屏隐藏辅助线）与纯 GPU 显存直出「直播画布」切换'
      : '零开销区域采集与纯 GPU 显存直出「直播画布」窗口采集切换'
  const items: SettingsSearchEntry[] = [
    // --- 画面与多开 (general) ---
    {
      id: 'sec-flash-quality',
      tab: 'general',
      tabLabel: '画面与多开',
      title: 'Flash 矢量画质',
      desc: '调整低、中、高、极高画质，切换账号时保留所选画质',
      keywords: ['画质', '矢量', '抗锯齿', '清晰度', 'flash', 'cpu', '卡顿'],
    },
    {
      id: 'sec-loading-accel',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '登录加载加速',
      desc: '标准保留原生加载，高速仅加速登录，极速尝试 AMF3 和游戏内资源优化',
      keywords: ['加载', '加速', '登录', '极速', '高速', '标准', '原生', '基线', '缓存', 'amf3', '13/13', '慢', '秒进'],
    },
    {
      id: 'sec-bg-sync',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '后台同步（防后台降帧）',
      desc: opts.isMacOS ? '关闭 / 智能同步 / 始终同步' : '管理后台降帧，关闭常规同步后仍可单独设置加速时同步房间和战斗',
      keywords: ['后台', '降帧', '同步', '多开', '刷本', '挂机', '流畅', '加速', '变速', '房间', '战斗'],
    },
    {
      id: 'sec-bg-capture',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '后台画面保活',
      desc: '开启后后台与最小化账号持续渲染画面，保持全画质不休眠',
      keywords: ['保活', '最小化', '后台渲染', '黑屏', '画面冻结'],
    },
    {
      id: 'sec-font-enhance',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '游戏字体渲染',
      desc: '在优化字体（平滑抗锯齿）与原生点阵宋体之间切换',
      keywords: ['字体', '高清字体', 'DDT Hub UI', '宋体', '模糊', '发虚', '图色脚本'],
    },
    {
      id: 'sec-window-preset',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '窗口尺寸快捷预设',
      desc: '一键吸附 1000×600 / 1250×750 / 1500×900 / 最大化等比窗口',
      keywords: ['窗口', '尺寸', '大小', '分辨率', '缩放', '最大化', '5:3'],
    },
    {
      id: 'sec-close-action',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '点击右上角关闭按钮时',
      desc: '设置每次询问、最小化到系统托盘或直接退出程序（防误触）',
      keywords: ['关闭', '托盘', '系统托盘', '最小化', '退出', '误触', '询问', '不再询问'],
    },
    {
      id: 'sec-audio-control',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '全局静音与声音跟随',
      desc: '一键静音全部账号，或仅让当前前台活跃账号发声',
      keywords: ['声音', '静音', '音量', '背景音', '跟随', '多开声音'],
    },
    {
      id: 'sec-turn-alert',
      tab: 'general',
      tabLabel: '画面与多开',
      title: '多开战斗出手提醒',
      desc: '后台账号轮到出手时脉冲倒计时高亮，并可播放经典服原版提示音',
      keywords: ['出手', '提醒', '回合', '提示音', '倒计时', '音效', '试听'],
    },
    {
      id: 'sec-chat-alert',
      tab: 'general',
      tabLabel: '画面与多开',
      title: opts.isMacOS ? '多开聊天与私聊气泡提示' : '后台账号聊天提醒',
      desc: '后台收到私聊/好友消息时侧栏亮红点并弹出自适应气泡，支持尺寸、透明度、毛玻璃与 AI 皮肤定制',
      keywords: ['多开聊天', '私聊', '密语', '好友', '红点', '气泡', '代练', '消息', '透明度', '气泡皮肤', '测试气泡'],
    },

    // --- 实战辅助 (measure) ---
    {
      id: 'sec-measure-guides',
      tab: 'measure',
      tabLabel: '实战辅助',
      title: '屏距标尺与横向/纵向辅助线',
      desc: '0-10 屏距刻度尺、9 条竖向虚线、高差等分线、颜色与透明度' + (opts.hasProCapture ? '、截图录屏隐藏控制' : ''),
      keywords: ['标尺', '屏距', '辅助线', '高差', '高抛', '半抛', '65度', '颜色', '透明度', '截图隐藏', '虚线'],
    },
    {
      id: 'sec-power-table',
      tab: 'measure',
      tabLabel: '实战辅助',
      title: '平地力度速查表',
      desc: '1-20 距常用打法力度表，支持底部贴靠栏与独立置顶浮窗及变角口诀',
      keywords: ['力度', '力度表', '速查表', '公式', '高抛', '半抛', '65', '50', '30', '20', '变角', '风力'],
    },
    {
      id: 'sec-labyrinth',
      tab: 'measure',
      tabLabel: '实战辅助',
      title: '秘境助手浮窗（60 层 Buff 追踪）',
      desc: '实时统计强体/狂热/血战羁绊套组、总属性与 16 种单选明细',
      keywords: ['秘境', 'buff', '羁绊', '强体', '狂热', '血战', '60层', '浮窗'],
    },

    // --- 直播与玩法 / 直播与录屏 (streaming) ---
    {
      id: 'sec-live-capture',
      tab: 'streaming',
      subTab: opts.streamer ? 'capture' : undefined,
      tabLabel: streamingLabel,
      subTabLabel: opts.streamer ? '直播画布采集' : undefined,
      title: '直播 / 录屏采集方案与独立「直播画布」',
      desc: liveCaptureDesc,
      keywords: opts.streamer
        ? ['直播', '录屏', '抖音', '直播伴侣', 'obs', '画布', '窗口采集', '区域采集', '零开销', '上帝视角', '第一视角', 'gpu', '锁定账号', '鼠标', '推流', 'bitblt', '兼容模式']
        : ['直播', '录屏', '抖音', '直播伴侣', 'obs', '画布', '窗口采集', '区域采集', '零开销', 'gpu', '锁定账号', '鼠标', '推流', 'bitblt', '兼容模式'],
    },

    // --- 界面与模块 (modules) ---
    {
      id: 'sec-home-layout',
      tab: 'modules',
      tabLabel: '界面与模块',
      title: '工作台模式与主页样式',
      desc: '切换网格与侧栏列表，设置独立窗口的力度表初始状态',
      keywords: ['主页', '布局', '网格', '启动台', '经典侧栏', '未登录', '独立窗口', '单窗口', '弹出', '力度表'],
    },
    {
      id: 'sec-workbench-modules',
      tab: 'modules',
      tabLabel: '界面与模块',
      title: '功能模块显隐与极简模式',
      desc: '一键开关变速条、力度表、秘境助手、画质下拉等可选入口，释放侧栏空间',
      keywords: ['模块', '极简', '隐藏', '侧栏', '工具条', '变速', '精简'],
    },

    // --- 外观与主题 (appearance) ---
    {
      id: 'sec-theme-gallery',
      tab: 'appearance',
      tabLabel: '外观与主题',
      title: '主题配色与壁纸毛玻璃',
      desc: '切换浅色/深色内置主题、自定义本地背景壁纸、模糊与透明度',
      keywords: ['主题', '皮肤', '深色', '浅色', '暗黑', '壁纸', '背景图', '毛玻璃', '透明度'],
    },
    {
      id: 'sec-theme-ai',
      tab: 'appearance',
      tabLabel: '外观与主题',
      title: 'AI 定制外观与单文件 CSS 导入',
      desc: '复制 AI 换肤提示词，粘贴或拖入单个 .css 皮肤文件一键生效',
      keywords: ['ai换肤', 'css', '自定义样式', '提示词', '美化', '导入皮肤'],
    },

    // --- 快捷键 (hotkeys) ---
    {
      id: 'sec-hotkeys-custom',
      tab: 'hotkeys',
      tabLabel: '快捷键',
      title: '快捷键录制与常用快捷操作',
      desc: '自定义变速、档位直达、辅助线、力度表与切号快捷键，查看内置急救热键',
      keywords: ['快捷键', '热键', 'alt+s', 'alt+g', 'ctrl+tab', '切号', '变速快捷键', '急救', 'f12'],
    },

    // --- 系统与运维 (runtime) ---
    {
      id: 'sec-diagnostics',
      tab: 'runtime',
      tabLabel: '系统与运维',
      title: '问题排查、性能诊断采集与错误日志导出',
      desc: '按需开启性能诊断采集（默认关闭），导出完整脱敏错误日志 (.txt) 或复制运行环境摘要',
      keywords: ['日志', '报错', '崩溃', '闪退', '诊断', '排查', '反馈', '性能', '采集', '卡顿', 'cpu', '内存', '帧率'],
    },
    {
      id: 'sec-version-update',
      tab: 'runtime',
      tabLabel: '系统与运维',
      title: '客户端版本、更新与数据目录',
      desc: '查看版本号、检查更新、打开本地数据目录及便携模式说明',
      keywords: ['版本', '更新', '升级', '数据目录', '便携模式', 'portable'],
    },
    {
      id: 'sec-flash-runtime',
      tab: 'runtime',
      tabLabel: '系统与运维',
      title: 'Flash 缓存清理与 OCX 运行时组件',
      desc: '清理 Flash 白屏卡加载缓存，检测、切换或导入 64 位 Flash .ocx 控件',
      keywords: ['缓存', '白屏', 'ocx', 'flash', '控件', '运行时', '感叹号'],
    },
  ]

  if (opts.streamer && opts.streamerEntries?.length) {
    items.splice(10, 0, ...opts.streamerEntries)
  }

  if (opts.extraEntries?.length) {
    items.push(...opts.extraEntries)
  }

  if (opts.isMacOS) {
    const macExcluded = new Set(['sec-bg-capture', 'sec-live-capture', 'sec-hotkeys-custom'])
    return items
      .filter((it) => !macExcluded.has(it.id))
      .map((it) => {
        if (it.id === 'sec-font-enhance') {
          return {
            ...it,
            desc: '在苹方-简高清抗锯齿字体与 Flash 默认字体之间切换',
            keywords: ['字体', '苹方', 'pingfang', '模糊', '发虚', '抗锯齿'],
          }
        }
        if (it.id === 'sec-close-action') {
          return {
            ...it,
            title: '点击左上角关闭按钮时',
            desc: '设置每次询问、隐藏到后台（程序坞/菜单栏恢复）或直接退出程序',
          }
        }
        if (it.id === 'sec-flash-runtime') {
          return {
            ...it,
            title: 'Flash 本地缓存清理与内置运行时',
            desc: '清理 Flash 本地存储缓存（解决白屏或资源卡加载），查看内置纯净版 Flash 状态',
          }
        }
        return it
      })
  }

  return opts.hideChatAlerts ? items.filter((it) => it.id !== 'sec-chat-alert') : items
}

export function filterSettingsSearch(items: SettingsSearchEntry[], query: string): SettingsSearchEntry[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  const tokens = q.split(/\s+/).filter(Boolean)
  const scored: Array<{ entry: SettingsSearchEntry; score: number }> = []

  for (const entry of items) {
    const titleLow = entry.title.toLowerCase()
    const descLow = entry.desc.toLowerCase()
    const tabLow = `${entry.tabLabel} ${entry.subTabLabel || ''}`.toLowerCase()
    const kwLow = entry.keywords.join(' ').toLowerCase()
    const haystack = `${titleLow} ${descLow} ${tabLow} ${kwLow}`

    let allMatch = true
    let score = 0
    for (const tk of tokens) {
      if (!haystack.includes(tk)) {
        allMatch = false
        break
      }
      if (titleLow.includes(tk)) score += 10
      else if (kwLow.includes(tk)) score += 6
      else if (tabLow.includes(tk)) score += 4
      else score += 2
    }
    if (allMatch) {
      scored.push({ entry, score })
    }
  }
  scored.sort((a, b) => b.score - a.score)
  return scored.map((s) => s.entry)
}
