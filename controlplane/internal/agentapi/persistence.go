package agentapi

import (
	"context"
	"time"
)

// At most one DB write is running and two jobs are pending per connection.
// This queue must never backpressure terminal/probe/close message reception.
type connectionPersistence struct {
	ctx  context.Context
	jobs chan func(context.Context)
}

func newConnectionPersistence(ctx context.Context) *connectionPersistence {
	p := &connectionPersistence{ctx: ctx, jobs: make(chan func(context.Context), 2)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-p.jobs:
				if ctx.Err() != nil {
					return
				}
				writeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				job(writeCtx)
				cancel()
			}
		}
	}()
	return p
}

func (p *connectionPersistence) enqueue(job func(context.Context)) bool {
	if p.ctx.Err() != nil {
		return false
	}
	select {
	case p.jobs <- job:
		return true
	default:
		return false
	}
}
