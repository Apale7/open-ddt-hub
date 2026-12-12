# DDT Hub UI 1.0

内置游戏字体基于 Noto Sans SC 2.04，采用 [SIL Open Font License 1.1](OFL.txt)，与应用代码分别授权。原始字体版权归 Adobe 所有。保留字体名为 Source。

本衍生版将可变字体实例化为常规（455）和粗体（720），保留对应字重的中文轮廓，调整行高度量、十进制数字与斜杠的轮廓和推进宽度，以及部分 ASCII 字符的下伸笔画。使用独立的字体家族名称 DDT Hub UI。

`hub-ui.txz` 按顺序包含 Regular.ttf、Bold.ttf 和 OFL.txt。首次启用时应用校验并释放到数据目录下的 `runtime/fonts/hub-ui-v1`。仅使用进程私有字体，不需要联网或系统安装。替换字体资源时请同步更新文件长度、摘要和缓存目录版本，并执行 Flash 布局回归测试。
