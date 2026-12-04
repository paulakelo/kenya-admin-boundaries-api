package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// BoundaryExport represents a GeoJSON snapshot stored in Neon Object Storage and indexed in Postgres.
type BoundaryExport struct {
	ID          int64     `json:"id"`
	Scope       string    `json:"scope"`
	ObjectKey   string    `json:"object_key"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	CreatedAt   time.Time `json:"created_at"`
	TxID        string    `json:"txid,omitempty"`
	DownloadURL string    `json:"download_url,omitempty"`
}

// ExportRepository manages boundary_exports rows in Lakebase Postgres.
type ExportRepository struct {
	pool *pgxpool.Pool
}

// NewExportRepository creates a repository for boundary export metadata.
func NewExportRepository(pool *pgxpool.Pool) *ExportRepository {
	return &ExportRepository{pool: pool}
}

// Create inserts an export row and returns its pg_current_xact_id()::text for Realtime awaitTxId().
func (r *ExportRepository) Create(ctx context.Context, scope, objectKey, contentType string, sizeBytes int64) (*BoundaryExport, error) {
	const q = `
		INSERT INTO boundary_exports (scope, object_key, content_type, size_bytes)
		VALUES ($1, $2, $3, $4)
		RETURNING id, scope, object_key, content_type, size_bytes, created_at, pg_current_xact_id()::text
	`
	var rec BoundaryExport
	err := r.pool.QueryRow(ctx, q, scope, objectKey, contentType, sizeBytes).Scan(
		&rec.ID,
		&rec.Scope,
		&rec.ObjectKey,
		&rec.ContentType,
		&rec.SizeBytes,
		&rec.CreatedAt,
		&rec.TxID,
	)
	if err != nil {
		return nil, fmt.Errorf("insert boundary_export: %w", err)
	}
	return &rec, nil
}

// List returns the most recent boundary exports.
func (r *ExportRepository) List(ctx context.Context, limit int) ([]BoundaryExport, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	const q = `
		SELECT id, scope, object_key, content_type, size_bytes, created_at
		FROM boundary_exports
		ORDER BY created_at DESC
		LIMIT $1
	`
	rows, err := r.pool.Query(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("list boundary_exports: %w", err)
	}
	defer rows.Close()

	exports := make([]BoundaryExport, 0)
	for rows.Next() {
		var rec BoundaryExport
		if err := rows.Scan(&rec.ID, &rec.Scope, &rec.ObjectKey, &rec.ContentType, &rec.SizeBytes, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan boundary_export: %w", err)
		}
		exports = append(exports, rec)
	}
	return exports, rows.Err()
}

// DeleteByID deletes an export row and returns the deleted object key.
func (r *ExportRepository) DeleteByID(ctx context.Context, id int64) (string, error) {
	const q = `
		DELETE FROM boundary_exports
		WHERE id = $1
		RETURNING object_key
	`
	var objectKey string
	if err := r.pool.QueryRow(ctx, q, id).Scan(&objectKey); err != nil {
		return "", fmt.Errorf("delete boundary_export %d: %w", id, err)
	}
	return objectKey, nil
}
