// Package idgen 生成雪花 ID（D044）。
//
// 为什么不用数据库自增：
//   - 主键在应用侧生成，不依赖数据库往返与全局序列，多实例天然不冲突
//     （节点号区分实例，见 server.node_id）；
//   - 64 位整数内嵌时间戳，按创建序有序，索引与范围查询友好；
//   - 外部不可枚举（自增 ID 会暴露规模与创建顺序）。
//
// JSON 边界：JS 的 number 只有 53 位精度，雪花 ID 超出范围会丢精度，
// 因此 idgen.ID 一律序列化为字符串出网（MarshalJSON 已处理）。
package idgen

import (
	"database/sql/driver"
	"fmt"
	"strconv"

	"github.com/bwmarrin/snowflake"
)

// Long 是 int64 的 JSON 字符串形式包装。
// 约定（D045）：后端所有 64 位整数出网一律字符串——JS 的 number 只有
// 53 位精度，雪花 ID 与可能增长的计数（如 uptime 秒）都会失真。
type Long int64

// MarshalJSON 输出为字符串。
func (v Long) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatInt(int64(v), 10) + `"`), nil
}

// UnmarshalJSON reads persisted JSON using the same string/number contract as ID.
func (v *Long) UnmarshalJSON(data []byte) error {
	var parsed ID
	if err := parsed.UnmarshalJSON(data); err != nil {
		return err
	}
	*v = Long(parsed)
	return nil
}

// Scan 实现 sql.Scanner。
func (v *Long) Scan(src any) error {
	switch s := src.(type) {
	case int64:
		*v = Long(s)
	case []byte:
		n, err := strconv.ParseInt(string(s), 10, 64)
		if err != nil {
			return err
		}
		*v = Long(n)
	case string:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*v = Long(n)
	default:
		return fmt.Errorf("无法把 %T 扫描为 idgen.Long", src)
	}
	return nil
}

// Value 实现 driver.Valuer。
func (v Long) Value() (driver.Value, error) { return int64(v), nil }

// ID 是雪花 ID（64 位，时间有序）。
type ID Long

// MarshalJSON 把 ID 输出为字符串，避免 JS 端精度丢失。
func (id ID) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatInt(int64(id), 10) + `"`), nil
}

// UnmarshalJSON 接受字符串或数字形式（宽松解析，写路径统一走字符串）。
func (id *ID) UnmarshalJSON(data []byte) error {
	s := string(data)
	if len(s) >= 2 && s[0] == '"' {
		s = s[1 : len(s)-1]
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("解析 ID 失败: %w", err)
	}
	*id = ID(v)
	return nil
}

// Scan 实现 sql.Scanner（BIGINT → ID）。
func (id *ID) Scan(src any) error {
	switch v := src.(type) {
	case int64:
		*id = ID(v)
	case []byte:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return err
		}
		*id = ID(n)
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return err
		}
		*id = ID(n)
	default:
		return fmt.Errorf("无法把 %T 扫描为 idgen.ID", src)
	}
	return nil
}

// Value 实现 driver.Valuer（ID → BIGINT）。
func (id ID) Value() (driver.Value, error) { return int64(id), nil }

// Generator 是进程内雪花生成器。
type Generator struct {
	node *snowflake.Node
}

// New 创建生成器。nodeID 取值 0–1023；多实例部署必须各不相同，
// 否则同一毫秒内可能生成重复 ID。
func New(nodeID int64) (*Generator, error) {
	if nodeID < 0 || nodeID > 1023 {
		return nil, fmt.Errorf("Snowflake node ID must be between 0 and 1023, got %d", nodeID)
	}
	node, err := snowflake.NewNode(nodeID)
	if err != nil {
		return nil, fmt.Errorf("initialize Snowflake ID generator: %w", err)
	}
	return &Generator{node: node}, nil
}

// NewID 返回下一个 ID。
func (g *Generator) NewID() ID { return ID(g.node.Generate()) }
