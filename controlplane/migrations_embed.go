// Package controlplane 是控制端 module 的根包。
//
// 它存在的唯一理由是 //go:embed 的模式不能包含 ".."：migrations/ 位于
// 模块根目录，嵌入点放在模块根；cmd/controlplane 将文件系统传给
// internal/store，存储层不反向导入资源包。
package controlplane

import "embed"

// The complete schema is maintained alongside the immutable upgrade history.
// Ordinary go build embeds both directly; no database or generator is needed.
//
//go:embed migrations/*.sql schema/schema.sql schema/baseline.json
var MigrationsFS embed.FS
