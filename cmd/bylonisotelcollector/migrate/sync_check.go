package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/bylonis/bylonis-otel-collector/cmd/bylonisotelcollector/config"
	schemamigrator "github.com/bylonis/bylonis-otel-collector/cmd/bylonisschemamigrator/schema_migrator"
	"github.com/bylonis/bylonis-otel-collector/constants"
	"github.com/cenkalti/backoff/v4"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

type syncCheck struct {
	conn             clickhouse.Conn
	timeout          time.Duration
	migrationManager *schemamigrator.MigrationManager
	logger           *zap.Logger
}

func registerSyncCheck(parentCmd *cobra.Command, logger *zap.Logger) {
	syncCheckCommand := &cobra.Command{
		Use:          "check",
		Short:        "Checks the status of migrations for the store by checking the status of migrations in the migration table.",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			check, err := newSyncCheck(config.Clickhouse.DSN, config.Clickhouse.Cluster, config.Clickhouse.Replication, config.MigrateSyncCheck.Timeout, logger)
			if err != nil {
				return err
			}

			err = check.Run(cmd.Context())
			if err != nil {
				return err
			}

			return nil
		},
	}

	config.MigrateSyncCheck.RegisterFlags(syncCheckCommand)

	parentCmd.AddCommand(syncCheckCommand)
}

func newSyncCheck(dsn string, cluster string, replication bool, timeout time.Duration, logger *zap.Logger) (*syncCheck, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}

	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}

	migrationManager, err := schemamigrator.NewMigrationManager(
		schemamigrator.WithClusterName(cluster),
		schemamigrator.WithReplicationEnabled(replication),
		schemamigrator.WithConn(conn),
		schemamigrator.WithConnOptions(*opts),
		schemamigrator.WithLogger(logger),
	)
	if err != nil {
		return nil, err
	}

	return &syncCheck{
		conn:             conn,
		timeout:          timeout,
		migrationManager: migrationManager,
		logger:           logger,
	}, nil
}

func (cmd *syncCheck) Run(ctx context.Context) error {
	backoff := backoff.NewExponentialBackOff()
	backoff.MaxElapsedTime = cmd.timeout

	for {
		err := cmd.Check(ctx)
		if err == nil {
			break
		}

		cmd.logger.Info("Error occurred while checking for sync migrations to complete, retrying", zap.Error(err))
		nextBackOff := backoff.NextBackOff()
		if nextBackOff == backoff.Stop {
			return errors.New("timed out waiting for sync migrations to complete within the configured timeout")
		}
		time.Sleep(nextBackOff)
	}

	return nil
}

// Check returns nil when every sync migration of every database is finished.
// It checks all of them, not only the last one of each list (see
// pendingMigrations).
func (cmd *syncCheck) Check(ctx context.Context) error {
	return checkMigrationsFinished(ctx, cmd.migrationManager, migrationsToCheck(), cmd.migrationManager.IsSync, "sync")
}

// migrationStatusChecker is the part of the migration manager the checks use.
type migrationStatusChecker interface {
	CheckMigrationStatus(ctx context.Context, db string, migrationID uint64, status string) (bool, error)
}

// databaseMigrations is the list of migrations of a database.
type databaseMigrations struct {
	db         string
	migrations []schemamigrator.SchemaMigrationRecord
}

// migrationsToCheck returns, per database, the same lists `migrate sync up` and
// `migrate async up` apply. The logs list follows ENABLE_LOGS_MIGRATIONS_V2 as
// in the migrator: by default (v1 list) the logs v2 migrations (2001, 2002) are
// never applied, so they are not checked either.
func migrationsToCheck() []databaseMigrations {
	logsMigrations := schemamigrator.LogsMigrations
	if constants.EnableLogsMigrationsV2 {
		logsMigrations = schemamigrator.LogsMigrationsV2
	}

	return []databaseMigrations{
		{db: schemamigrator.TracesDB, migrations: schemamigrator.TracesMigrations},
		{db: schemamigrator.LogsDB, migrations: logsMigrations},
		{db: schemamigrator.MetricsDB, migrations: schemamigrator.MetricsMigrations},
		{db: schemamigrator.MetadataDB, migrations: schemamigrator.MetadataMigrations},
		{db: schemamigrator.AnalyticsDB, migrations: schemamigrator.AnalyticsMigrations},
		{db: schemamigrator.MeterDB, migrations: schemamigrator.MeterMigrations},
	}
}

// checkMigrationsFinished returns an error naming, for each database, the
// migrations selected by include (sync or async ones) that are not finished.
func checkMigrationsFinished(ctx context.Context, checker migrationStatusChecker, dbs []databaseMigrations, include func(schemamigrator.SchemaMigrationRecord) bool, kind string) error {
	var errs []error
	for _, d := range dbs {
		pending, err := pendingMigrations(ctx, checker, d.db, d.migrations, include)
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			errs = append(errs, fmt.Errorf("%s migrations %v for database '%s' have not been completed", kind, pending, d.db))
		}
	}

	return errors.Join(errs...)
}

// pendingMigrations returns, sorted by id, the migrations selected by include
// that are not finished in db. It looks at every one of them: the order of a
// list is not the order of its ids (MetricsMigrations ends with the capacity
// migrations 1008 and 1009, appended in an init() after 1011), and a
// migration in the middle can be missing too.
func pendingMigrations(ctx context.Context, checker migrationStatusChecker, db string, migrations []schemamigrator.SchemaMigrationRecord, include func(schemamigrator.SchemaMigrationRecord) bool) ([]uint64, error) {
	ids := make([]uint64, 0, len(migrations))
	for _, migration := range migrations {
		if include(migration) {
			ids = append(ids, migration.MigrationID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)

	var pending []uint64
	for _, id := range ids {
		ok, err := checker.CheckMigrationStatus(ctx, db, id, schemamigrator.FinishedStatus)
		if err != nil {
			return nil, err
		}
		if !ok {
			pending = append(pending, id)
		}
	}

	return pending, nil
}
