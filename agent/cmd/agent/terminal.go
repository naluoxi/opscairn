// 终端会话管理：PTY 生命周期与字节流收发（D041）。
//
// 安全边界：Agent 以 root 运行是 Edit 工具的前提，
// 这里的 shell 权限继承 Agent 身份，Agent 侧不做也不应做二次管控——
// 操作范围由控制端用户体系的授权边界约束（Phase 2）。
package main

import (
	"sync"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

// terminalSession 是一个 PTY 会话。
type terminalSession struct {
	id string
	*terminalPTY
}

// terminalManager 管理一个 Connect 流上的全部 PTY 会话。
type terminalManager struct {
	mu       sync.Mutex
	sessions map[string]*terminalSession
}

func newTerminalManager() *terminalManager {
	return &terminalManager{sessions: map[string]*terminalSession{}}
}

func (m *terminalManager) open(sessionID, shell string, cols, rows int, privateMountNamespace bool) (*terminalSession, error) {
	pty, err := startTerminalPTY(shell, cols, rows, privateMountNamespace)
	if err != nil {
		return nil, err
	}
	s := &terminalSession{id: sessionID, terminalPTY: pty}
	m.mu.Lock()
	m.sessions[sessionID] = s
	m.mu.Unlock()
	return s, nil
}

func (m *terminalManager) get(sessionID string) (*terminalSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[sessionID]
	return s, ok
}

func (m *terminalManager) remove(sessionID string) {
	m.mu.Lock()
	delete(m.sessions, sessionID)
	m.mu.Unlock()
}

// closeAll 结束全部会话：连接断开时调用，防止孤儿 shell。
func (m *terminalManager) closeAll() {
	m.mu.Lock()
	sessions := make([]*terminalSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessions = map[string]*terminalSession{}
	m.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

// pump 把 PTY 输出转发到 outCh，直到 PTY 关闭；随后发 TerminalClosed。
// 发送一律走 select + stop：会话循环退出时 stop 关闭，pump 不会向
// 已废弃的通道写入。
func (m *terminalManager) pump(s *terminalSession, outCh chan<- *agentv1.AgentMessage, stop <-chan struct{}) {
	defer m.remove(s.id)
	buf := make([]byte, 32*1024)
	relaying := true
	for {
		n, err := s.Read(buf)
		if n > 0 && relaying {
			msg := &agentv1.AgentMessage{Payload: &agentv1.AgentMessage_TerminalOutput{
				TerminalOutput: &agentv1.TerminalOutput{SessionId: s.id, Data: append([]byte(nil), buf[:n]...)},
			}}
			select {
			case outCh <- msg:
			case <-stop:
				relaying = false
				s.close()
			case <-s.outputStopped():
				relaying = false
			}
		}
		if err != nil {
			exitCode := s.finish()
			sendTerminal(outCh, stop, &agentv1.AgentMessage{
				Payload: &agentv1.AgentMessage_TerminalClosed{TerminalClosed: &agentv1.TerminalClosed{
					SessionId: s.id,
					ExitCode:  exitCode,
					Reason:    "pty 已关闭",
				}},
			})
			return
		}
	}
}

func sendTerminal(outCh chan<- *agentv1.AgentMessage, stop <-chan struct{}, msg *agentv1.AgentMessage) bool {
	select {
	case outCh <- msg:
		return true
	case <-stop:
		return false
	}
}
