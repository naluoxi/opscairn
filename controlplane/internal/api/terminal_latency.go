package api

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Each authenticated terminal admits at most one probe, at most once a second.
// Remote probing runs separately so a slow reply cannot block terminal input.
type terminalLatency struct {
	busy atomic.Bool
	last time.Time
}

func (p *terminalLatency) handle(ctx context.Context, ws *websocket.Conn, data []byte, probe func(context.Context, uint32) error) bool {
	var request struct {
		Type  string `json:"type"`
		Nonce uint32 `json:"nonce"`
	}
	if len(data) > 128 || json.Unmarshal(data, &request) != nil || request.Type != "latency_probe" || request.Nonce == 0 {
		return false
	}
	if time.Since(p.last) < time.Second || !p.busy.CompareAndSwap(false, true) {
		return true
	}
	p.last = time.Now()
	go func() {
		defer p.busy.Store(false)
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		started := time.Now()
		err := probe(probeCtx, request.Nonce)
		remoteMillis := float64(time.Since(started)) / float64(time.Millisecond)
		response, _ := json.Marshal(struct {
			Type         string  `json:"type"`
			Nonce        uint32  `json:"nonce"`
			OK           bool    `json:"ok"`
			RemoteMillis float64 `json:"remote_ms"`
		}{"latency", request.Nonce, err == nil, remoteMillis})
		writeCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		_ = ws.Write(writeCtx, websocket.MessageText, response)
	}()
	return true
}
