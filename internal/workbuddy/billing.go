package workbuddy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cnCheckinStatusPath      = "/v2/billing/meter/checkin-activity-status"
	cnDailyCheckinPath       = "/v2/billing/meter/daily-checkin"
	intlHeatmapPath          = "/activity/growth/heatmap"
	intlReportPath           = "/v2/report"
	resourceSummaryPath      = "/billing/meter/get-user-resource-summary"
	resourcePaidPackagesPath = "/billing/meter/get-user-resource-paid-packages"
	resourceFreePackagesPath = "/billing/meter/get-user-resource-free-packages"
	enterpriseUsagePath      = "/billing/meter/get-enterprise-user-usage"
)

var (
	paidPackageCodes = []string{
		"TCACA_code_002_AkiJS3ZHF5",
		"TCACA_code_005_maRGyrHhw1",
		"TCACA_code_003_FAnt7lcmRT",
		"TCACA_code_023_4xbGhMrE6q",
		"TCACA_code_026_BaESVICNoi",
		"TCACA_code_027_0FCGVA6vSa",
		"TCACA_code_043_6oIkxT7Z0S",
		"TCACA_code_009_0XmEQc2xOf",
		"TCACA_code_038_OhvqZtiPKr",
		"TCACA_code_036_lupO5WgNdG",
	}
	freePackageCodes = []string{
		"TCACA_code_001_PqouKr6QWV",
		"TCACA_code_008_cfWoLwvjU4",
		"TCACA_code_035_ArVxJcGDsm",
		"TCACA_code_006_DbXS0lrypC",
		"TCACA_code_039_KRcQj7wUat",
		"TCACA_code_040_mi9rCYg46x",
		"TCACA_code_007_nzdH5h4Nl0",
		"TCACA_code_028_NtpWi0jzXs",
		"TCACA_code_037_WxOD3MpI2o",
		"TCACA_code_029_6wCGEWquYy",
		"TCACA_code_030_BjSt89qTvr",
	}
	planPackageCodes = map[string]bool{
		"TCACA_code_002_AkiJS3ZHF5": true,
		"TCACA_code_005_maRGyrHhw1": true,
		"TCACA_code_003_FAnt7lcmRT": true,
		"TCACA_code_023_4xbGhMrE6q": true,
		"TCACA_code_026_BaESVICNoi": true,
		"TCACA_code_027_0FCGVA6vSa": true,
		"TCACA_code_043_6oIkxT7Z0S": true,
		"TCACA_code_035_ArVxJcGDsm": true,
		"TCACA_code_039_KRcQj7wUat": true,
		"TCACA_code_040_mi9rCYg46x": true,
	}
	extraPackageCodes = map[string]bool{
		"TCACA_code_028_NtpWi0jzXs": true,
		"TCACA_code_037_WxOD3MpI2o": true,
		"TCACA_code_009_0XmEQc2xOf": true,
		"TCACA_code_038_OhvqZtiPKr": true,
		"TCACA_code_036_lupO5WgNdG": true,
		"TCACA_code_007_nzdH5h4Nl0": true,
		"TCACA_code_029_6wCGEWquYy": true,
		"TCACA_code_030_BjSt89qTvr": true,
	}
	extraAIPackageCodes = map[string]bool{
		"TCACA_code_008_cfWoLwvjU4": true,
		"TCACA_code_006_DbXS0lrypC": true,
	}
	freeMonPackageCode = "TCACA_code_008_cfWoLwvjU4"
	dailyPackageCode   = "TCACA_code_001_PqouKr6QWV"
)

var beijingLocation = time.FixedZone("Asia/Shanghai", 8*3600)

// QuotaPackageInfo describes one active credit bucket or package.
type QuotaPackageInfo struct {
	Code        string  `json:"code"`
	Name        string  `json:"name,omitempty"`
	Category    string  `json:"category"` // plan | extra | enterprise | unknown
	Total       float64 `json:"total"`
	Used        float64 `json:"used"`
	Remaining   float64 `json:"remaining"`
	ExpiresAt   string  `json:"expires_at,omitempty"`
	CycleEndsAt string  `json:"cycle_ends_at,omitempty"`
	IsSlice     bool    `json:"is_slice,omitempty"`
}

// QuotaSnapshot captures normalized account quota and credit balances.
type QuotaSnapshot struct {
	Site        string             `json:"site"`
	Scope       string             `json:"scope"` // personal | enterprise
	PlanCode    string             `json:"plan_code,omitempty"`
	PlanName    string             `json:"plan_name,omitempty"`
	IsPaid      bool               `json:"is_paid"`
	PlanTotal   float64            `json:"plan_total"`
	PlanUsed    float64            `json:"plan_used"`
	PlanRemain  float64            `json:"plan_remain"`
	ExtraTotal  float64            `json:"extra_total"`
	ExtraUsed   float64            `json:"extra_used"`
	ExtraRemain float64            `json:"extra_remain"`
	Total       float64            `json:"total"`
	Used        float64            `json:"used"`
	Remaining   float64            `json:"remaining"`
	ResetsAt    string             `json:"resets_at,omitempty"`
	ExpiringAt  string             `json:"expiring_at,omitempty"`
	ExpiringAmt float64            `json:"expiring_amount,omitempty"`
	Packages    []QuotaPackageInfo `json:"packages,omitempty"`
	FetchedAt   time.Time          `json:"fetched_at"`
}

// DailyActionResult captures the result of a CN check-in or Global daily growth bonus probe/trigger.
type DailyActionResult struct {
	AuthIndex   string    `json:"auth_index"`
	AuthID      string    `json:"auth_id"`
	Label       string    `json:"label,omitempty"`
	Site        string    `json:"site"`
	Kind        string    `json:"kind"`    // checkin | daily_bonus
	Outcome     string    `json:"outcome"` // claimed | done | lit | already_lit | inactive | ineligible | skipped | failed
	Credit      float64   `json:"credit,omitempty"`
	StreakDays  int       `json:"streak_days,omitempty"`
	TodayScore  int       `json:"today_score,omitempty"`
	TodayDate   string    `json:"today_date,omitempty"`
	Message     string    `json:"message,omitempty"`
	PerformedAt time.Time `json:"performed_at"`
	attempted   bool
}

// AccountBillingSnapshot caches the latest quota and daily action status for one credential.
type AccountBillingSnapshot struct {
	Quota       *QuotaSnapshot     `json:"quota,omitempty"`
	DailyStatus *DailyActionResult `json:"daily_status,omitempty"`
}

// QuotaDescribeResponse describes supported quota providers for CPA QuotaProvider RPC.
type QuotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
	SupportsReset      bool     `json:"supports_reset,omitempty"`
}

type QuotaFetchRequest struct {
	AuthIndex      string            `json:"auth_index"`
	AuthID         string            `json:"auth_id"`
	Provider       string            `json:"provider"`
	StorageJSON    []byte            `json:"storage_json,omitempty"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
	Attributes     map[string]string `json:"attributes,omitempty"`
	HostCallbackID string            `json:"host_callback_id,omitempty"`
}

type QuotaSubscription struct {
	Plan     string `json:"plan,omitempty"`
	TierName string `json:"tierName,omitempty"`
	TierID   string `json:"tierId,omitempty"`
}

type QuotaMetric struct {
	Key      string  `json:"key"`
	Label    string  `json:"label"`
	Value    float64 `json:"value"`
	Unit     string  `json:"unit,omitempty"`
	Format   string  `json:"format,omitempty"`
	Currency string  `json:"currency,omitempty"`
}

type QuotaGroup struct {
	DisplayName string        `json:"displayName,omitempty"`
	Buckets     []QuotaBucket `json:"buckets,omitempty"`
}

type QuotaBucket struct {
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

type QuotaFetchResponse struct {
	Subscription       *QuotaSubscription `json:"subscription,omitempty"`
	Summary            []QuotaMetric      `json:"summary,omitempty"`
	ServerTimeOffsetMs int64              `json:"serverTimeOffsetMs,omitempty"`
	Groups             []QuotaGroup       `json:"groups,omitempty"`
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		val, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
			return fmt.Errorf("invalid numeric string %q", s)
		}
		*f = flexFloat(val)
		return nil
	}
	val, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return fmt.Errorf("invalid numeric value %s", string(trimmed))
	}
	*f = flexFloat(val)
	return nil
}

type apiCallError struct {
	status       int
	code         int
	message      string
	invalidToken bool
	unreadable   bool
	wait         retryWait
}

func (e *apiCallError) Error() string {
	if strings.TrimSpace(e.message) != "" {
		return e.message
	}
	return fmt.Sprintf("WorkBuddy API failed (status=%d code=%d)", e.status, e.code)
}

func (s *Service) accountLock(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acctLocks == nil {
		s.acctLocks = make(map[string]*sync.Mutex)
	}
	m := s.acctLocks[key]
	if m == nil {
		m = &sync.Mutex{}
		s.acctLocks[key] = m
	}
	return m
}

func (s *Service) cacheQuota(authIndex string, snap QuotaSnapshot) {
	if authIndex == "" {
		return
	}
	s.billingMu.Lock()
	defer s.billingMu.Unlock()
	if s.billingCache == nil {
		s.billingCache = make(map[string]AccountBillingSnapshot)
	}
	cur := s.billingCache[authIndex]
	snapCopy := snap
	cur.Quota = &snapCopy
	s.billingCache[authIndex] = cur
}

func (s *Service) cacheDailyStatus(authIndex string, res DailyActionResult) {
	if authIndex == "" {
		return
	}
	s.billingMu.Lock()
	defer s.billingMu.Unlock()
	if s.billingCache == nil {
		s.billingCache = make(map[string]AccountBillingSnapshot)
	}
	cur := s.billingCache[authIndex]
	resCopy := res
	cur.DailyStatus = &resCopy
	s.billingCache[authIndex] = cur
}

func (s *Service) cachedBilling(authIndex string) AccountBillingSnapshot {
	s.billingMu.RLock()
	defer s.billingMu.RUnlock()
	if s.billingCache == nil {
		return AccountBillingSnapshot{}
	}
	cur := s.billingCache[authIndex]
	var out AccountBillingSnapshot
	if cur.Quota != nil {
		q := *cur.Quota
		out.Quota = &q
	}
	if cur.DailyStatus != nil {
		d := *cur.DailyStatus
		out.DailyStatus = &d
	}
	return out
}

func (s *Service) fetchQuotaRPC(ctx context.Context, raw []byte, call func(string, []byte) ([]byte, error)) (QuotaFetchResponse, error) {
	var req QuotaFetchRequest
	if err := decode(raw, &req); err != nil {
		return QuotaFetchResponse{}, err
	}
	if strings.TrimSpace(req.AuthIndex) == "" && len(bytes.TrimSpace(req.StorageJSON)) == 0 {
		return QuotaFetchResponse{}, failure("invalid_request", "auth_index or storage_json is required", 400)
	}
	call = s.bindHostCall(call)
	snap, err := s.FetchAccountQuota(ctx, req.HostCallbackID, call, req.AuthIndex, req.StorageJSON)
	if err != nil {
		return QuotaFetchResponse{}, err
	}
	return quotaSnapshotToRPC(snap), nil
}

// FetchAccountQuota queries WorkBuddy quota and package balances for a credential.
func (s *Service) FetchAccountQuota(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), authIndex string, inlineStorage []byte) (QuotaSnapshot, error) {
	rec, err := s.resolveAuthRecord(ctx, callbackID, call, authIndex, inlineStorage)
	if err != nil {
		return QuotaSnapshot{}, err
	}
	lockKey := rec.AuthIndex
	if lockKey == "" {
		lockKey = rec.Auth.ID
	}
	mu := s.accountLock(lockKey)
	mu.Lock()
	defer mu.Unlock()

	snap, nextRec, err := s.fetchQuotaWithRefresh(ctx, callbackID, call, rec)
	if err != nil {
		return QuotaSnapshot{}, err
	}
	s.cacheQuota(nextRec.AuthIndex, snap)
	return snap, nil
}

func (s *Service) fetchQuotaWithRefresh(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (QuotaSnapshot, hostAuthRecord, error) {
	snap, err := s.fetchQuotaForRecord(ctx, callbackID, call, rec, time.Now())
	if err != nil && isAPIUnauthorized(err) {
		if refreshed, rErr := s.refreshAndSaveRecord(ctx, callbackID, call, rec); rErr == nil {
			rec = refreshed
			snap, err = s.fetchQuotaForRecord(ctx, callbackID, call, rec, time.Now())
		}
	}
	if err != nil {
		return QuotaSnapshot{}, rec, toPublicError(err)
	}
	return snap, rec, nil
}

type summaryPackageDTO struct {
	PackageCode         string    `json:"PackageCode"`
	PackageName         string    `json:"PackageName"`
	CycleTotalCapacity  flexFloat `json:"CycleTotalCapacity"`
	CycleUsedCapacity   flexFloat `json:"CycleUsedCapacity"`
	CycleRemainCapacity flexFloat `json:"CycleRemainCapacity"`
}

type creditGroupDTO struct {
	Kind                string    `json:"Kind"`
	CycleTotalCapacity  flexFloat `json:"CycleTotalCapacity"`
	CycleUsedCapacity   flexFloat `json:"CycleUsedCapacity"`
	CycleRemainCapacity flexFloat `json:"CycleRemainCapacity"`
}

type resourceSummaryDTO struct {
	IsPaidUser              bool                `json:"IsPaidUser"`
	SubscriptionPackageCode string              `json:"SubscriptionPackageCode"`
	SubscriptionPackageName string              `json:"SubscriptionPackageName"`
	Packages                []summaryPackageDTO `json:"Packages"`
	CreditGroups            []creditGroupDTO    `json:"CreditGroups"`
}

type slicePeriodDetailDTO struct {
	SlicePeriodCapacitySizePrecise   flexFloat `json:"SlicePeriodCapacitySizePrecise"`
	SlicePeriodCapacityRemainPrecise flexFloat `json:"SlicePeriodCapacityRemainPrecise"`
}

type resourcePackageDTO struct {
	PackageCode              string                 `json:"PackageCode"`
	PackageName              string                 `json:"PackageName"`
	CapacityType             json.RawMessage        `json:"CapacityType"`
	DeductionEndTime         json.RawMessage        `json:"DeductionEndTime"`
	ExpiredTime              string                 `json:"ExpiredTime"`
	CycleStartTime           string                 `json:"CycleStartTime"`
	CycleEndTime             string                 `json:"CycleEndTime"`
	CycleCapacitySizePrecise flexFloat              `json:"CycleCapacitySizePrecise"`
	CycleCapacityRemain      flexFloat              `json:"CycleCapacityRemain"`
	CycleCapacityRemainPrec  flexFloat              `json:"CycleCapacityRemainPrecise"`
	SlicePeriodUsageDetails  []slicePeriodDetailDTO `json:"SlicePeriodUsageDetails"`
}

type enterpriseUsageDTO struct {
	LimitNum       flexFloat `json:"limitNum"`
	Credit         flexFloat `json:"credit"`
	CycleStartTime string    `json:"cycleStartTime"`
	CycleResetTime string    `json:"cycleResetTime"`
}

func (s *Service) fetchQuotaForRecord(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord, now time.Time) (QuotaSnapshot, error) {
	scope := "personal"
	if rec.Stored.EnterpriseID != "" {
		scope = "enterprise"
	}
	var summary resourceSummaryDTO
	if _, err := s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodPost, resourceSummaryPath, []byte("{}"), &summary); err != nil {
		return QuotaSnapshot{}, err
	}

	if scope == "enterprise" && len(summary.Packages) == 0 && len(summary.CreditGroups) == 0 {
		var ent enterpriseUsageDTO
		if _, err := s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodPost, enterpriseUsagePath, []byte("{}"), &ent); err != nil {
			return QuotaSnapshot{}, err
		}
		return buildEnterpriseQuotaSnapshot(rec, ent, now), nil
	}

	packages, pkgErr := s.fetchDetailPackages(ctx, rec, callbackID, call, now)
	if pkgErr != nil && isAPIUnauthorized(pkgErr) {
		return QuotaSnapshot{}, pkgErr
	}
	return buildPersonalQuotaSnapshot(rec, summary, packages, now), nil
}

func (s *Service) fetchDetailPackages(ctx context.Context, rec hostAuthRecord, callbackID string, call func(string, []byte) ([]byte, error), now time.Time) ([]resourcePackageDTO, error) {
	day := now.In(beijingLocation).Format("2006-01-02")
	queries := []struct {
		path string
		body func(page int) map[string]any
	}{
		{
			path: resourcePaidPackagesPath,
			body: func(page int) map[string]any {
				return map[string]any{
					"PackageCodes":  paidPackageCodes,
					"NeedRenewInfo": true,
					"PageNumber":    page,
					"PageSize":      200,
					"Status":        []int{0, 3},
				}
			},
		},
		{
			path: resourceFreePackagesPath,
			body: func(page int) map[string]any {
				return map[string]any{
					"PackageCodes":         freePackageCodes,
					"SlicePeriodStartTime": day + " 00:00:00",
					"SlicePeriodEndTime":   day + " 23:59:59",
					"PageNumber":           page,
					"PageSize":             200,
					"Status":               []int{0, 3},
				}
			},
		},
	}

	var out []resourcePackageDTO
	for _, q := range queries {
		for page := 1; page <= 10; page++ {
			payload, err := json.Marshal(q.body(page))
			if err != nil {
				return out, err
			}
			var pageResp struct {
				Accounts   []resourcePackageDTO `json:"Accounts"`
				TotalCount int                  `json:"TotalCount"`
			}
			if _, err := s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodPost, q.path, payload, &pageResp); err != nil {
				return out, err
			}
			out = append(out, pageResp.Accounts...)
			if len(pageResp.Accounts) < 200 || (pageResp.TotalCount > 0 && len(out) >= pageResp.TotalCount) {
				break
			}
		}
	}
	return out, nil
}

func buildEnterpriseQuotaSnapshot(rec hostAuthRecord, ent enterpriseUsageDTO, now time.Time) QuotaSnapshot {
	total := float64(ent.LimitNum)
	used := float64(ent.Credit)
	remain := math.Max(0, total-used)
	var resetsAt string
	if t, ok := parseBeijingTime(ent.CycleResetTime); ok {
		resetsAt = t.UTC().Format(time.RFC3339)
	}
	snap := QuotaSnapshot{
		Site:       rec.Site.id,
		Scope:      "enterprise",
		PlanName:   "Enterprise",
		IsPaid:     true,
		PlanTotal:  total,
		PlanUsed:   used,
		PlanRemain: remain,
		Total:      total,
		Used:       used,
		Remaining:  remain,
		ResetsAt:   resetsAt,
		FetchedAt:  now.UTC(),
	}
	if total > 0 {
		snap.Packages = []QuotaPackageInfo{{
			Code:        "enterprise",
			Name:        "Enterprise Credits",
			Category:    "enterprise",
			Total:       total,
			Used:        used,
			Remaining:   remain,
			CycleEndsAt: resetsAt,
		}}
	}
	return snap
}

func buildPersonalQuotaSnapshot(rec hostAuthRecord, sum resourceSummaryDTO, packages []resourcePackageDTO, now time.Time) QuotaSnapshot {
	isIntl := rec.Site.id == "workbuddy-ai"
	isPlanCode := func(code string) bool {
		if code == "" {
			return false
		}
		if code == sum.SubscriptionPackageCode || planPackageCodes[code] {
			return true
		}
		return !isIntl && code == freeMonPackageCode
	}
	isExtraCode := func(code string) bool {
		if extraPackageCodes[code] || code == dailyPackageCode {
			return true
		}
		return isIntl && extraAIPackageCodes[code]
	}

	var planTotal, planUsed, extraTotal, extraUsed float64
	hasGroups := false
	hasPlanGroup := false
	hasExtraGroup := false
	for _, g := range sum.CreditGroups {
		if g.CycleTotalCapacity <= 0 && g.CycleUsedCapacity <= 0 && g.CycleRemainCapacity <= 0 {
			continue
		}
		hasGroups = true
		if g.Kind == "plan_base" {
			hasPlanGroup = true
			planTotal += float64(g.CycleTotalCapacity)
			planUsed += float64(g.CycleUsedCapacity)
		} else {
			hasExtraGroup = true
			extraTotal += float64(g.CycleTotalCapacity)
			extraUsed += float64(g.CycleUsedCapacity)
		}
	}

	summedCodes := make(map[string]bool, len(sum.Packages))
	var prepaidRemain float64
	for _, p := range sum.Packages {
		if p.CycleTotalCapacity > 0 {
			isPlan := isPlanCode(p.PackageCode)
			if isPlan && (!hasGroups || !hasPlanGroup) {
				planTotal += float64(p.CycleTotalCapacity)
				planUsed += float64(p.CycleUsedCapacity)
				if p.PackageCode != "" {
					summedCodes[p.PackageCode] = true
				}
			} else if !isPlan && (!hasGroups || !hasExtraGroup) {
				extraTotal += float64(p.CycleTotalCapacity)
				extraUsed += float64(p.CycleUsedCapacity)
				if p.PackageCode != "" {
					summedCodes[p.PackageCode] = true
				}
			} else if p.PackageCode != "" && hasGroups {
				summedCodes[p.PackageCode] = true
			}
		} else if p.CycleRemainCapacity > 0 {
			prepaidRemain += float64(p.CycleRemainCapacity)
		}
	}

	var packageInfos []QuotaPackageInfo
	var soonestExpiry time.Time
	var expiringAmt float64
	var resetsAt string

	for _, p := range packages {
		isSlice := strings.Trim(string(bytes.TrimSpace(p.CapacityType)), `"`) == "4"
		endTime := packageEndTime(p)
		if !endTime.IsZero() && !endTime.After(now) {
			continue
		}

		var pTotal, pRemain float64
		if isSlice && len(p.SlicePeriodUsageDetails) > 0 {
			pTotal = float64(p.SlicePeriodUsageDetails[0].SlicePeriodCapacitySizePrecise)
			pRemain = math.Min(pTotal, float64(p.SlicePeriodUsageDetails[0].SlicePeriodCapacityRemainPrecise))
		} else {
			pTotal = float64(p.CycleCapacitySizePrecise)
			if p.CycleCapacityRemainPrec > 0 {
				pRemain = float64(p.CycleCapacityRemainPrec)
			} else {
				pRemain = float64(p.CycleCapacityRemain)
			}
			if pTotal > 0 {
				pRemain = math.Min(pTotal, pRemain)
			}
		}

		if isExtraCode(p.PackageCode) && !summedCodes[p.PackageCode] && pTotal > 0 {
			extraTotal += pTotal
			extraUsed += math.Max(0, pTotal-pRemain)
		}

		if pRemain > 0 && !endTime.IsZero() && !isSlice && p.PackageCode != dailyPackageCode && (summedCodes[p.PackageCode] || isExtraCode(p.PackageCode)) {
			if soonestExpiry.IsZero() || endTime.Before(soonestExpiry) {
				soonestExpiry = endTime
				expiringAmt = pRemain
			} else if endTime.Equal(soonestExpiry) {
				expiringAmt += pRemain
			}
		}

		if sum.SubscriptionPackageCode != "" && p.PackageCode == sum.SubscriptionPackageCode {
			if cycleEnd, ok := parseBeijingTime(p.CycleEndTime); ok && cycleEnd.After(now) {
				resetsAt = cycleEnd.UTC().Format(time.RFC3339)
			}
		} else if sum.SubscriptionPackageCode == "" && resetsAt == "" && isSlice {
			if cycleEnd, ok := parseBeijingTime(p.CycleEndTime); ok && cycleEnd.After(now) {
				resetsAt = cycleEnd.UTC().Format(time.RFC3339)
			}
		}

		if pTotal > 0 || pRemain > 0 {
			cat := "unknown"
			switch {
			case isPlanCode(p.PackageCode):
				cat = "plan"
			case isExtraCode(p.PackageCode):
				cat = "extra"
			}
			info := QuotaPackageInfo{
				Code:      p.PackageCode,
				Name:      p.PackageName,
				Category:  cat,
				Total:     pTotal,
				Used:      math.Max(0, pTotal-pRemain),
				Remaining: pRemain,
				IsSlice:   isSlice,
			}
			if !endTime.IsZero() {
				info.ExpiresAt = endTime.UTC().Format(time.RFC3339)
			}
			if cycleEnd, ok := parseBeijingTime(p.CycleEndTime); ok {
				info.CycleEndsAt = cycleEnd.UTC().Format(time.RFC3339)
			}
			packageInfos = append(packageInfos, info)
		}
	}

	if prepaidRemain > 0 {
		extraTotal += prepaidRemain
	}

	planRemain := math.Max(0, planTotal-planUsed)
	extraRemain := math.Max(0, extraTotal-extraUsed)
	total := planTotal + extraTotal
	used := planUsed + extraUsed
	remain := math.Max(0, total-used)

	planName := strings.TrimSpace(sum.SubscriptionPackageName)
	if planName == "" {
		if sum.IsPaidUser {
			planName = "Paid"
		} else {
			planName = "Free"
		}
	}
	var expiringAt string
	if !soonestExpiry.IsZero() {
		expiringAt = soonestExpiry.UTC().Format(time.RFC3339)
	}

	return QuotaSnapshot{
		Site:        rec.Site.id,
		Scope:       "personal",
		PlanCode:    sum.SubscriptionPackageCode,
		PlanName:    planName,
		IsPaid:      sum.IsPaidUser,
		PlanTotal:   planTotal,
		PlanUsed:    planUsed,
		PlanRemain:  planRemain,
		ExtraTotal:  extraTotal,
		ExtraUsed:   extraUsed,
		ExtraRemain: extraRemain,
		Total:       total,
		Used:        used,
		Remaining:   remain,
		ResetsAt:    resetsAt,
		ExpiringAt:  expiringAt,
		ExpiringAmt: expiringAmt,
		Packages:    packageInfos,
		FetchedAt:   now.UTC(),
	}
}

func quotaSnapshotToRPC(snap QuotaSnapshot) QuotaFetchResponse {
	tierName := "Free"
	if snap.IsPaid {
		tierName = "Pro"
	}
	if snap.Scope == "enterprise" {
		tierName = "Enterprise"
	}
	resp := QuotaFetchResponse{
		Subscription: &QuotaSubscription{
			Plan:     snap.PlanName,
			TierName: tierName,
			TierID:   snap.PlanCode,
		},
		Summary: []QuotaMetric{
			{Key: "remaining_credits", Label: "Remaining Credits", Value: snap.Remaining, Unit: "credits", Format: "number"},
			{Key: "total_credits", Label: "Total Credits", Value: snap.Total, Unit: "credits", Format: "number"},
			{Key: "used_credits", Label: "Used Credits", Value: snap.Used, Unit: "credits", Format: "number"},
			{Key: "extra_remaining_credits", Label: "Bonus & Check-in Credits", Value: snap.ExtraRemain, Unit: "credits", Format: "number"},
		},
	}

	var buckets []QuotaBucket
	if snap.PlanTotal > 0 {
		buckets = append(buckets, QuotaBucket{
			Window:            "标准额度",
			RemainingFraction: clampFraction(snap.PlanRemain / snap.PlanTotal),
			ResetTime:         snap.ResetsAt,
			Description:       fmt.Sprintf("标准 %.2f / %.2f", snap.PlanRemain, snap.PlanTotal),
		})
	}
	if snap.ExtraTotal > 0 {
		buckets = append(buckets, QuotaBucket{
			Window:            "额外额度",
			RemainingFraction: clampFraction(snap.ExtraRemain / snap.ExtraTotal),
			ResetTime:         snap.ExpiringAt,
			Description:       fmt.Sprintf("额外 %.2f / %.2f", snap.ExtraRemain, snap.ExtraTotal),
		})
	}
	if len(buckets) > 0 {
		resp.Groups = []QuotaGroup{{DisplayName: "WorkBuddy Credits", Buckets: buckets}}
	}
	return resp
}

func clampFraction(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ProbeAccountDailyStatus inspects today's check-in (CN) or growth heatmap (Global) without mutating.
func (s *Service) ProbeAccountDailyStatus(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (DailyActionResult, hostAuthRecord, error) {
	if rec.Site.id == "workbuddy" {
		res, nextRec, err := s.probeCNCheckin(ctx, callbackID, call, rec)
		if err == nil {
			s.cacheDailyStatus(nextRec.AuthIndex, res)
		}
		return res, nextRec, err
	}
	res, nextRec, err := s.probeGlobalHeatmap(ctx, callbackID, call, rec)
	if err == nil {
		s.cacheDailyStatus(nextRec.AuthIndex, res)
	}
	return res, nextRec, err
}

// RunAccountCheckin executes CN daily check-in (100 credits) for a domestic WorkBuddy credential.
func (s *Service) RunAccountCheckin(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), authIndex string) (DailyActionResult, error) {
	rec, err := s.resolveAuthRecord(ctx, callbackID, call, authIndex, nil)
	if err != nil {
		return DailyActionResult{}, err
	}
	return s.runAccountCheckinRecord(ctx, callbackID, call, rec), nil
}

func (s *Service) runAccountCheckinRecord(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) DailyActionResult {
	mu := s.accountLock(rec.AuthIndex)
	mu.Lock()
	defer mu.Unlock()

	if rec.Site.id != "workbuddy" {
		return DailyActionResult{
			AuthIndex:   rec.AuthIndex,
			AuthID:      rec.Auth.ID,
			Label:       rec.Auth.Label,
			Site:        rec.Site.id,
			Kind:        "checkin",
			Outcome:     "skipped",
			Message:     "国内每日签到仅适用于 WorkBuddy 国内版账号",
			PerformedAt: time.Now().UTC(),
		}
	}

	res, nextRec := s.executeCNCheckin(ctx, callbackID, call, rec)
	if res.attempted && (res.Outcome == "pending" || res.Outcome == "failed") {
		emitRiskEvent(call, callbackID, riskEvent{Operation: "daily_checkin", Site: rec.Site.id, Decision: "write_uncertain", Count: 1, DurationMs: 0, TraceID: riskTraceID()})
	}
	s.cacheDailyStatus(nextRec.AuthIndex, res)
	if res.Outcome == "claimed" || res.Outcome == "done" {
		if snap, _, qErr := s.fetchQuotaWithRefresh(ctx, callbackID, call, nextRec); qErr == nil {
			s.cacheQuota(nextRec.AuthIndex, snap)
		}
	}
	return res
}

// dailyWriteSubmission carries one verified mutation from its probe to the
// actual host submission boundary. A read never reserves a ledger entry.
type dailyWriteSubmission struct {
	ledger      *writeLedger
	authID      string
	action      string
	heatmapDate string
	key         string
	state       string
	sentAt      time.Time
}

func (w *dailyWriteSubmission) reserve(rec hostAuthRecord, now time.Time) error {
	if rec.Auth.ID != w.authID || rec.Auth.Disabled {
		return failure("account_unavailable", "WorkBuddy account is no longer eligible for this operation", 409)
	}
	if w.action == "daily_bonus" && w.heatmapDate != dailyWriteDate(now) {
		return errDailyBusinessDayChanged
	}
	key := writeLedgerKey(w.authID, w.action, now)
	state, err := w.ledger.begin(key, now)
	if err != nil {
		return err
	}
	w.state = state
	if state == "started" {
		w.key = key
	}
	return nil
}

func (w *dailyWriteSubmission) markSent(now time.Time) error {
	if w.key != writeLedgerKey(w.authID, w.action, now) {
		return errDailyBusinessDayChanged
	}
	w.sentAt = now
	return nil
}

func (w *dailyWriteSubmission) settle(res DailyActionResult) DailyActionResult {
	if w.key == "" {
		return res
	}
	status := ""
	if res.attempted {
		status = "uncertain"
		switch res.Outcome {
		case "claimed", "done", "lit":
			status = "confirmed"
		case "ineligible", "inactive":
			status = ""
		}
	}
	if err := w.ledger.settle(w.key, status, time.Now()); err != nil {
		res.Outcome = "failed"
		res.Credit = 0
		res.Message = "写入结果未能持久记录，请人工核对"
	}
	return res
}

func (w *dailyWriteSubmission) result(res DailyActionResult, err error) DailyActionResult {
	res.attempted = !w.sentAt.IsZero()
	res.PerformedAt = time.Now().UTC()
	if err == nil {
		return res
	}
	res.Outcome = "failed"
	res.Credit = 0
	switch w.state {
	case "confirmed":
		res.Outcome = "done"
		res.Message = "今日已提交并确认，未重复发送"
		if w.action == "daily_bonus" {
			res.Outcome = "already_lit"
			res.Message = "今日已点亮并确认，未重复发送"
		}
	case "pending":
		res.Message = "此前提交结果不确定，已阻止重复发送，请人工核对"
	default:
		switch {
		case res.attempted:
			res.Message = "提交结果无法确认，请人工核对"
		case errors.Is(err, errDailyBusinessDayChanged):
			res.Message = "提交前业务日期已变化，未发送写请求"
		default:
			if detail, ok := errors.AsType[*Error](err); ok && detail.Code == "write_ledger_unavailable" {
				res.Message = "写入账本不可用，未发送写请求，请人工核对"
			} else {
				res.Message = "未发送写请求，请检查账号或活动状态"
			}
		}
	}
	return res
}

// RunAccountDailyBonus executes Global growth center daily bonus (30/50 credits) via heatmap probe + /v2/report.
func (s *Service) RunAccountDailyBonus(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), authIndex string) (DailyActionResult, error) {
	rec, err := s.resolveAuthRecord(ctx, callbackID, call, authIndex, nil)
	if err != nil {
		return DailyActionResult{}, err
	}
	return s.runAccountDailyBonusRecord(ctx, callbackID, call, rec), nil
}

func (s *Service) runAccountDailyBonusRecord(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) DailyActionResult {
	mu := s.accountLock(rec.AuthIndex)
	mu.Lock()
	defer mu.Unlock()

	if rec.Site.id != "workbuddy-ai" {
		return DailyActionResult{
			AuthIndex:   rec.AuthIndex,
			AuthID:      rec.Auth.ID,
			Label:       rec.Auth.Label,
			Site:        rec.Site.id,
			Kind:        "daily_bonus",
			Outcome:     "skipped",
			Message:     "国际成长中心每日点亮仅适用于 WorkBuddy AI 国际版账号",
			PerformedAt: time.Now().UTC(),
		}
	}

	res, nextRec := s.executeGlobalDailyBonus(ctx, callbackID, call, rec)
	if res.attempted && (res.Outcome == "pending" || res.Outcome == "failed") {
		emitRiskEvent(call, callbackID, riskEvent{Operation: "daily_bonus", Site: rec.Site.id, Decision: "write_uncertain", Count: 1, DurationMs: 0, TraceID: riskTraceID()})
	}
	s.cacheDailyStatus(nextRec.AuthIndex, res)
	return res
}

type cnCheckinStatusDTO struct {
	Active           bool      `json:"active"`
	TodayCheckedIn   bool      `json:"today_checked_in"`
	TodayCheckedInCC bool      `json:"todayCheckedIn"`
	TodayCredit      flexFloat `json:"today_credit"`
	DailyCredit      flexFloat `json:"daily_credit"`
	StreakDays       int       `json:"streak_days"`
}

type cnCheckinResultDTO struct {
	Credit     flexFloat `json:"credit"`
	StreakDays int       `json:"streak_days"`
}

func (s *Service) probeCNCheckin(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (DailyActionResult, hostAuthRecord, error) {
	now := time.Now().UTC()
	res := DailyActionResult{
		AuthIndex:   rec.AuthIndex,
		AuthID:      rec.Auth.ID,
		Label:       rec.Auth.Label,
		Site:        rec.Site.id,
		Kind:        "checkin",
		PerformedAt: now,
	}
	var st cnCheckinStatusDTO
	_, err := s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodPost, cnCheckinStatusPath, []byte("{}"), &st)
	if err != nil && isAPIUnauthorized(err) {
		if refreshed, rErr := s.refreshAndSaveRecord(ctx, callbackID, call, rec); rErr == nil {
			rec = refreshed
			_, err = s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodPost, cnCheckinStatusPath, []byte("{}"), &st)
		}
	}
	if err != nil {
		if apiErr, ok := err.(*apiCallError); ok && apiErr.code == 1001 {
			res.Outcome = "done"
			res.Message = "今日已签到"
			return res, rec, nil
		}
		return res, rec, err
	}
	if !st.Active {
		res.Outcome = "inactive"
		res.Message = "当前签到活动未开启"
		return res, rec, nil
	}
	checked := st.TodayCheckedIn || st.TodayCheckedInCC
	credit := float64(st.TodayCredit)
	if credit <= 0 {
		credit = float64(st.DailyCredit)
	}
	res.Credit = credit
	res.StreakDays = st.StreakDays
	if checked {
		res.Outcome = "done"
		res.Message = "今日已签到"
	} else {
		res.Outcome = "pending"
		res.Message = "今日待签到"
	}
	return res, rec, nil
}

func (s *Service) executeCNCheckin(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (DailyActionResult, hostAuthRecord) {
	w := dailyWriteSubmission{ledger: s.ledger, authID: rec.Auth.ID, action: "checkin"}
	res, rec, err := s.probeCNCheckin(ctx, callbackID, call, rec)
	if err != nil {
		res.Outcome = "failed"
		res.Message = "未能确认签到状态，未发送写请求"
		return res, rec
	}
	if res.Outcome != "pending" {
		return res, rec
	}

	var got cnCheckinResultDTO
	_, err = s.callBillingAPI(ctx, rec, callbackID, call, http.MethodPost, cnDailyCheckinPath, []byte("{}"), &got, &w)
	res = w.result(res, err)
	if err == nil {
		res.Outcome = "claimed"
		res.Credit = float64(got.Credit)
		res.StreakDays = got.StreakDays
		res.Message = fmt.Sprintf("签到成功，获得 %.0f 积分", res.Credit)
	} else if res.attempted {
		switch dailyRejectionCode(cnDailyCheckinPath, err) {
		case 1001, 10001:
			res.Outcome = "done"
			res.Message = "今日已签到"
		case 1002:
			res.Outcome = "ineligible"
			res.Message = "当前账号暂不具备签到资格"
		case 1003:
			res.Outcome = "inactive"
			res.Message = "当前签到活动未开启"
		}
	}
	return w.settle(res), rec
}

type heatmapCellDTO struct {
	Date        string `json:"date"`
	Score       *int   `json:"score"`
	HasNewBuddy bool   `json:"has_new_buddy"`
}

type heatmapDTO struct {
	Cells []heatmapCellDTO `json:"cells"`
}

func (s *Service) probeGlobalHeatmap(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (DailyActionResult, hostAuthRecord, error) {
	now := time.Now().UTC()
	res := DailyActionResult{
		AuthIndex:   rec.AuthIndex,
		AuthID:      rec.Auth.ID,
		Label:       rec.Auth.Label,
		Site:        rec.Site.id,
		Kind:        "daily_bonus",
		PerformedAt: now,
	}
	var hm heatmapDTO
	_, err := s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodGet, intlHeatmapPath, nil, &hm)
	if err != nil && isAPIUnauthorized(err) {
		if refreshed, rErr := s.refreshAndSaveRecord(ctx, callbackID, call, rec); rErr == nil {
			rec = refreshed
			_, err = s.callWorkBuddyAPI(ctx, rec, callbackID, call, http.MethodGet, intlHeatmapPath, nil, &hm)
		}
	}
	if err != nil {
		return res, rec, err
	}
	today := dailyWriteDate(time.Now())
	var cell *heatmapCellDTO
	for i := range hm.Cells {
		if hm.Cells[i].Date == today {
			if cell != nil {
				return res, rec, errDailyBusinessDayChanged
			}
			cell = &hm.Cells[i]
		}
	}
	if cell == nil || cell.Score == nil || *cell.Score < 0 {
		return res, rec, errDailyBusinessDayChanged
	}
	res.TodayDate = today
	res.TodayScore = *cell.Score
	if res.TodayScore > 0 {
		res.Outcome = "already_lit"
		res.Message = fmt.Sprintf("今日已点亮（score=%d），奖励次日自动发放", res.TodayScore)
		return res, rec, nil
	}
	res.Outcome = "pending"
	res.Message = "今日成长热力图未点亮"
	return res, rec, nil
}

func (s *Service) executeGlobalDailyBonus(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord) (DailyActionResult, hostAuthRecord) {
	w := dailyWriteSubmission{ledger: s.ledger, authID: rec.Auth.ID, action: "daily_bonus"}
	res, rec, err := s.probeGlobalHeatmap(ctx, callbackID, call, rec)
	if err != nil {
		res.Outcome = "failed"
		res.Message = "未能确认当日成长热力图状态，未发送写请求"
		return res, rec
	}
	if res.Outcome != "pending" {
		return res, rec
	}
	w.heatmapDate = res.TodayDate

	payload, err := buildGrowthReportPayload(rec.Stored.UID, time.Now().UnixMilli())
	if err != nil {
		return w.result(res, err), rec
	}

	// Never retry /v2/report on ambiguous failures. It may already have been counted.
	_, err = s.callBillingAPI(ctx, rec, callbackID, call, http.MethodPost, intlReportPath, payload, nil, &w)
	res = w.result(res, err)
	if err != nil {
		return w.settle(res), rec
	}
	res.Outcome = "lit"
	res.Credit = 30
	res.Message = "已上报今日活跃点亮（Free 30 / Pro 50 积分将在次日自动到账）"
	res = w.settle(res)
	// Refresh the display only; a later day's score never replaces this result.
	if res.Outcome == "lit" && dailyWriteDate(time.Now()) == w.heatmapDate {
		if after, nextRec, pErr := s.probeGlobalHeatmap(ctx, callbackID, call, rec); pErr == nil && after.TodayDate == res.TodayDate {
			rec = nextRec
			res.TodayScore = after.TodayScore
		}
	}
	return res, rec
}

func buildGrowthReportPayload(uid string, nowMs int64) ([]byte, error) {
	convID := "wb-" + newUUIDLikeHex()
	reqID := "wb-" + newUUIDLikeHex()
	events := []map[string]any{{
		"eventCode":            "chat_request_send",
		"timestamp":            nowMs,
		"mode":                 "craft",
		"conversationId":       convID,
		"requestId":            reqID,
		"inputLength":          12,
		"requestModelId":       "deepseek-v4-flash",
		"requestModelName":     "DeepSeek V4 Flash",
		"mentionContexts":      []string{},
		"knowledgeId":          []string{},
		"knowledgeName":        []string{},
		"presentAt":            nowMs,
		"rootRequestId":        reqID,
		"parentConversationId": convID,
		"agentName":            "default",
		"agentType":            "conversation",
		"userId":               uid,
	}}
	return json.Marshal(events)
}

func newUUIDLikeHex() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// RunAllDailyActions executes CN check-in or Global daily bonus across all enabled WorkBuddy credentials.
// targetKind may be "all", "checkin", or "daily_bonus".
func (s *Service) RunAllDailyActions(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), targetKind string) ([]DailyActionResult, error) {
	call = s.bindHostCall(call)
	entries, err := hostAuthList(call)
	if err != nil {
		return nil, err
	}
	const maxDailyBatch = 20
	if len(entries) > maxDailyBatch {
		return nil, failure("batch_too_large", "daily batch exceeds the 20-account limit", http.StatusBadRequest)
	}
	results := make([]DailyActionResult, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		if entry.Disabled || entry.AuthIndex == "" {
			continue
		}
		if len(results) > 0 {
			if err := sleepCtx(ctx, time.Second); err != nil {
				return results, err
			}
		}
		rec, err := s.resolveAuthRecord(ctx, callbackID, call, entry.AuthIndex, nil)
		if err != nil {
			results = append(results, dailyActionLoadFailure(entry, err))
			continue
		}
		if res, ran := s.runDailyActionRecord(ctx, callbackID, call, rec, targetKind); ran {
			results = append(results, res)
		}
	}
	return results, nil
}

func (s *Service) runDailyActionRecord(ctx context.Context, callbackID string, call func(string, []byte) ([]byte, error), rec hostAuthRecord, targetKind string) (DailyActionResult, bool) {
	if rec.Site.id == "workbuddy" {
		if targetKind == "daily_bonus" {
			return DailyActionResult{}, false
		}
		return s.runAccountCheckinRecord(ctx, callbackID, call, rec), true
	}
	if targetKind == "checkin" || targetKind == "daily_bonus" && rec.Site.id != "workbuddy-ai" {
		return DailyActionResult{}, false
	}
	return s.runAccountDailyBonusRecord(ctx, callbackID, call, rec), true
}

func dailyActionLoadFailure(entry hostAuthEntry, _ error) DailyActionResult {
	return DailyActionResult{
		AuthIndex:   entry.AuthIndex,
		AuthID:      entry.ID,
		Label:       entry.Label,
		Outcome:     "failed",
		Message:     "未能读取可用账号，未发送写请求",
		PerformedAt: time.Now().UTC(),
	}
}

type scheduledSubmissionKey struct{}

type scheduledSubmission struct {
	before    func() error
	startedAt time.Time
	uncertain bool
}

var errDailyBusinessDayChanged = errors.New("WorkBuddy daily submission date could not be verified")

func dailyRejectionCode(path string, err error) int {
	apiErr, ok := err.(*apiCallError)
	// Only the HTTP 200 CN envelope is covered by the approved fixtures.
	// A gateway/permission response cannot settle or remove a reservation.
	if !ok || apiErr.unreadable || path != cnDailyCheckinPath || apiErr.status != http.StatusOK {
		return 0
	}
	switch apiErr.code {
	case 1001, 10001, 1002, 1003:
		return apiErr.code
	}
	return 0
}

func (s *Service) callWorkBuddyAPI(ctx context.Context, rec hostAuthRecord, callbackID string, call func(string, []byte) ([]byte, error), method, path string, body []byte, target any) (json.RawMessage, error) {
	return s.callBillingAPI(ctx, rec, callbackID, call, method, path, body, target, nil)
}

func (s *Service) callBillingAPI(ctx context.Context, rec hostAuthRecord, callbackID string, call func(string, []byte) ([]byte, error), method, path string, body []byte, target any, write *dailyWriteSubmission) (_ json.RawMessage, resultErr error) {
	mutation := method == http.MethodPost && (path == cnDailyCheckinPath || path == intlReportPath)
	if mutation != (write != nil) {
		return nil, writeLedgerUnavailable()
	}
	if ctx.Err() != nil {
		return nil, failure("request_cancelled", "WorkBuddy request was cancelled", 408)
	}
	if call == nil {
		return nil, failure("host_unavailable", "host HTTP callback is unavailable", 503)
	}
	headers, err := rec.Auth.RequestHeaders()
	if err != nil {
		return nil, err
	}
	headers["Accept"] = []string{"application/json"}
	if method != http.MethodGet {
		headers["Content-Type"] = []string{"application/json"}
	}
	rawReq, err := json.Marshal(hostRequest{
		Method:         method,
		URL:            rec.Site.endpoint + path,
		Headers:        headers,
		Body:           body,
		HostCallbackID: callbackID,
	})
	if err != nil {
		return nil, failure("internal_error", "cannot encode host HTTP request", 500)
	}
	var submit *scheduledSubmission
	if mutation {
		submit, _ = ctx.Value(scheduledSubmissionKey{}).(*scheduledSubmission)
	}
	if submit != nil {
		if err := submit.before(); err != nil {
			return nil, err
		}
		defer func() {
			if !submit.startedAt.IsZero() && resultErr != nil && dailyRejectionCode(path, resultErr) == 0 {
				submit.uncertain = true
				// Do not expose this as a retryable API error to the existing
				// daily action flow. The host may have sent the mutation.
				resultErr = fmt.Errorf("scheduled daily submission outcome unknown: %w", resultErr)
			}
		}()
	}
	if mutation {
		// The selected index can be replaced while a read-only probe is in
		// flight. Re-read host state; never retarget a prepared mutation.
		current, err := hostAuthGet(call, rec.AuthIndex)
		if err != nil || rec.AuthIndex == "" || current.AuthIndex != rec.AuthIndex ||
			current.Auth.ID != write.authID || current.Site.id != rec.Site.id || current.Auth.Disabled {
			return nil, failure("account_unavailable", "WorkBuddy account is no longer eligible for this operation", 409)
		}
	}
	checkSubmission := func() error {
		if err := s.risk.check(rec.Auth.ID); err != nil {
			return err
		}
		return s.cooldown.wait(time.Now(), cooldownBillingRouteKey, cooldownAccountKey(rec.Auth.ID))
	}
	if err := checkSubmission(); err != nil {
		return nil, err
	}
	if mutation {
		if ctx.Err() != nil {
			return nil, failure("request_cancelled", "WorkBuddy request was cancelled", 408)
		}
		if err := write.reserve(rec, time.Now()); err != nil {
			return nil, err
		}
		if write.state != "started" {
			return nil, failure("daily_write_blocked", "WorkBuddy daily submission was already recorded", 409)
		}
		if err := checkSubmission(); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, failure("request_cancelled", "WorkBuddy request was cancelled", 408)
		}
		at := time.Now()
		// Persistence may outlast midnight. Never send with a stale reservation.
		if err := write.markSent(at); err != nil {
			return nil, err
		}
		if submit != nil {
			submit.startedAt = at
		}
	} else if ctx.Err() != nil {
		return nil, failure("request_cancelled", "WorkBuddy request was cancelled", 408)
	}
	reply, err := call("host.http.do", rawReq)
	// Cancellation stops future requests, but does not erase an explicit reply
	// to a mutation that already reached the callback.
	if !mutation && ctx.Err() != nil {
		return nil, failure("request_cancelled", "WorkBuddy request was cancelled", 408)
	}
	if err != nil {
		return nil, failure("host_http_failed", "host HTTP request failed", 502)
	}
	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			StatusCode int
			Headers    map[string][]string
			Body       []byte
		} `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil || !envelope.OK || envelope.Result.StatusCode < 100 || envelope.Result.StatusCode > 599 {
		return nil, failure("host_http_failed", "host returned an invalid HTTP response", 502)
	}

	status := envelope.Result.StatusCode
	rawBody := bytes.TrimSpace(envelope.Result.Body)
	authReason := authenticationReason(status, envelope.Result.Headers, rawBody)
	if status == http.StatusUnauthorized || authReason != "" {
		return nil, &apiCallError{
			status:       status,
			invalidToken: authReason == "invalid_token",
			message:      fmt.Sprintf("authentication rejected (%d)", status),
		}
	}
	if status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		var wait retryWait
		if waitableHTTPStatus(status) {
			now := time.Now()
			wait = responseRetryWait(envelope.Result.Headers, now)
			s.cooldown.hold(now, rateLimitWait(wait, status, now), cooldownBillingRouteKey, "")
		}
		return nil, &apiCallError{status: status, message: fmt.Sprintf("WorkBuddy upstream HTTP %d", status), wait: wait}
	}
	if len(rawBody) == 0 && !mutation && status >= 200 && status < 300 {
		return nil, nil
	}
	var wrapped struct {
		Code json.RawMessage `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	badReply := func() *apiCallError {
		return &apiCallError{status: status, unreadable: true, message: "WorkBuddy returned an unrecognized response"}
	}
	if mutation {
		root, duplicate := decodeChatObject(rawBody)
		if root == nil || duplicate || status != http.StatusOK || len(root["code"]) == 0 || bytes.Equal(root["code"], []byte("null")) {
			return nil, badReply()
		}
		for key := range root {
			switch key {
			case "code", "data", "message", "msg":
			default:
				return nil, badReply()
			}
		}
		wrapped.Code, wrapped.Data = root["code"], root["data"]
	} else if json.Unmarshal(rawBody, &wrapped) != nil {
		return nil, badReply()
	}
	code := 0
	if mutation {
		if json.Unmarshal(wrapped.Code, &code) != nil {
			return nil, badReply()
		}
	} else if len(wrapped.Code) != 0 && string(wrapped.Code) != "null" {
		parsed, err := strconv.Atoi(strings.Trim(string(wrapped.Code), `"`))
		if err != nil {
			return nil, badReply()
		}
		code = parsed
	}
	if status < 200 || status >= 300 || code != 0 {
		return nil, &apiCallError{status: status, code: code}
	}
	if mutation {
		if string(wrapped.Code) != "0" || !decodeDailyAcknowledgement(path, wrapped.Data, target) {
			return nil, badReply()
		}
		return wrapped.Data, nil
	}

	payload := rawBody
	trimmedData := bytes.TrimSpace(wrapped.Data)
	if len(trimmedData) > 0 && !bytes.Equal(trimmedData, []byte("null")) {
		payload = trimmedData
	}
	if target != nil && json.Unmarshal(payload, target) != nil {
		return nil, badReply()
	}
	return payload, nil
}

// Require the documented-by-fixture acknowledgement for each write. An HTTP
// success, absent business code, or unknown shape is not proof of submission.
func decodeDailyAcknowledgement(path string, raw json.RawMessage, target any) bool {
	fields, duplicate := decodeChatObject(raw)
	if fields == nil || duplicate {
		return false
	}
	if path == intlReportPath {
		return len(fields) == 0
	}
	result, ok := target.(*cnCheckinResultDTO)
	if !ok {
		return false
	}
	for key := range fields {
		switch key {
		case "credit", "streak_days", "message":
		default:
			return false
		}
	}
	var credit float64
	if json.Unmarshal(fields["credit"], &credit) != nil || credit <= 0 {
		return false
	}
	if streak, ok := fields["streak_days"]; ok && json.Unmarshal(streak, &result.StreakDays) != nil {
		return false
	}
	result.Credit = flexFloat(credit)
	return true
}

func isAPIUnauthorized(err error) bool {
	apiErr, ok := err.(*apiCallError)
	return ok && apiErr.invalidToken
}

func toPublicError(err error) error {
	if e, ok := err.(*Error); ok {
		return e
	}
	if apiErr, ok := err.(*apiCallError); ok {
		status := apiErr.status
		if status == 0 || (status >= 200 && status < 300) {
			status = 502
		}
		if status == http.StatusUnauthorized && !apiErr.invalidToken {
			return failure("gateway_rejected", "WorkBuddy gateway rejected the request", http.StatusBadGateway)
		}
		return apiErr.wait.apply(failure("upstream_error", apiErr.Error(), status), time.Now())
	}
	return failure("upstream_error", "WorkBuddy upstream request failed", 502)
}

func parseBeijingTime(value string) (time.Time, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, false
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", v, beijingLocation); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func packageEndTime(p resourcePackageDTO) time.Time {
	rawMs := strings.Trim(strings.TrimSpace(string(p.DeductionEndTime)), `"`)
	if rawMs != "" && rawMs != "null" {
		if ms, err := strconv.ParseInt(rawMs, 10, 64); err == nil && ms > 0 {
			return time.UnixMilli(ms)
		}
	}
	for _, candidate := range []string{p.ExpiredTime, p.CycleEndTime} {
		if t, ok := parseBeijingTime(candidate); ok {
			return t
		}
	}
	return time.Time{}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
