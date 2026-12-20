package inventory

import (
	"context"
	"database/sql"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// LockMonitoringCleanup runs before locking the Agent row. A minute flush
// updates the latest snapshot before it revalidates the Agent. Taking these
// locks in reverse order could deadlock. Retention moves rows between tiers.
func LockMonitoringCleanup(ctx context.Context, tx *sql.Tx, agent string) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared(140017059)"); err != nil {
		return err
	}
	return lockMetricWriter(ctx, tx, agent)
}

func lockMetricWriter(ctx context.Context, tx *sql.Tx, agent string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,140017091))", agent)
	return err
}

var monitoringTables = [...]string{
	"agent_metric_samples", "agent_metric_rollups", "agent_metric_latest",
	"disk_health_samples", "agent_disk_health_latest", "agent_smart_streams",
}

func HasMonitoringData(ctx context.Context, tx *sql.Tx, agent string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_metric_samples WHERE agent_id=$1
 UNION ALL SELECT 1 FROM agent_metric_rollups WHERE agent_id=$1
 UNION ALL SELECT 1 FROM agent_metric_latest WHERE agent_id=$1
 UNION ALL SELECT 1 FROM disk_health_samples WHERE agent_id=$1
 UNION ALL SELECT 1 FROM agent_disk_health_latest WHERE agent_id=$1)`, agent).Scan(&exists)
	return exists, err
}

// ClearRetiredMonitoring only runs inside the locked retirement transaction.
func ClearRetiredMonitoring(ctx context.Context, tx *sql.Tx, agent string) error {
	for _, table := range monitoringTables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE agent_id=$1", agent); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) InvalidateDashboardTraffic(host idgen.ID) {
	s.dashboard.sampleAccepted(host, time.Time{})
}
