package application

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"codex-lb/internal/domain"
)

// GroupAdminStore is the storage the group-administrator use cases need
// (specs/group-admin-keys.md use cases 2 and 3).
type GroupAdminStore interface {
	ModelChecks
	GetAPIKey(context.Context, string) (domain.APIKey, error)
	GetStoredAPIKey(context.Context, string) (domain.APIKey, error)
	// All writes recheck the authenticated administrator in their transaction.
	CreateGroupKey(ctx context.Context, admin, key domain.APIKey, now time.Time) error
	// SaveGroupKey writes key, changed from prior, only while it is still an
	// editable key of the group and its settings are still prior's (R10).
	SaveGroupKey(ctx context.Context, admin, prior, key domain.APIKey, now time.Time) error
	// DeleteGroupKey deletes a key only while it is an editable key of the
	// group (R10).
	DeleteGroupKey(ctx context.Context, admin domain.APIKey, id string) error
	GetGroup(context.Context, string) (domain.AccountGroup, error)
	OverviewEntities(context.Context, time.Time) (domain.OverviewEntities, error)
	RecentAccountQuotaHistory(context.Context, time.Time, time.Time) ([]domain.AccountQuota, error)
	GroupKeySettings(context.Context, string) (map[string]domain.APIKey, error)
}

// GroupModelCatalog lists the models the key editor offers.
type GroupModelCatalog interface {
	DashboardModels(context.Context) ([]DashboardModel, error)
}

// KeyIssuer issues a new key id and secret: the plaintext, its hash and the
// displayed prefix. The adapter owns secret generation.
type KeyIssuer func() (id, plain, hash, prefix string)

// GroupAdminService lets a group's administrator key read its group and
// manage the group's plain keys. It never reaches administrator routes and
// takes the group from the authenticated key, never from the client.
type GroupAdminService struct {
	store   GroupAdminStore
	reports *KeyUsageReportService
	pages   *KeyPageService
	models  GroupModelCatalog
	issue   KeyIssuer
	now     func() time.Time
}

// NewGroupAdminService builds the use cases; models may be nil, which leaves
// the editor without suggested models.
func NewGroupAdminService(store GroupAdminStore, reports *KeyUsageReportService, pages *KeyPageService,
	models GroupModelCatalog, issue KeyIssuer, now func() time.Time) *GroupAdminService {
	if now == nil {
		now = time.Now
	}
	return &GroupAdminService{store: store, reports: reports, pages: pages, models: models, issue: issue, now: now}
}

// Group is the step "authenticate the key and require the flag" (R4): the
// group of a key that currently administers it, or ErrGroupAdminRequired.
// The report session has already revalidated the key itself.
func (s *GroupAdminService) Group(admin domain.APIKey) (string, error) {
	if !admin.IsGroupAdmin() {
		return "", domain.ErrGroupAdminRequired
	}
	return *admin.GroupID, nil
}

// Role is the session role of an authenticated key and, for a group
// administrator, its group (R3).
func (s *GroupAdminService) Role(ctx context.Context, key domain.APIKey) (string, *domain.GroupAdminGroupRef, error) {
	groupID, err := s.Group(key)
	if err != nil {
		return "owner", nil, nil
	}
	group, err := s.store.GetGroup(ctx, groupID)
	if err != nil {
		return "", nil, err
	}
	return "group_admin", &domain.GroupAdminGroupRef{ID: group.ID, Name: group.Name}, nil
}

// Summary is GET /api/key-reports/group (R5): the group's period report
// restricted to its keys, every key with what its administrator edits, the
// group's remaining pool and the editor's models, in a fixed number of reads.
// The period is validated like the key page's.
func (s *GroupAdminService) Summary(ctx context.Context, admin domain.APIKey, p KeyPageParams) (domain.GroupAdminSummary, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	now := s.now().UTC()
	// The period is the key page's, so the summary and a key's page accept
	// and refuse the same ranges.
	if _, err := newKeyPagePeriod(p, now); err != nil {
		return domain.GroupAdminSummary{}, err
	}
	report, err := s.reports.Report(ctx, KeyUsageReportParams{StartDate: p.StartDate, EndDate: p.EndDate, Location: p.Location, GroupIDs: []string{groupID}})
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	group, err := s.store.GetGroup(ctx, groupID)
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	entities, err := s.store.OverviewEntities(ctx, now)
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	settings, err := s.store.GroupKeySettings(ctx, groupID)
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	history, err := s.store.RecentAccountQuotaHistory(ctx, now.Add(-keyPageHistoryWindow), now)
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	checks, err := s.store.ModelChecks(ctx, "")
	if err != nil {
		return domain.GroupAdminSummary{}, err
	}
	summary := domain.GroupAdminSummary{GeneratedAt: now, Period: report.Period, Summary: report.Summary, Previous: report.Previous,
		Daily: make([]domain.GroupAdminDay, 0, len(report.Daily)), Keys: []domain.GroupAdminKey{},
		Pool: keyPagePool(&groupID, entities, history, now), Models: []string{}}
	// Daily totals only: the report's per-key series points have no names here.
	for _, day := range report.Daily {
		summary.Daily = append(summary.Daily, domain.GroupAdminDay{Date: day.Date, Total: day.Total})
	}
	members := []domain.Account{}
	for _, entry := range membersOfGroup(entities, groupID) {
		members = append(members, entry.Account)
	}
	summary.Group = domain.GroupAdminGroup{ID: group.ID, Name: group.Name, Limits: nonNilRules(group.Limits),
		AccountCount: len(members), SubstitutedModels: checks.InGroup(members, now)}
	measured := make(map[string]domain.KeyReportRow, len(report.Keys))
	for _, row := range report.Keys {
		measured[row.ID] = row
	}
	for _, key := range entities.Keys {
		if key.GroupID == nil || *key.GroupID != groupID {
			continue
		}
		row := groupAdminKeyOf(key, settings[key.ID], admin, now)
		measures := measured[key.ID].Measures
		row.Measures, row.MaxLimitPercent = &measures, measured[key.ID].MaxLimitPercent
		summary.Keys = append(summary.Keys, row)
	}
	if s.models != nil {
		models, err := s.models.DashboardModels(ctx)
		if err != nil {
			return domain.GroupAdminSummary{}, err
		}
		for _, model := range models {
			summary.Models = append(summary.Models, model.ID)
		}
	}
	return summary, nil
}

// groupAdminKeyOf projects one key of the snapshot with its settings.
func groupAdminKeyOf(key domain.OverviewKey, settings domain.APIKey, admin domain.APIKey, now time.Time) domain.GroupAdminKey {
	return domain.GroupAdminKey{ID: key.ID, Name: key.Name, Prefix: key.Prefix, Status: key.Status(now), ParentID: key.ParentID,
		GroupAdmin: key.GroupAdmin, IsCurrent: key.ID == admin.ID, Editable: key.ParentID == nil && !key.GroupAdmin,
		ExpiresAt: key.ExpiresAt, LastUsedAt: key.LastUsedAt, CreatedAt: key.CreatedAt,
		AllowedModels: nonNilStrings(settings.AllowedModels), AllowedReasoningEfforts: nonNilStrings(settings.AllowedReasoningEfforts),
		LimitOverrides: nonNilRules(settings.LimitOverrides), RequestPool: settings.RequestPool}
}

// membersOfGroup are the snapshot's accounts that are members of the group.
func membersOfGroup(entities domain.OverviewEntities, groupID string) []domain.OverviewAccount {
	var accounts []domain.OverviewAccount
	for _, entry := range entities.Accounts {
		if slices.Contains(entry.GroupIDs, groupID) {
			accounts = append(accounts, entry)
		}
	}
	return accounts
}

// Accounts is GET /api/key-reports/group/accounts (R6): each account of the
// group with a masked label, its plan, effective status, quota windows and the
// models it gets a substitute for (R18), without any identifier.
func (s *GroupAdminService) Accounts(ctx context.Context, admin domain.APIKey) ([]domain.GroupAdminAccount, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	entities, err := s.store.OverviewEntities(ctx, now)
	if err != nil {
		return nil, err
	}
	checks, err := s.store.ModelChecks(ctx, "")
	if err != nil {
		return nil, err
	}
	accounts := []domain.GroupAdminAccount{}
	for _, entry := range membersOfGroup(entities, groupID) {
		account := entry.Account
		row := domain.GroupAdminAccount{Label: domain.MaskedAccountLabel(account), Kind: "chatgpt", PlanType: account.PlanType,
			Status:            string(EffectiveAccountQuotaStatus(account, entry.Quotas, entry.Credits, entry.RefusalAt, now)),
			SubstitutedModels: []domain.GroupAdminSubstitutedModel{}}
		if account.Kind == domain.AccountExternal {
			row.Kind, row.PlanType = "source", ""
		}
		primary, long := selectionQuotaWindows(account, entry.Quotas)
		row.Primary, row.Secondary = groupAdminWindow(primary, now), groupAdminWindow(long, now)
		for _, check := range checks.Substituted(account.ID, account.Generation, now) {
			row.SubstitutedModels = append(row.SubstitutedModels, domain.GroupAdminSubstitutedModel{Model: check.Model, Since: check.ChangedAt, CheckedAt: check.SentAt})
		}
		accounts = append(accounts, row)
	}
	slices.SortStableFunc(accounts, func(a, b domain.GroupAdminAccount) int { return strings.Compare(a.Label, b.Label) })
	return accounts, nil
}

func groupAdminWindow(quota *domain.AccountQuota, now time.Time) *domain.GroupAdminWindow {
	if quota == nil {
		return nil
	}
	used, reset := quotaSelectionValue(quota.UsedPercent, quota.ResetAt, now)
	return &domain.GroupAdminWindow{UsedPercent: used, ResetAt: reset}
}

// KeyPage is the extended key page of a key of the group (R7).
func (s *GroupAdminService) KeyPage(ctx context.Context, admin domain.APIKey, keyID string, p KeyPageParams) (domain.KeyPageResponse, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.KeyPageResponse{}, err
	}
	key, err := s.groupKey(ctx, groupID, keyID)
	if err != nil {
		return domain.KeyPageResponse{}, err
	}
	return s.pages.GroupAdminPage(ctx, groupID, key, p)
}

// Requests is one page of a group key's requests with labelled accounts (R7).
func (s *GroupAdminService) Requests(ctx context.Context, admin domain.APIKey, keyID string, p KeyRequestsParams) (domain.KeyRequestsResponse, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.KeyRequestsResponse{Items: []domain.KeyRequestRow{}}, err
	}
	return s.pages.GroupAdminRequests(ctx, groupID, keyID, p)
}

// groupKey loads a key as it serves (a fork with its parent's group) and
// answers ErrKeyNotInGroup for internal, deleted and other groups' keys.
func (s *GroupAdminService) groupKey(ctx context.Context, groupID, keyID string) (domain.APIKey, error) {
	if keyID == "" || domain.IsInternalKey(keyID) {
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	key, err := s.store.GetAPIKey(ctx, keyID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	if err != nil {
		return domain.APIKey{}, err
	}
	if key.GroupID == nil || *key.GroupID != groupID {
		return domain.APIKey{}, domain.ErrKeyNotInGroup
	}
	return key, nil
}

// editableKey is the step "load the target and check it is editable" of use
// case 3 (R10): a plain key of the group, neither a fork nor a group
// administrator, in its stored form. It answers early; the store checks the
// key again in the write transaction (SaveGroupKey, DeleteGroupKey).
func (s *GroupAdminService) editableKey(ctx context.Context, groupID, keyID string) (domain.APIKey, error) {
	serving, err := s.groupKey(ctx, groupID, keyID)
	if err != nil {
		return domain.APIKey{}, err
	}
	if serving.Fork != nil || serving.GroupAdmin {
		return domain.APIKey{}, domain.ErrKeyProtected
	}
	return s.store.GetStoredAPIKey(ctx, keyID)
}

// GroupKeyChange applies a validated, whitelisted write body to a key.
type GroupKeyChange func(*domain.APIKey) error

// CreateKey creates a key in the administrator's group (R9, R11): the
// creator's source scope and administrator-only settings, then the change.
// It returns the stored key and the plaintext secret, shown once.
func (s *GroupAdminService) CreateKey(ctx context.Context, admin domain.APIKey, change GroupKeyChange) (domain.GroupAdminKey, string, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	now := s.now().UTC()
	id, plain, hash, prefix := s.issue()
	key := domain.APIKey{ID: id, KeyHash: hash, KeyPrefix: prefix, IsActive: true, CreatedAt: now, GroupID: &groupID,
		AccountAssignmentScopeEnabled: true,
		SourceAssignmentScopeEnabled:  admin.SourceAssignmentScopeEnabled, AssignedSourceIDs: slices.Clone(admin.AssignedSourceIDs),
		UsageSections: admin.UsageSections, TrafficClass: admin.TrafficClass,
		TransportPolicyOverride: admin.TransportPolicyOverride, EnforcedServiceTier: admin.EnforcedServiceTier}
	if key.TrafficClass == "" {
		key.TrafficClass = "foreground"
	}
	if err := change(&key); err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	if err := s.store.CreateGroupKey(ctx, admin, key, now); err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	stored, err := s.store.GetStoredAPIKey(ctx, id)
	if err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	return s.view(stored, admin), plain, nil
}

// UpdateKey applies change to an editable key of the group (R9, R10).
func (s *GroupAdminService) UpdateKey(ctx context.Context, admin domain.APIKey, keyID string, change GroupKeyChange) (domain.GroupAdminKey, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.GroupAdminKey{}, err
	}
	prior, err := s.editableKey(ctx, groupID, keyID)
	if err != nil {
		return domain.GroupAdminKey{}, err
	}
	key := prior
	if err := change(&key); err != nil {
		return domain.GroupAdminKey{}, err
	}
	if err := s.store.SaveGroupKey(ctx, admin, prior, key, s.now().UTC()); err != nil {
		return domain.GroupAdminKey{}, err
	}
	stored, err := s.store.GetStoredAPIKey(ctx, keyID)
	if err != nil {
		return domain.GroupAdminKey{}, err
	}
	return s.view(stored, admin), nil
}

// RegenerateKey issues a new secret for an editable key of the group (R9);
// the old secret and its report sessions stop working.
func (s *GroupAdminService) RegenerateKey(ctx context.Context, admin domain.APIKey, keyID string) (domain.GroupAdminKey, string, error) {
	groupID, err := s.Group(admin)
	if err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	prior, err := s.editableKey(ctx, groupID, keyID)
	if err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	key := prior
	_, plain, hash, prefix := s.issue()
	key.KeyHash, key.KeyPrefix = hash, prefix
	if err := s.store.SaveGroupKey(ctx, admin, prior, key, s.now().UTC()); err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	stored, err := s.store.GetStoredAPIKey(ctx, keyID)
	if err != nil {
		return domain.GroupAdminKey{}, "", err
	}
	return s.view(stored, admin), plain, nil
}

// DeleteKey deletes an editable key of the group with its forks (R9); its
// request history stays.
func (s *GroupAdminService) DeleteKey(ctx context.Context, admin domain.APIKey, keyID string) error {
	groupID, err := s.Group(admin)
	if err != nil {
		return err
	}
	if _, err := s.editableKey(ctx, groupID, keyID); err != nil {
		return err
	}
	return s.store.DeleteGroupKey(ctx, admin, keyID)
}

// view is a stored key as its group administrator sees it after a write.
func (s *GroupAdminService) view(key domain.APIKey, admin domain.APIKey) domain.GroupAdminKey {
	status := domain.OverviewKey{IsActive: key.IsActive, ExpiresAt: key.ExpiresAt}.Status(s.now().UTC())
	return domain.GroupAdminKey{ID: key.ID, Name: key.Name, Prefix: key.KeyPrefix, Status: status, GroupAdmin: key.GroupAdmin,
		IsCurrent: key.ID == admin.ID, Editable: key.Fork == nil && !key.GroupAdmin, ExpiresAt: key.ExpiresAt,
		LastUsedAt: key.LastUsedAt, CreatedAt: key.CreatedAt, AllowedModels: nonNilStrings(key.AllowedModels),
		AllowedReasoningEfforts: nonNilStrings(key.AllowedReasoningEfforts), LimitOverrides: nonNilRules(key.LimitOverrides),
		RequestPool: key.RequestPool}
}
