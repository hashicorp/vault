// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: MPL-2.0

package vault

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hashicorp/vault/helper/constants"
	"github.com/hashicorp/vault/internalshared/timeutil"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault/billing"
	uberAtomic "go.uber.org/atomic"
)

var (
	ErrCouldNotGetBillingSubView        = fmt.Errorf("could not get billing sub view")
	ErrConsumptionBillingNotInitialized = fmt.Errorf("consumption billing is not initialized")
	getParentNamespaceID                = func(*Core, string) string { return "" }
)

func (c *Core) setupConsumptionBilling(ctx context.Context) error {
	// We need replication (post unseal) to start before we run the consumption billing metrics worker
	// This is because there is primary/secondary cluster specific logic
	c.consumptionBillingLock.Lock()
	logger := c.baseLogger.Named("billing")
	c.AddLogger(logger)
	c.consumptionBilling = &billing.ConsumptionBilling{
		BillingConfig: c.billingConfig,
		ParentNamespaceIDFunc: func(nsPath string) string {
			return getParentNamespaceID(c, nsPath)
		},
		SecretEngineCounts: billing.SecretEngineCounts{
			Transit: billing.DataProtectionEngineCounts{
				MonthlyCount: &atomic.Uint64{},
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
			Transform: billing.DataProtectionEngineCounts{
				MonthlyCount: &atomic.Uint64{},
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
			GcpKms: billing.DataProtectionEngineCounts{
				MonthlyCount: &atomic.Uint64{},
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
			Oidc: billing.CredentialUnits{
				MonthlyUnits: uberAtomic.NewFloat64(0),
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
			Spiffe: billing.CredentialUnits{
				MonthlyUnits: uberAtomic.NewFloat64(0),
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
			ExternalCa: billing.CredentialUnits{
				MonthlyUnits: uberAtomic.NewFloat64(0),
				AttributionTracker: billing.AttributionTracker{
					MountAttribution: make(map[string]logical.MountAttribution),
				},
			},
		},
		Logger: logger,
	}
	if c.systemBarrierView != nil {
		c.consumptionBillingSubView = c.systemBarrierView.SubView(billing.BillingSubPath)
	} else {
		c.consumptionBilling.Logger.Error("system barrier view is not initialized, consumption billing view is not initialized")
	}
	c.consumptionBillingLock.Unlock()

	if c.disableBillingMetrics {
		if !constants.IsEnterprise {
			c.consumptionBilling.Logger.Info("consumption billing metrics collection is disabled")
			return nil
		} else {
			c.consumptionBilling.Logger.Warn("disable_billing_metrics is only supported on Vault Community Edition, ignoring")
		}
	}

	c.postUnsealFuncs = append(c.postUnsealFuncs, func() {
		c.consumptionBillingMetricsWorker(ctx)
		// Start the perf standby plugin counts worker if this is a perf standby
		// Access perfStandby field directly to avoid deadlock during post-unseal
		if c.perfStandby {
			go c.perfStandbyPluginCountsWorker(ctx)
		}
		// Active nodes don't need a separate worker - they flush counts via
		// the existing consumptionBillingMetricsWorker -> updateBillingMetrics path
	})

	return nil
}

func (c *Core) consumptionBillingMetricsWorker(ctx context.Context) {
	go func() {
		c.consumptionBillingLock.RLock()
		// Check if the clock has been overridden for testing purposes
		clock := c.consumptionBilling.BillingConfig.TestOverrideClock
		metricsCadence := c.consumptionBilling.BillingConfig.MetricsUpdateCadence
		c.consumptionBillingLock.RUnlock()
		if clock == nil {
			clock = timeutil.DefaultClock{}
		}

		ticker := clock.NewTicker(billing.BillingWriteInterval)
		if metricsCadence > 0 {
			// For testing purposes
			ticker = clock.NewTicker(metricsCadence)
		}
		defer ticker.Stop()

		untilNextMonth := func(now time.Time) time.Duration {
			// IMPORTANT: Do not use time.Until() here; it uses the real clock.
			// We need the injected clock (for tests) to control time math.
			d := timeutil.StartOfNextMonth(now.UTC()).Sub(now.UTC())
			if d < 0 {
				return 0
			}
			return d
		}
		endOfMonth := clock.NewTimer(untilNextMonth(clock.Now().UTC()))

		// emittedLimitMetrics records the metrics that have consumption limit
		// gauges set. Only this goroutine uses it. The worker's context is
		// cancelled when the node steps down or seals, which ends the worker
		// without another tick, so the gauges are zeroed when it exits.
		emittedLimitMetrics := make(map[string]struct{})
		defer c.zeroConsumptionLimitGauges(emittedLimitMetrics)

		for {
			select {
			case <-ticker.C:
				now := clock.Now().UTC()
				if err := c.updateBillingMetrics(ctx, now); err != nil {
					c.logger.Error("error updating billing metrics", "error", err)
				}
				// If active node, attempt to send metrics to Secure Hub and
				// report consumption limit gauges. Standbys never emit them.
				if state := c.HAStateWithLock(); state == consts.Active {
					switch err := c.sendBillingMetrics(ctx, now); {
					case err == nil:
						c.recordBillingStreamSuccess(now)
					case errors.Is(err, errSecureHubClientNotReady):
						// Client absent or not yet connected; skip silently.
					default:
						c.logger.Error("error sending consumption billing metrics to secure hub", "error", err)
						c.recordBillingStreamFailure(err, now)
					}
					if err := c.emitConsumptionLimitGauges(ctx, now, emittedLimitMetrics); err != nil {
						c.logger.Error("error emitting consumption limit gauges", "error", err)
					}
				}
			case <-ctx.Done():
				return
			case <-endOfMonth.C:
				// Reset the timer for the next month
				currentMonth := clock.Now().UTC()
				c.logger.Debug("reached end of month, resetting timer", "currentMonth", currentMonth)
				previousMonth := timeutil.StartOfPreviousMonth(currentMonth)
				// On month boundary, we need to flush the current in-memory counts to storage
				// The worker always flushes unconditionally so a concurrent API scan cannot cause this to be skipped.
				if err := c.updateBillingMetrics(ctx, previousMonth); err != nil {
					c.logger.Error("error updating billing metrics at month boundary", "error", err)
				}
				// Send the month's final counts and attributions to Secure Hub.
				if state := c.HAStateWithLock(); state == consts.Active {
					switch err := c.sendBillingMetrics(ctx, previousMonth); {
					case err == nil:
						c.recordBillingStreamSuccess(currentMonth)
					case errors.Is(err, errSecureHubClientNotReady):
						// Client absent or not yet connected; skip silently.
					default:
						c.logger.Error("error sending billing metrics", "error", err)
						c.recordBillingStreamFailure(err, currentMonth)
					}
				}
				c.HandleStartOfMonth(ctx, currentMonth)
				endOfMonth.Reset(untilNextMonth(currentMonth))
			}
		}
	}()
}

// HandleStartOfMonth cleans up monthly billing data from
// n-BillingRetentionMonths ago (keeping BillingRetentionMonths of data), and also resets all in memory billing metrics when the start of the month is reached.
func (c *Core) HandleStartOfMonth(ctx context.Context, currentMonth time.Time) {
	c.logger.Info("handling start of month operations", "currentMonth", currentMonth)
	// We only delete data older than retention months on the active node
	if standby, _ := c.Standby(); !standby && !c.PerfStandby() {
		if err := c.DeleteExpiredBillingMetrics(ctx, currentMonth); err != nil {
			c.logger.Error("error deleting expired billing metrics", "error", err)
		}

		if err := c.DeleteExpiredAttributionData(ctx, currentMonth); err != nil {
			c.logger.Error("error deleting expired attribution data")
		}
	}
	if err := c.resetInMemoryBillingMetrics(); err != nil {
		c.logger.Error("error resetting in memory billing metrics", "error", err)
	}
	// Reset the metrics last update time to zero time to indicate new month data hasn't been updated yet
	c.UpdateMetricsLastUpdateTime(ctx, currentMonth, time.Time{})
}

func (c *Core) DeleteExpiredBillingMetrics(ctx context.Context, currentMonth time.Time) error {
	// Get the configured retention period
	retentionMonths, err := c.GetBillingRetentionMonths(ctx)
	if err != nil {
		c.logger.Warn("failed to get billing retention configuration, using default")
		retentionMonths = billing.DefaultBillingRetentionMonths
	}

	// Delete data from retentionMonths ago (keeping current month + previous (retentionMonths - 1) months = retentionMonths total)
	monthToDelete := timeutil.StartOfMonth(currentMonth).AddDate(0, -retentionMonths, 0)

	// attributionOnly=false: delete root billing data, skipping attribution/
	return c.deleteExpiredDataAtPath(ctx, monthToDelete, false)
}

// DeleteExpiredAttributionData deletes attribution data older than the configured retention period.
// If attribution is disabled (retention = 0), all attribution data is wiped.
func (c *Core) DeleteExpiredAttributionData(ctx context.Context, currentMonth time.Time) error {
	retentionMonths, err := c.GetAttributionRetentionMonths(ctx)
	if err != nil {
		c.logger.Warn("failed to get attribution retention configuration, using default")
		retentionMonths = billing.DefaultAttributionRetentionMonths
	}

	if retentionMonths == billing.MinAttributionRetentionMonths {
		// Attribution disabled: wipe all existing attribution data by iterating
		// over every month within the maximum possible retention window and deleting
		// the attribution subtree for each.
		start := timeutil.StartOfMonth(currentMonth)
		for i := 0; i <= billing.MaxAttributionRetentionMonths; i++ {
			month := start.AddDate(0, -i, 0)
			if err := c.deleteExpiredDataAtPath(ctx, month, true); err != nil {
				return err
			}
		}
		return nil
	}

	// Delete attribution data older than the configured retention period
	monthToDelete := timeutil.StartOfMonth(currentMonth).AddDate(0, -retentionMonths, 0)

	// attributionOnly=true: delete only the attribution/ subtree
	return c.deleteExpiredDataAtPath(ctx, monthToDelete, true)
}

// IsAttributionDisabled reports whether attribution storage is currently disabled (retention = 0).
func (c *Core) IsAttributionDisabled(ctx context.Context) bool {
	retentionMonths, err := c.GetAttributionRetentionMonths(ctx)
	if err != nil {
		return false
	}
	return retentionMonths == billing.MinAttributionRetentionMonths
}

// deleteExpiredDataAtPath is a helper function that deletes billing data at a specific path.
// When attributionOnly is true, only the "attribution/maximum/" subtree is deleted (used for
// attribution retention). When false, the entire monthly billing path is deleted except for
// "attribution/maximum/", which has its own separate retention policy.
func (c *Core) deleteExpiredDataAtPath(ctx context.Context, monthToDelete time.Time, attributionOnly bool) error {
	// Delete data from both replicated and local prefixes
	for _, pathPrefix := range []string{billing.ReplicatedPrefix, billing.LocalPrefix} {
		// If we are not the primary, then do not delete replicate metrics
		if !c.isPrimary() && pathPrefix == billing.ReplicatedPrefix {
			continue
		}

		basePath := billing.GetMonthlyBillingPath(pathPrefix, monthToDelete)
		if attributionOnly {
			basePath += billing.AttributionMaxPrefix
		}
		view, ok := c.GetBillingSubView()
		if !ok {
			return ErrCouldNotGetBillingSubView
		}

		segments, err := view.List(ctx, basePath)
		if err != nil {
			// If path doesn't exist (common for attribution), that's fine - nothing to delete
			if err == logical.ErrNotFound {
				continue
			}
			return err
		}

		for _, segment := range segments {
			// Skip attribution directory when deleting billing metrics (it has its own retention policy)
			if !attributionOnly && strings.Contains(segment, billing.AttributionMaxPrefix) {
				continue
			}

			fullPath := basePath + segment
			// If the segment ends with / - recursively delete its contents
			if len(segment) > 0 && segment[len(segment)-1] == '/' {
				subPaths, err := view.List(ctx, fullPath)
				if err != nil {
					c.logger.Error("error listing path for deletion", "path", fullPath)
					continue
				}
				for _, subSegment := range subPaths {
					err = view.Delete(ctx, fullPath+subSegment)
					if err != nil {
						c.logger.Error("error deleting data", "path", fullPath+subSegment)
					}
				}
			} else {
				// It's a file, delete it directly
				err = view.Delete(ctx, fullPath)
				if err != nil {
					c.logger.Error("error deleting data", "path", fullPath)
				}
			}
		}
	}
	return nil
}

func (c *Core) resetInMemoryBillingMetrics() error {
	// Reset Transit/Transform DP counts and SPIFFE JWT identity counts
	c.logger.Info("resetting in memory billing metrics")
	c.consumptionBillingLock.Lock()
	defer c.consumptionBillingLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.Transit.MonthlyCount.Store(0)
	c.consumptionBilling.SecretEngineCounts.Transform.MonthlyCount.Store(0)
	c.consumptionBilling.SecretEngineCounts.GcpKms.MonthlyCount.Store(0)
	c.consumptionBilling.SecretEngineCounts.Oidc.MonthlyUnits.Store(0)
	c.consumptionBilling.SecretEngineCounts.Spiffe.MonthlyUnits.Store(0)
	c.consumptionBilling.SecretEngineCounts.ExternalCa.MonthlyUnits.Store(0)
	c.consumptionBilling.KmipSeenEnabledThisMonth.Store(false)

	c.consumptionBilling.SecretEngineCounts.Transit.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.Transit.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.Transit.MountAttributionLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.Transform.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.Transform.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.Transform.MountAttributionLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.Oidc.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.Oidc.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.Oidc.MountAttributionLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.GcpKms.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.GcpKms.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.GcpKms.MountAttributionLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.ExternalCa.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.ExternalCa.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.ExternalCa.MountAttributionLock.Unlock()

	c.consumptionBilling.SecretEngineCounts.Spiffe.MountAttributionLock.Lock()
	c.consumptionBilling.SecretEngineCounts.Spiffe.MountAttribution = make(map[string]logical.MountAttribution)
	c.consumptionBilling.SecretEngineCounts.Spiffe.MountAttributionLock.Unlock()

	return nil
}

// updateBillingMetricsLocked must be called with stateLock already held and,
// when consumption billing is set up, with the RefreshInProgress lock held by the caller.
func (c *Core) updateBillingMetricsLocked(ctx context.Context, currentMonth time.Time) error {
	// Check if systemBarrierView is initialized
	c.mountsLock.RLock()
	initialized := c.systemBarrierView != nil
	c.mountsLock.RUnlock()

	if !initialized {
		return nil
	}
	if c.perfStandby {
		// We do not update billing metrics on performance standbys
		// Instead we send any in memory counts to the primary. This doesn't apply
		// to role counts, but will be used for other metrics
	} else if c.standby {
		// Do nothing if we are a standby. All requests get forwarded anyway
	} else {
		// Collect all mount metrics and attribution data in a single pass through the mount table
		metrics, err := c.CountMetricsSecretMounts(true, true)
		if err != nil {
			c.logger.Error("error collecting mount metrics", "error", err)
			return err
		}

		// The active node will need to flush max role counts to storage
		if c.isPrimary() {
			c.UpdateReplicatedHWMMetrics(ctx, currentMonth, metrics)
		}
		c.UpdateLocalHWMMetrics(ctx, currentMonth, metrics)
		if err := c.UpdateLocalAggregatedMetrics(ctx, currentMonth); err != nil {
			c.logger.Error("error updating cluster data protection call counts", "error", err)
		} else {
			c.logger.Info("updated cluster data protection call counts", "prefix", billing.LocalPrefix, "currentMonth", currentMonth)
		}

		// Store the last metrics update time. This is used to determine the freshness of the billing data.
		// We store this on the active node only, since this is the node that updates the billing metrics.
		// The standby nodes will replicate this value, so it will be available on all nodes, but we avoid
		// having all nodes write to this value to avoid write conflicts.
		c.UpdateMetricsLastUpdateTime(ctx, currentMonth, time.Now().UTC())
	}
	return nil
}

// updateBillingMetrics acquires the stateLock and the RefreshInProgress lock, then
// refreshes the billing metrics. The lock is held for the whole refresh and released
// when it returns.
func (c *Core) updateBillingMetrics(ctx context.Context, currentMonth time.Time) error {
	c.stateLock.RLock()
	defer c.stateLock.RUnlock()

	// The worker must never skip a flush (especially the month-end one), because the
	// in-memory counters are reset right after it, so it waits for any running
	// refresh via the RefreshInProgress lock rather than skipping.
	c.consumptionBillingLock.RLock()
	cb := c.consumptionBilling
	c.consumptionBillingLock.RUnlock()
	if cb != nil {
		cb.RefreshInProgress.Lock()
		defer cb.RefreshInProgress.Unlock()
	}

	return c.updateBillingMetricsLocked(ctx, currentMonth)
}

func (c *Core) UpdateReplicatedHWMMetrics(ctx context.Context, currentMonth time.Time, metrics *MountMetrics) error {
	// Update role and managed key counts using pre-collected billing metric counts and attribution
	_, _, err := c.UpdateMaxRoleAndManagedKeyCounts(ctx, billing.ReplicatedPrefix, currentMonth, metrics.ReplicatedRoleCounts, metrics.ReplicatedManagedKeys, metrics.ReplicatedRoleAttribution, metrics.ReplicatedManagedKeyAttribution)
	if err != nil {
		c.logger.Error("error updating replicated max role and managed key counts", "error", err)
		// We won't return an error. Instead we will log the errors and attempt to continue
	} else {
		c.logger.Info("updated replicated hwm role and managed key counts", "prefix", billing.ReplicatedPrefix, "currentMonth", currentMonth)
	}

	// Update KV counts and attribution using pre-collected KV mounts
	if _, err = c.UpdateMaxKvCounts(ctx, billing.ReplicatedPrefix, currentMonth, metrics.ReplicatedKvCounts, metrics.ReplicatedKvAttribution); err != nil {
		// We won't return an error. Instead we will log the errors and attempt to continue
		c.logger.Error("error updating replicated max kv counts", "error", err)
	} else {
		c.logger.Info("updated replicated max kv counts", "prefix", billing.ReplicatedPrefix, "currentMonth", currentMonth)
	}
	return nil
}

func (c *Core) UpdateLocalHWMMetrics(ctx context.Context, currentMonth time.Time, metrics *MountMetrics) error {
	// Update role and managed key counts using pre-collected billing metric counts and attribution
	if _, _, err := c.UpdateMaxRoleAndManagedKeyCounts(ctx, billing.LocalPrefix, currentMonth, metrics.LocalRoleCounts, metrics.LocalManagedKeys, metrics.LocalRoleAttribution, metrics.LocalManagedKeyAttribution); err != nil {
		c.logger.Error("error updating local max role and managed key counts", "error", err)
	} else {
		c.logger.Info("updated local max role and managed key counts", "prefix", billing.LocalPrefix, "currentMonth", currentMonth)
	}

	// Update KV counts and attribution using pre-collected KV mounts
	if _, err := c.UpdateMaxKvCounts(ctx, billing.LocalPrefix, currentMonth, metrics.LocalKvCounts, metrics.LocalKvAttribution); err != nil {
		c.logger.Error("error updating local max kv counts", "error", err)
	} else {
		c.logger.Info("updated local max kv counts", "prefix", billing.LocalPrefix, "currentMonth", currentMonth)
	}
	// The count of external plugins is per cluster, and we do not de-duplicate across clusters.
	// For that reason, we will always store the count at the "local" prefix, so that the count does not
	// get replicated.
	if _, err := c.UpdateMaxThirdPartyPluginCounts(ctx, currentMonth); err != nil {
		c.logger.Error("error updating local max external plugin counts", "error", err)
	} else {
		c.logger.Info("updated local max external plugin counts", "prefix", billing.LocalPrefix, "currentMonth", currentMonth)
	}
	if _, err := c.UpdateKmipEnabled(ctx, currentMonth); err != nil {
		c.logger.Error("error updating local kmip enabled", "error", err)
	} else {
		c.logger.Info("updated local kmip enabled", "prefix", billing.LocalPrefix, "currentMonth", currentMonth)
	}

	return nil
}

// UpdateLocalAggregatedMetrics updates local metrics that are aggregated across all replicated clusters
func (c *Core) UpdateLocalAggregatedMetrics(ctx context.Context, currentMonth time.Time) error {
	if _, err := c.UpdateTransitCallCounts(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store transit data protection call counts: %w", err)
	}
	if _, err := c.UpdateTransformCallCounts(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store transform data protection call counts: %w", err)
	}
	if err := c.UpdateOidcDurationAdjustedCount(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store OIDC duration-adjusted token count: %w", err)
	}
	if _, err := c.UpdateSpiffeJwtTokenUnits(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store SPIFFE JWT token units: %w", err)
	}
	if _, err := c.UpdateGcpKmsCallCounts(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store GCP KMS data protection call counts: %w", err)
	}
	if _, err := c.UpdateExternalCaCertUnits(ctx, currentMonth); err != nil {
		return fmt.Errorf("could not store external CA certificate units: %w", err)
	}

	// Note: this metric is always aggregated; the snapshot of the current month is always the
	// same as the billable value for the current month. This differs from HWM metrics where the snapshot
	// could contain a different value from the billable value.
	if !c.IsAttributionDisabled(ctx) {
		if err := c.UpdateTransitAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store transit mount breakdown: %w", err)
		}
		if err := c.UpdateTransformAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store transform mount breakdown: %w", err)
		}
		if err := c.UpdateOidcAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store OIDC mount breakdown: %w", err)
		}
		if err := c.UpdateGcpKmsAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store gcpkms mount breakdown: %w", err)
		}
		if err := c.UpdateExternalCaAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store external ca mount breakdown: %w", err)
		}
		if err := c.UpdateSpiffeAttribution(ctx, currentMonth); err != nil {
			return fmt.Errorf("could not store spiffe mount breakdown: %w", err)
		}
	}

	return nil
}
