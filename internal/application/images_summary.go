package application

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"codex-lb/internal/domain"
)

type ImagesSummaryRepository interface {
	// ImagesSummaryData returns current groups and keys ordered by name
	// then ID, and the recorded image usage in [start, end).
	ImagesSummaryData(ctx context.Context, start, end time.Time) (domain.ImagesSummaryData, error)
}

type ImagesSummaryParams struct {
	Days, Offset   int
	Query, GroupID string
}

// ImagesSummary reads the selected rolling window and attributes image
// requests to current groups before filtering and paging the keys.
func ImagesSummary(ctx context.Context, repo ImagesSummaryRepository, p ImagesSummaryParams, now time.Time) (domain.ImagesSummary, error) {
	filter := domain.KeyListFilter{Query: strings.ToLower(strings.TrimSpace(p.Query))}
	if p.GroupID != "" {
		filter.GroupID = &p.GroupID
	}
	if (p.Days != 1 && p.Days != 7 && p.Days != 30) || p.Offset < 0 ||
		utf8.RuneCountInString(filter.Query) > keysMaxTextLength || len(p.GroupID) > keysMaxTextLength {
		return domain.ImagesSummary{}, ErrReportFilters
	}
	now = now.UTC()
	// Older events only have hour precision. Use the same lower bound for
	// both sources so archiving an event never moves it out of the report.
	since := now.Add(-time.Duration(p.Days) * 24 * time.Hour).Truncate(time.Hour)
	data, err := repo.ImagesSummaryData(ctx, since, now)
	if err != nil {
		return domain.ImagesSummary{}, err
	}
	summary := domain.ImagesSummary{GeneratedAt: now, Since: since, Days: p.Days, Totals: data.Totals,
		Groups: []domain.ImageGroup{}, Keys: []domain.ImageKey{}}
	groups := make(map[string]*domain.ImageGroup, len(data.Groups))
	for _, g := range data.Groups {
		groups[g.ID] = &domain.ImageGroup{ID: &g.ID, Name: g.Name, ImagesOnly: g.ImagesOnly}
	}
	ungrouped := domain.ImageGroup{Name: "Ungrouped keys"}
	for _, key := range data.Keys {
		usage := data.Usage[key.ID]
		if !key.EffectiveImagesOnly && usage.Generations == 0 && usage.Edits == 0 {
			continue
		}
		group := &ungrouped
		var name *string
		if key.GroupID != nil {
			group = groups[*key.GroupID]
			name = &group.Name
		}
		group.KeyCount++
		group.Usage.Add(usage)
		if !filter.Matches(key, nil, now) {
			continue
		}
		summary.TotalKeys++
		if summary.TotalKeys <= p.Offset || len(summary.Keys) == KeysPageDefaultLimit {
			continue
		}
		summary.Keys = append(summary.Keys, domain.ImageKey{ID: key.ID, Name: key.Name, Prefix: key.Prefix,
			GroupID: key.GroupID, GroupName: name, Status: key.Status(now), ImagesOnly: key.ImagesOnly,
			EffectiveImagesOnly: key.EffectiveImagesOnly, Usage: usage})
	}
	for _, g := range data.Groups {
		group := groups[g.ID]
		if group.ImagesOnly || group.KeyCount > 0 {
			summary.Groups = append(summary.Groups, *group)
		}
	}
	if ungrouped.KeyCount > 0 {
		summary.Groups = append(summary.Groups, ungrouped)
	}
	return summary, nil
}
