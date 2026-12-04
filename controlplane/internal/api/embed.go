package api

import _ "embed"

// dashboard.html 随二进制分发：//go:embed 的模式不能包含 ".."，
// 页面放在本包 web/ 子目录下（与 migrations 的嵌入同理）。
//
//go:embed web/dashboard.html
var dashboardHTML []byte
