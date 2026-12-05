package theme

// BuiltinDarkCSS is the built-in dark theme CSS (also serves as the canonical reference template for AI customization).
const BuiltinDarkCSS = `/* @name 深空暗夜 */
/* @author DDT Hub */
/* @description 高对比暗夜配色，适配壁纸毛玻璃与原生深色标题栏 */
/* @mode dark */

:root {
  --ddt-color-scheme: dark;

  /* 原生 Win32 壳联动配色 */
  --ddt-native-sash: #272d3a;
  --ddt-native-sash-hot: #3b82f6;
  --ddt-native-stage-bg: #0d1017;
  --ddt-native-stage-title: #2a3344;
  --ddt-native-stage-sub: #748196;
  --ddt-native-ruler-bg: #131823;
  --ddt-native-ruler-border: #273042;
  --ddt-native-ruler-tick: #8a97ad;
  --ddt-native-ruler-text: #cbd5e1;
  --ddt-native-ruler-center: #60a5fa;
  --ddt-native-dark-titlebar: 1;

  /* 界面表面与层级 */
  --ddt-bg-app: #0d1017;
  --ddt-bg-workbench: #10141d;
  --ddt-bg-toolbar: #151a25;
  --ddt-bg-section-header: #181f2c;
  --ddt-bg-section-header-hover: #212a3b;
  --ddt-bg-panel: #121722;
  --ddt-bg-card: #19202d;
  --ddt-bg-card-hover: #222b3c;
  --ddt-bg-subtle: #141a25;
  --ddt-bg-active: rgba(59, 130, 246, 0.24);
  --ddt-bg-active-soft: rgba(59, 130, 246, 0.14);
  --ddt-bg-menu: #1b2230;
  --ddt-bg-overlay: rgba(4, 7, 12, 0.65);
  --ddt-bg-toast: rgba(15, 23, 42, 0.94);

  /* 文字色 */
  --ddt-text-primary: #e6edf3;
  --ddt-text-secondary: #a7b4c8;
  --ddt-text-muted: #768396;
  --ddt-text-on-active: #bfdbfe;
  --ddt-text-on-accent: #ffffff;

  /* 边框与主强调色 */
  --ddt-border: #263042;
  --ddt-border-strong: #344158;
  --ddt-border-subtle: #1d2534;
  --ddt-accent: #3b82f6;
  --ddt-accent-hover: #2563eb;
  --ddt-accent-soft: rgba(59, 130, 246, 0.16);
  --ddt-accent-border: rgba(96, 165, 250, 0.45);

  /* 滚动条 */
  --ddt-scrollbar-thumb: rgba(148, 163, 184, 0.28);
  --ddt-scrollbar-thumb-hover: rgba(148, 163, 184, 0.48);

  /* 状态与渠道语义色 */
  --ddt-turn-bg-from: rgba(234, 88, 12, 0.22);
  --ddt-turn-bg-to: rgba(249, 115, 22, 0.36);
  --ddt-turn-border: #f97316;
  --ddt-turn-text: #fed7aa;

  --ddt-danger-bg: rgba(239, 68, 68, 0.14);
  --ddt-danger-border: rgba(248, 113, 113, 0.38);
  --ddt-danger-text: #fca5a5;

  --ddt-warn-bg: rgba(245, 158, 11, 0.15);
  --ddt-warn-border: rgba(251, 191, 36, 0.38);
  --ddt-warn-text: #fcd34d;

  --ddt-success-bg: rgba(16, 185, 129, 0.14);
  --ddt-success-border: rgba(52, 211, 153, 0.36);
  --ddt-success-text: #6ee7b7;

  --ddt-info-bg: rgba(59, 130, 246, 0.14);
  --ddt-info-border: rgba(96, 165, 250, 0.38);
  --ddt-info-text: #93c5fd;

  --ddt-badge-7road-bg: rgba(148, 163, 184, 0.14);
  --ddt-badge-7road-text: #cbd5e1;
  --ddt-badge-7road-border: rgba(148, 163, 184, 0.26);

  --ddt-badge-qq-bg: rgba(14, 165, 233, 0.16);
  --ddt-badge-qq-text: #7dd3fc;
  --ddt-badge-qq-border: rgba(56, 189, 248, 0.35);

  --ddt-badge-4399-bg: rgba(249, 115, 22, 0.16);
  --ddt-badge-4399-text: #fdba74;
  --ddt-badge-4399-border: rgba(251, 146, 60, 0.35);

  --ddt-shadow-card: 0 2px 8px rgba(0, 0, 0, 0.35);
  --ddt-shadow-menu: 0 10px 28px rgba(0, 0, 0, 0.55);
}
`

// BuiltinLightReferenceCSS provides a concise commented starter snippet representing the default light tokens.
const BuiltinLightReferenceCSS = `/* @name 经典浅灰 */
/* @author DDT Hub */
/* @description 默认浅色高对比工作台样式参考模板 */
/* @mode light */

:root {
  --ddt-color-scheme: light;

  /* 原生 Win32 壳联动配色 */
  --ddt-native-sash: #dcdcdc;
  --ddt-native-sash-hot: #0066b8;
  --ddt-native-stage-bg: #fafafa;
  --ddt-native-stage-title: #c2c9d0;
  --ddt-native-stage-sub: #969ea6;
  --ddt-native-ruler-bg: #f1f4f8;
  --ddt-native-ruler-border: #cfd6de;
  --ddt-native-ruler-tick: #8f9ba8;
  --ddt-native-ruler-text: #353f4b;
  --ddt-native-ruler-center: #0066b8;
  --ddt-native-dark-titlebar: 0;

  /* 界面表面与文字 */
  --ddt-bg-app: #f3f3f3;
  --ddt-bg-workbench: #f5f6f8;
  --ddt-bg-toolbar: #ebebeb;
  --ddt-bg-section-header: #e7e7e7;
  --ddt-bg-section-header-hover: #dfdfdf;
  --ddt-bg-panel: #f7f7f7;
  --ddt-bg-card: #ffffff;
  --ddt-bg-card-hover: #f8f8f8;
  --ddt-bg-subtle: #f3f5f8;
  --ddt-bg-active: #d6ebff;
  --ddt-bg-active-soft: #edf5fc;
  --ddt-bg-menu: #ffffff;
  --ddt-text-primary: #1f1f1f;
  --ddt-text-secondary: #555555;
  --ddt-text-muted: #777777;
  --ddt-text-on-active: #003366;
  --ddt-border: #dcdcdc;
  --ddt-border-strong: #c8c8c8;
  --ddt-accent: #0066b8;
  --ddt-accent-hover: #005499;
}
`
