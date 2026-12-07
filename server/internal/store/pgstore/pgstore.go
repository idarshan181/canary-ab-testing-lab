// Package pgstore is the Postgres store.Store. The unique and foreign keys in the schema
// enforce one exposure and one conversion per user per experiment, not only the SQL below.
package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The schema is unversioned CREATE ... IF NOT EXISTS on purpose: this is a lab with no migrations.
const schema = `
CREATE TABLE IF NOT EXISTS exposures (
  user_id text NOT NULL, experiment_id text NOT NULL,
  variant char(1) NOT NULL CHECK (variant IN ('A','B')), ts timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (experiment_id, user_id));
CREATE TABLE IF NOT EXISTS conversions (
  user_id text NOT NULL, experiment_id text NOT NULL, ts timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (experiment_id, user_id),
  FOREIGN KEY (experiment_id, user_id) REFERENCES exposures (experiment_id, user_id));`

// Store is a pgx pool.
type Store struct{ pool *pgxpool.Pool }

// New connects to databaseURL and creates the tables if they are missing.
func New(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("create schema: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close closes the pool.
func (s *Store) Close() { s.pool.Close() }

// RecordExposure implements store.Store.
func (s *Store) RecordExposure(ctx context.Context, uid, experimentID, variant string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO exposures (user_id, experiment_id, variant) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		uid, experimentID, variant)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RecordConversion implements store.Store. One statement: insert only if an exposure exists, and
// return that exposure's variant. No row back means no exposure or already converted.
func (s *Store) RecordConversion(ctx context.Context, uid, experimentID string) (string, bool, error) {
	var variant string
	err := s.pool.QueryRow(ctx, `
WITH e AS (SELECT variant FROM exposures WHERE experiment_id = $1 AND user_id = $2),
ins AS (INSERT INTO conversions (experiment_id, user_id) SELECT $1, $2 FROM e ON CONFLICT DO NOTHING RETURNING 1)
SELECT e.variant FROM e, ins`, experimentID, uid).Scan(&variant)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return variant, err == nil, err
}
