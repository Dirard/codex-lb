package sqlite

import (
	"context"
	"database/sql"
	"time"

	"codex-lb/internal/domain"
)

// ImagesSummaryData reads image attempts, groups and keys in one analytics
// snapshot. The general usage rollups do not retain the request kind.
func (s *Store) ImagesSummaryData(ctx context.Context, start, end time.Time) (domain.ImagesSummaryData, error) {
	var data domain.ImagesSummaryData
	if start.IsZero() || !start.Before(end) || end.Sub(start) >= (30*24+1)*time.Hour {
		return data, ErrInvalid
	}
	tx, err := s.analyticsDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return data, err
	}
	defer tx.Rollback()
	if data.Groups, err = listGroupRefs(ctx, tx); err != nil {
		return data, err
	}
	if data.Keys, err = imageSummaryKeys(ctx, tx); err != nil {
		return data, err
	}
	if err := readImageUsage(ctx, tx, start, end, &data); err != nil {
		return data, err
	}
	return data, tx.Commit()
}

// imageSummaryKeys needs only the public key fields and serving state, with
// the parent's current group for forks. No key secrets or limits are read.
func imageSummaryKeys(ctx context.Context, tx *sql.Tx) ([]domain.OverviewKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT k.id,k.name,k.key_prefix,g.id,`+servingStateColumns+`,k.images_only,`+effectiveImagesOnlyColumn+`
 FROM api_keys k LEFT JOIN api_keys p ON p.id=k.parent_key_id AND p.deleted_at IS NULL
 LEFT JOIN account_groups g ON g.id=`+effectiveGroupColumn+`
 WHERE k.deleted_at IS NULL AND k.id NOT IN (?,?) ORDER BY k.name,k.id`, domain.LocalProxyKeyID, domain.WarmupKeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []domain.OverviewKey
	for rows.Next() {
		var key domain.OverviewKey
		var group sql.NullString
		var expires sql.NullInt64
		if err := rows.Scan(&key.ID, &key.Name, &key.Prefix, &group, &key.IsActive, &expires,
			&key.ImagesOnly, &key.EffectiveImagesOnly); err != nil {
			return nil, err
		}
		key.GroupID, key.ExpiresAt = optionalString(group), optionalTime(expires)
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// readImageUsage combines retained hours with raw events above the import
// watermark. Keep raw cost in integer microdollars throughout.
func readImageUsage(ctx context.Context, tx *sql.Tx, start, end time.Time, data *domain.ImagesSummaryData) error {
	raw, rawArgs := rawReportWhere(domain.ReportFilter{}, start, end)
	hours, hourArgs := hourlyReportWhere(domain.ReportFilter{}, start, end)
	rows, err := tx.QueryContext(ctx, `SELECT e.api_key_id,
 sum(e.request_kind='image_generation'),sum(e.request_kind='image_edit'),
 sum(e.status NOT IN ('success','completed','cancelled')),sum(e.status='cancelled'),sum(e.cost_microdollars),NULL
 FROM usage_events e INDEXED BY idx_usage_events_images
 WHERE `+raw+` AND e.request_kind IN ('image_generation','image_edit') GROUP BY e.api_key_id
 UNION ALL
 SELECT h.api_key_id,
 sum(CASE WHEN h.request_kind='image_generation' THEN h.request_count ELSE 0 END),
 sum(CASE WHEN h.request_kind='image_edit' THEN h.request_count ELSE 0 END),
 sum(h.error_count),sum(h.cancelled_count),0,sum(h.cost_usd)
 FROM legacy_hourly_usage h
 WHERE `+hours+` AND h.request_kind IN ('image_generation','image_edit') GROUP BY h.api_key_id`,
		append(rawArgs, hourArgs...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	data.Usage = make(map[string]domain.ImageMetrics)
	for rows.Next() {
		var key sql.NullString
		var usage domain.ImageMetrics
		var legacyCost sql.NullFloat64
		if err := rows.Scan(&key, &usage.Generations, &usage.Edits, &usage.Failed, &usage.Cancelled,
			&usage.CostMicrodollars, &legacyCost); err != nil {
			return err
		}
		if legacyCost.Valid {
			key = decodeRollupDim(key.String)
			usage.CostMicrodollars, err = legacyCostMicro(legacyCost)
			if err != nil {
				return err
			}
		}
		data.Totals.Add(usage)
		if key.Valid {
			total := data.Usage[key.String]
			total.Add(usage)
			data.Usage[key.String] = total
		}
	}
	return rows.Err()
}
