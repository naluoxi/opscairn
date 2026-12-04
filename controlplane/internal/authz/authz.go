// Package authz implements current user and asset authorization.
package authz

import (
	"context"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// Authorizer checks asset visibility and concrete actions independently.
type Authorizer interface {
	CanAccessHost(ctx context.Context, user *auth.User, hostID idgen.ID) (bool, error)
	CanPerformHost(ctx context.Context, user *auth.User, hostID idgen.ID, action Action) (bool, error)
}

// CanUseSSH checks a specific saved SSH connection. Authorizers that do not
// provide connection-level decisions cannot grant SSH access.
func CanUseSSH(ctx context.Context, authorizer Authorizer, user *auth.User, host, connection idgen.ID) (bool, error) {
	if checker, ok := authorizer.(interface {
		CanUseSSH(context.Context, *auth.User, idgen.ID, idgen.ID) (bool, error)
	}); ok {
		return checker.CanUseSSH(ctx, user, host, connection)
	}
	return false, nil
}

type Action string

const (
	View          Action = "host.view"
	AgentTerminal Action = "terminal.agent"
	SSHTerminal   Action = "terminal.ssh"
	VNCDesktop    Action = "desktop.vnc"
	RDPDesktop    Action = "desktop.rdp"
	ManageSSH     Action = "ssh.manage"
	DockerView    Action = "docker.view"
	DockerLogs    Action = "docker.logs"
	DockerControl Action = "docker.control"
)

// AllowAll is only for explicit development bypass and isolated adapter tests.
type AllowAll struct{}

func (AllowAll) CanAccessHost(context.Context, *auth.User, idgen.ID) (bool, error) {
	return true, nil
}

func (AllowAll) CanPerformHost(context.Context, *auth.User, idgen.ID, Action) (bool, error) {
	return true, nil
}

func (AllowAll) CanUseSSH(context.Context, *auth.User, idgen.ID, idgen.ID) (bool, error) {
	return true, nil
}

// ---- 记忆授权边界（D047，经 D115／D116 修订） ----
//
// Memory Service 在每次读取时按当前主体判断：机器记忆默认继承所属
// 机器查看权，环境记忆采用显式条目授权，个人记忆仅本人可见。
// 写权限另行判断；资产操作授权不会因读取记忆而扩大。

// MemoryKind 是记忆的归属类型（机器、环境、个人）。
type MemoryKind string

const (
	// MemoryMachine 是机器记忆：与具体主机/资产关联的环境事实。
	MemoryMachine MemoryKind = "machine"
	// MemoryPersonal 是个人记忆：用户个人的偏好与习惯。
	MemoryPersonal MemoryKind = "personal"
	// MemoryEnvironment 是环境记忆：跨资产的团队/环境级事实。
	MemoryEnvironment MemoryKind = "environment"
)

// MemoryAuthorizer 是 Memory Service 提供的条目读取授权边界。
// 与资产 Authorizer 并列，不能用读取结果代替记忆写入或资产操作授权。
type MemoryAuthorizer interface {
	// CanAccessMemory 判断用户当前能否读取指定类型和 ID 的记忆。
	CanAccessMemory(ctx context.Context, user *auth.User, kind MemoryKind, memoryID string) (bool, error)
}
