export type PromptBaseMode = 'dark' | 'light' | 'custom'

export interface PromptBuilderOptions {
  stylePresets: string[]
  customStyles: string[]
  baseMode: PromptBaseMode
  customModeNote: string
  hasWallpaper: boolean
  wallpaperScope: 'global' | 'sidebar'
  customRequest: string
}

export const STYLE_TAG_OPTIONS: { id: string; label: string; hint: string }[] = [
  { id: 'glass', label: '毛玻璃通透', hint: '半透明磨砂卡片 + 柔和光泽边框' },
  { id: 'cyber', label: '赛博霓虹', hint: '高对比荧光描边 + 暗夜科技感' },
  { id: 'anime', label: '二次元轻透', hint: '高透亮底图 + 粉紫/樱花点缀与圆角' },
  { id: 'blackgold', label: '黑金尊贵', hint: '深邃曜黑底色 + 琥珀金强调与微光' },
  { id: 'retro', label: '复古终端', hint: '硬朗直角边框 + 荧光绿/琥珀等宽字体风' },
  { id: 'minimal', label: '极简清爽', hint: '大留白低饱和度 + 柔和圆角卡片' },
]

export function buildAICustomThemePrompt(opts: PromptBuilderOptions): string {
  const presetLabels = STYLE_TAG_OPTIONS.filter((s) => opts.stylePresets.includes(s.id)).map(
    (s) => `${s.label}（${s.hint}）`
  )
  const extraStyles = opts.customStyles.map((s) => s.trim()).filter(Boolean)
  const allStyles = [...presetLabels, ...extraStyles]
  const styleLine =
    allStyles.length > 0
      ? allStyles.join('、')
      : opts.customRequest.trim()
        ? '完全按下方“具体要求”自由发挥，不受固定风格框定'
        : '风格不限，可自由发挥但保持精致耐看与高可读性'

  const userDesc = opts.customRequest.trim() || '整体美观、有层次感、按钮悬浮和选中状态精致清晰'

  let modeLabel = ''
  let modeHeaderHint = ''
  let colorSchemeHint = ''
  if (opts.baseMode === 'dark') {
    modeLabel = 'dark（深色系）'
    modeHeaderHint = '/* @mode dark */'
    colorSchemeHint = '请同步设为 `dark`'
  } else if (opts.baseMode === 'light') {
    modeLabel = 'light（浅色系）'
    modeHeaderHint = '/* @mode light */'
    colorSchemeHint = '请同步设为 `light`'
  } else {
    const note = opts.customModeNote.trim()
    modeLabel = note
      ? `自定义明暗基调：${note}（请据此在 @mode 中如实标明最接近的 dark 或 light）`
      : '不限（由你根据上述风格自行判断最合适的深浅或混合配色，并在 @mode 中如实标明 dark 或 light）'
    modeHeaderHint = '/* @mode dark 或 light（按你实际主底色二选一） */'
    colorSchemeHint = '请同步设为与 `@mode` 一致的 `dark` 或 `light`'
  }

  let wallpaperInstruction = ''
  if (opts.hasWallpaper && opts.wallpaperScope === 'sidebar') {
    wallpaperInstruction = `- **用户已自备「仅侧边栏背景」壁纸**：
  - 启动台（\`[data-ddt-layout="launchpad"]\`）请保留不透明的主题背景色与卡片配色，确保账号管理界面的清晰度；
  - 仅在游戏侧边栏模式或有壁纸激活时（\`.has-ddt-wallpaper\` 或 \`[data-ddt-layout="sidebar"]\`、\`[data-ddt-layout="rail"]\`），给 \`[data-ddt-layer="wallpaper"]\` 使用 \`background-image: var(--ddt-wallpaper); background-size: cover; background-position: center;\`（**严禁**写 \`100% 100%\` 拉伸变形），同时将 \`--ddt-bg-app\` 设为 \`transparent\`，让 \`--ddt-bg-card\`、\`--ddt-bg-toolbar\`、\`--ddt-bg-panel\`、\`--ddt-bg-section-header\` 使用 \`rgba(...)\` 半透明色彩与 \`--ddt-card-blur: 10px\`。`
  } else if (opts.hasWallpaper) {
    wallpaperInstruction = `- **用户已自备「全局背景」壁纸**：请给 \`[data-ddt-layer="wallpaper"]\` 设置 \`background-image: var(--ddt-wallpaper); background-size: cover; background-position: center;\`（**严禁**写 \`background-size: 100% 100%\` 以免侧栏伸缩时变形），同时在 \`.has-ddt-wallpaper\` 下将 \`--ddt-bg-app\` 与 \`--ddt-bg-workbench\` 设为 \`transparent\`，并让 \`--ddt-bg-card\`、\`--ddt-bg-toolbar\`、\`--ddt-bg-panel\`、\`--ddt-bg-section-header\` 使用 \`rgba(...)\` 半透明色彩（建议配合 \`--ddt-card-blur: 10px\`），确保底层壁纸清晰透出且文字清晰可读。`
  } else {
    wallpaperInstruction = `- **底图支持（兼容无图渐变与自备壁纸）**：建议给 \`[data-ddt-layer="wallpaper"]\` 设置 \`background-image: var(--ddt-wallpaper, linear-gradient(135deg, ...)); background-size: cover; background-position: center;\`（未上传壁纸时自动展示精致 CSS 渐变/SVG 纹样，用户日后上传全局或侧栏壁纸也能无缝衔接）。若用户开启了侧栏壁纸或毛玻璃，请优先配合 \`.has-ddt-wallpaper\` 做 \`rgba()\` 半透明化。`
  }

  return `你现在是桌面端游戏工具「DDT Hub」的高级 UI/CSS 设计师。请根据我的需求，编写一份**单文件 CSS 主题**。

## 我的风格需求
- 风格倾向：${styleLine}
- 明暗基调：${modeLabel}
- 具体要求：${userDesc}

## 严格输出格式（必须遵守）
1. **只能输出 1 个完整的 \`\`\`css ... \`\`\` 代码块**，不要拆分多个文件，不要输出 JavaScript。
2. 在 CSS 最顶部加上注释元数据：
   \`\`\`css
   /* @name 主题名称 */
   /* @author AI */
   ${modeHeaderHint}
   \`\`\`
3. **禁止使用 \`@import\`**，**禁止使用外网 \`http://\` 或 \`https://\` 图片/字体链接**（需要矢量纹样可用 \`data:image/svg+xml\` 内联）。
${wallpaperInstruction}
4. **不可破坏核心业务与窄屏兼容**：
   - 软件同时存在三种布局状态（挂载在根元素 \`[data-ddt-part="shell"]\`）：宽屏启动台 \`[data-ddt-layout="launchpad"]\`、左侧可伸缩侧栏 \`[data-ddt-layout="sidebar"]\`（宽度 175px~380px）、极窄折叠栏 \`[data-ddt-layout="rail"]\`（仅 54px）以及底部/悬浮力度表 \`[data-ddt-part="powertable"]\`，你可以按布局分别微调样式。
   - **禁止**对任何按钮或区域设置 \`display: none\`、\`visibility: hidden\`、\`pointer-events: none\` 或固定大宽度撑破侧栏。
   - **禁止**让 \`[data-ddt-layer="wallpaper"]\` 遮挡鼠标点击，禁止把 \`[data-ddt-part="turn-alert"]\`（战斗轮到出手提醒）改淡到看不清。
   - 若修改 \`--ddt-color-scheme\`，${colorSchemeHint}（让原生 \`<select>\` 下拉菜单自动适配深浅色）。

## DDT Hub 官方 CSS 变量与选择器速查表
### 1) 原生 Win32 外框联动变量（写在 :root 中，仅支持 6 位 #RRGGBB 或 0/1）
- \`--ddt-native-sash\`: 5px 竖分隔线常态色
- \`--ddt-native-sash-hot\`: 5px 竖分隔线悬浮/拖拽色
- \`--ddt-native-stage-bg\`: 右侧 5:3 游戏舞台周围留白底色
- \`--ddt-native-stage-title\`: 舞台待机水印大字色
- \`--ddt-native-stage-sub\`: 舞台加载提示副文字色
- \`--ddt-native-ruler-bg\` / \`--ddt-native-ruler-border\` / \`--ddt-native-ruler-tick\` / \`--ddt-native-ruler-text\` / \`--ddt-native-ruler-center\`: 底部 0-10 刻度尺颜色
- \`--ddt-native-dark-titlebar\`: \`1\`（深色系统标题栏）或 \`0\`（浅色系统标题栏）

### 2) 核心界面 CSS 变量（写在 :root 中，颜色支持 hex / rgba / gradient）
- 色彩模式：\`--ddt-color-scheme\`（\`dark\` 或 \`light\`）
- 表面层级：\`--ddt-bg-app\`、\`--ddt-bg-workbench\`、\`--ddt-bg-toolbar\`、\`--ddt-bg-section-header\`、\`--ddt-bg-section-header-hover\`、\`--ddt-bg-panel\`、\`--ddt-bg-card\`、\`--ddt-bg-card-hover\`、\`--ddt-bg-subtle\`、\`--ddt-bg-active\`、\`--ddt-bg-active-soft\`、\`--ddt-bg-menu\`、\`--ddt-bg-toast\`
- 文字层级：\`--ddt-text-primary\`、\`--ddt-text-secondary\`、\`--ddt-text-muted\`、\`--ddt-text-on-active\`、\`--ddt-text-on-accent\`
- 边框与强调：\`--ddt-border\`、\`--ddt-border-strong\`、\`--ddt-border-subtle\`、\`--ddt-accent\`、\`--ddt-accent-hover\`、\`--ddt-accent-soft\`、\`--ddt-accent-border\`
- 战斗出手提醒脉冲：\`--ddt-turn-bg-from\`、\`--ddt-turn-bg-to\`、\`--ddt-turn-border\`、\`--ddt-turn-text\`
- 渠道标签与状态：\`--ddt-badge-7road-bg/text/border\`、\`--ddt-badge-qq-bg/text/border\`、\`--ddt-badge-4399-bg/text/border\`、\`--ddt-danger-bg/border/text\`、\`--ddt-warn-bg/border/text\`、\`--ddt-success-bg/border/text\`
- 力度表专用（可选，未设时自动按主色与卡片底色高对比派生）：\`--ddt-pt-row-even\`、\`--ddt-pt-row-odd\`、\`--ddt-pt-row-hover\`、\`--ddt-pt-row-border\`、\`--ddt-pt-col-border\`、\`--ddt-pt-row-accent\`、\`--ddt-pt-milestone-tint\`、\`--ddt-pt-milestone-border\`、\`--ddt-pt-col-hover\`、\`--ddt-pt-cell-hover\`
- 动效与圆角：\`--ddt-radius-sm\`、\`--ddt-radius-md\`、\`--ddt-card-blur\`、\`--ddt-shadow-card\`、\`--ddt-shadow-menu\`、\`--ddt-scrollbar-thumb\`

### 3) 语义化 DOM 选择器（可写渐变、发光描边、悬停微动效、圆角等）
- \`[data-ddt-part="shell"]\`：根容器（含状态属性 \`[data-ddt-layout="launchpad" | "sidebar" | "rail"]\`、\`[data-ddt-wallpaper-scope="global" | "sidebar"]\`）
- \`[data-ddt-layer="wallpaper"]\`：底层壁纸层（可在上方用 \`linear-gradient\` 叠加光影，保持绝对底层与 \`background-size: cover\`）
- \`[data-ddt-part="topbar"]\`：启动台顶部工具栏
- \`[data-ddt-part="workbench"]\`：启动台主滚动区
- \`[data-ddt-part="group-header"]\` / \`[data-ddt-part="account-card"]\`：启动台分组标题与账号卡片（选中态 \`[data-ddt-state="selected"]\`）
- \`[data-ddt-part="sidebar-rail"]\` / \`[data-ddt-part="rail-session"]\`：54px 折叠竖栏与 2×2 印章按钮
- \`[data-ddt-part="section-header"]\`：侧栏可折叠面板标题（已登录 / 账号 / 变速）
- \`[data-ddt-part="session-item"]\`：侧栏运行中账号行（状态：\`[data-ddt-state="active"]\`、\`[data-ddt-state="turn-alert"]\`、\`[data-ddt-state="error"]\`）
- \`[data-ddt-part="account-row"]\`：侧栏账号树节点（\`[data-ddt-state="selected"]\`、\`[data-ddt-state="active"]\`）
- \`[data-ddt-part="speed-panel"]\` / \`[data-ddt-part="sidebar-footer"]\`：变速控制区与底部控制条
- \`[data-ddt-part="powertable"]\`（属性 \`[data-ddt-mode="dock" | "float"]\`、\`[data-ddt-layout="wide" | "split"]\`）及其内部 \`powertable-toolbar\`、\`powertable-table\`、\`powertable-row\`（\`[data-ddt-stripe="even" | "odd"]\`）、\`powertable-label\`、\`powertable-cell\`（\`[data-ddt-milestone="true"]\`）、\`powertable-note\`：平地力度速查表（修改行底色时请保持相邻奇偶行足够对比度，避免玩家看串行）
- \`[data-ddt-part="drawer-panel"]\` / \`[data-ddt-part="context-menu"]\`：弹窗/抽屉与右键菜单
- \`[data-ddt-part="chat-bubble"]\`（可选，属性 \`[data-ddt-side="left" | "right"]\`）：多开聊天气泡浮窗（支持变量 \`--ddt-bubble-bg\`、\`--ddt-bubble-border\`、\`--ddt-bubble-accent\`、\`--ddt-bubble-text\`、\`--ddt-bubble-sender\`、\`--ddt-bubble-muted\`、\`--ddt-bubble-radius\`、\`--ddt-bubble-shadow\`）

请现在直接输出完整的单文件 CSS 代码块。`
}

export interface ChatBubblePromptOptions {
  stylePresets: string[]
  customStyles: string[]
  baseMode: PromptBaseMode
  opacity: number
  blur: number
  widthDIP: number
  customRequest: string
}

export function buildAIChatBubblePrompt(opts: ChatBubblePromptOptions): string {
  const presetLabels = STYLE_TAG_OPTIONS.filter((s) => opts.stylePresets.includes(s.id)).map(
    (s) => `${s.label}（${s.hint}）`
  )
  const extraStyles = opts.customStyles.map((s) => s.trim()).filter(Boolean)
  const allStyles = [...presetLabels, ...extraStyles]
  const styleLine =
    allStyles.length > 0
      ? allStyles.join('、')
      : opts.customRequest.trim()
        ? '完全按下方具体要求自由发挥'
        : '克制高对比、与桌面工作台协调且一眼醒目'
  const modeLine =
    opts.baseMode === 'dark'
      ? '深色系（高对比暗底亮字）'
      : opts.baseMode === 'light'
        ? '浅色系（干净亮底深字）'
        : '自动匹配当前主壳深浅色（可分别写默认态与 [data-ddt-mode="dark"]）'
  const userDesc =
    opts.customRequest.trim() || '保持桌面端精致质感，在色彩复杂的游戏左上角和桌面空白处都清晰可读，不与橙色出手提示混淆'

  return `你现在是桌面端游戏工具「DDT Hub」的高级 UI/CSS 设计师。请为我的**多开聊天提醒气泡**编写一份**单文件 CSS 气泡皮肤**。

## 我的气泡皮肤需求
- 风格倾向：${styleLine}
- 明暗基调：${modeLine}
- 当前预设尺寸与透视：宽度约 ${opts.widthDIP}px，默认不透明度 ${opts.opacity}%，毛玻璃 ${opts.blur}px
- 具体要求：${userDesc}

## 严格输出格式（必须遵守）
1. **只能输出 1 个完整的 \`\`\`css ... \`\`\` 代码块**，顶部加上 \`/* @name 气泡皮肤名 */\` 与 \`/* @author AI */\`。
2. **禁止使用 \`@import\`** 与外网 \`http://\` / \`https://\` 资源链接（矢量纹样或徽章请用 \`data:image/svg+xml\` 内联）。
3. **禁止**把气泡或正文设为 \`display: none\` / \`visibility: hidden\` / \`opacity: 0\`，不要给 \`html, body\` 设置不透明底色（必须保持透明底）。

## DDT Hub 聊天气泡官方 CSS 变量与选择器
- 气泡主容器：\`[data-ddt-part="chat-bubble"]\`（属性：\`[data-ddt-side="left" | "right"]\`、\`[data-ddt-bubble-style="native" | "graphite" | "slim" | "fluent"]\`、\`[data-ddt-mode="light" | "dark"]\`）
- 气泡卡片盒：\`[data-ddt-part="chat-bubble-box"]\`
- 左侧/右侧语义强调条：\`[data-ddt-part="chat-bubble-rail"]\`
- 频道微标（私聊/好友/房间/公会）：\`[data-ddt-part="chat-bubble-tag"]\`
- 发信人 / 正文 / 时间戳 / 倒计时条：\`[data-ddt-part="chat-bubble-sender"]\` / \`[data-ddt-part="chat-bubble-body"]\` / \`[data-ddt-part="chat-bubble-time"]\` / \`[data-ddt-part="chat-bubble-ttl"]\`
- 推荐覆盖的 CSS 变量（写在 \`[data-ddt-part="chat-bubble"]\` 中）：
  \`--ddt-bubble-bg\`、\`--ddt-bubble-border\`、\`--ddt-bubble-accent\`、\`--ddt-bubble-text\`、\`--ddt-bubble-sender\`、\`--ddt-bubble-muted\`、\`--ddt-bubble-tag-bg\`、\`--ddt-bubble-tag-text\`、\`--ddt-bubble-tag-border\`、\`--ddt-bubble-radius\`、\`--ddt-bubble-shadow\`

请直接输出完整单文件 CSS 代码块。`
}
