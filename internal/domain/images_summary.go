package domain

import "time"

// ImageMetrics counts recorded attempts on the dedicated Images routes.
// Failed and cancelled requests are included in their operation's count.
type ImageMetrics struct {
	Generations      int64 `json:"generations"`
	Edits            int64 `json:"edits"`
	Failed           int64 `json:"failed"`
	Cancelled        int64 `json:"cancelled"`
	CostMicrodollars int64 `json:"costMicrodollars"`
}

func (m *ImageMetrics) Add(usage ImageMetrics) {
	m.Generations += usage.Generations
	m.Edits += usage.Edits
	m.Failed += usage.Failed
	m.Cancelled += usage.Cancelled
	m.CostMicrodollars += usage.CostMicrodollars
}

// ImagesSummaryData holds current membership and usage in one snapshot.
// Totals also include requests without a current key.
type ImagesSummaryData struct {
	Groups []OverviewGroupRef
	Keys   []OverviewKey
	Totals ImageMetrics
	Usage  map[string]ImageMetrics
}

type ImagesSummary struct {
	GeneratedAt time.Time    `json:"generatedAt"`
	Since       time.Time    `json:"since"`
	Days        int          `json:"days"`
	Totals      ImageMetrics `json:"totals"`
	Groups      []ImageGroup `json:"groups"`
	Keys        []ImageKey   `json:"keys"`
	TotalKeys   int          `json:"totalKeys"`
}

type ImageGroup struct {
	ID         *string      `json:"id"`
	Name       string       `json:"name"`
	ImagesOnly bool         `json:"imagesOnly"`
	KeyCount   int          `json:"keyCount"`
	Usage      ImageMetrics `json:"usage"`
}

type ImageKey struct {
	ID                  string       `json:"id"`
	Name                string       `json:"name"`
	Prefix              string       `json:"prefix"`
	GroupID             *string      `json:"groupId"`
	GroupName           *string      `json:"groupName"`
	Status              string       `json:"status"`
	ImagesOnly          bool         `json:"imagesOnly"`
	EffectiveImagesOnly bool         `json:"effectiveImagesOnly"`
	Usage               ImageMetrics `json:"usage"`
}
