// Package mysql provides the MySQL/GORM infrastructure client for the
// crypto-analysis-agent.  All GORM models (tables) and their CRUD operations
// live here so that no other package needs to import gorm directly.
package mysql

import (
	"fmt"
	"log"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"crypto-analysis-agent/config"
)

// DB wraps *gorm.DB so future cross-cutting concerns (metrics, tracing) can
// be added without touching every call site.
type DB struct {
	*gorm.DB
}

// New opens a MySQL connection, configures the connection pool, and
// auto-migrates all application tables.
// A hard 5-second deadline is enforced so TCP dial timeouts never block startup.
func New(cfg *config.Config) (*DB, error) {
	type result struct {
		db  *DB
		err error
	}
	ch := make(chan result, 1)

	go func() {
		db, err := connect(cfg)
		ch <- result{db, err}
	}()

	select {
	case r := <-ch:
		return r.db, r.err
	case <-time.After(5 * time.Second):
		return nil, fmt.Errorf("mysql: connection to %s timed out after 5s", cfg.MySQLDSN[:min(len(cfg.MySQLDSN), 30)])
	}
}

// connect is the real blocking connect+migrate; called inside a goroutine by New.
func connect(cfg *config.Config) (*DB, error) {
	gormCfg := &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	}

	db, err := gorm.Open(mysql.Open(cfg.MySQLDSN), gormCfg)
	if err != nil {
		return nil, fmt.Errorf("mysql: connection failed: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("mysql: get sql.DB: %w", err)
	}
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetConnMaxLifetime(time.Hour)

	// Auto-migrate all domain tables
	if err := db.AutoMigrate(
		&AnalysisRecord{},
		&SymbolInsight{},
		&SessionSummary{},
		&SymbolTimeseries{},
	); err != nil {
		return nil, fmt.Errorf("mysql: AutoMigrate failed: %w", err)
	}

	log.Printf("[infra/mysql] connected and tables migrated (dsn masked)")
	return &DB{db}, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Close closes the underlying connection pool.
func (d *DB) Close() error {
	sqlDB, err := d.DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
