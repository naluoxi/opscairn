# 审批图标来源

`AppIcon.vue` 中的 `hand`、`shieldTerminal`、`shieldAlert` 改编自 [Keyline Icons](https://github.com/keyline-icons/keyline-icons)，使用同一套 rounded / stroke SVG，按 [MIT 许可](LICENSE) 使用。

来源固定于提交 `e479963f0e0eecd93e8c26f13991641fa15efaf2`：

- [hand-open.svg](https://github.com/keyline-icons/keyline-icons/blob/e479963f0e0eecd93e8c26f13991641fa15efaf2/icons/stroke/hand-open.svg)
- [shield-terminal.svg](https://github.com/keyline-icons/keyline-icons/blob/e479963f0e0eecd93e8c26f13991641fa15efaf2/icons/stroke/shield-terminal.svg)
- [shield-alert.svg](https://github.com/keyline-icons/keyline-icons/blob/e479963f0e0eecd93e8c26f13991641fa15efaf2/icons/stroke/shield-alert.svg)

几何路径内嵌于现有 `AppIcon.vue`，不增加整套图标依赖或远程字体。保留原圆润盾牌轮廓，将内部终端／感叹号以中心点缩至 80%，线宽沿用项目的 1.6；手掌保持原几何。终端符号由 SVG 路径绘制，不使用文本字符。
