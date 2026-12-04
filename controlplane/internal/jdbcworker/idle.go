package jdbcworker

import (
	"context"
	"time"
)

func (p *Process) acquireUse() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.dead:
		return false
	default:
	}
	if p.draining {
		return false
	}
	p.uses++
	return true
}

func (p *Process) releaseUse() {
	p.mu.Lock()
	p.uses--
	p.lastActivity = time.Now()
	p.mu.Unlock()
}

// Pin asynchronous cancellation/retirement before scheduling it. If its caller
// times out, the pending frame still protects the generation until its reply.
func (p *Process) backgroundCleanup(cleanup func()) {
	if p.acquireUse() {
		go func() {
			defer p.releaseUse()
			cleanup()
		}()
	}
}

// Called with mu held. Pending includes written requests whose callers already
// returned an unknown outcome, plus cancellation and retirement controls.
func (p *Process) idleDelay(timeout time.Duration) time.Duration {
	if p.uses != 0 || len(p.pending) != 0 {
		return timeout
	}
	return timeout - time.Since(p.lastActivity)
}

func (p *Process) watchIdle(timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-p.dead:
			return
		case <-timer.C:
		}
		p.mu.Lock()
		snapshot := p.lastActivity
		delay := p.idleDelay(timeout)
		p.mu.Unlock()
		if delay <= 0 {
			empty := p.probeIdle()
			// An Open can reserve this generation while the probe is in flight.
			// Recheck under the same lock that admits opens and queues frames.
			p.mu.Lock()
			delay = p.idleDelay(timeout)
			if empty && delay <= 0 && p.lastActivity.Equal(snapshot) {
				p.draining = true
				p.mu.Unlock()
				// EOF asks the empty worker to exit. Bound JVM shutdown even if
				// a vendor driver started a non-daemon thread.
				_ = p.input.Close()
				timer.Reset(3 * time.Second)
				select {
				case <-p.exited:
				case <-timer.C:
					p.Close()
				}
				return
			}
			p.mu.Unlock()
			if delay <= 0 {
				delay = timeout
			}
		}
		timer.Reset(delay)
	}
}

// Only the JVM knows whether physical close succeeded. A missing or negative
// acknowledgement keeps the generation alive. The probe issues no database IO.
func (p *Process) probeIdle() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := p.enqueue(ctx, opIdle, 0, 0, nil, true)
	if err != nil {
		return false
	}
	select {
	case response := <-req.output:
		return response.err == nil && response.result.Code == "ok" && response.result.Known
	case <-ctx.Done():
		return false
	case <-p.dead:
		return false
	}
}
