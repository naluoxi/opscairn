package main

import (
	"context"
	"log"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
)

func runMonitoringAlerts(ctx context.Context, service *monitoralerts.Service) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := service.Evaluate(callCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			// The notification worker reports safe delivery codes separately.
			log.Printf("[alerts] monitoring alert evaluation did not complete")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
