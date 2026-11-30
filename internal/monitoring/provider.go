package monitoring

import (
	"context"
	"fmt"
	"time"

	"github.com/domainry/domainry-im/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
)

const (
	ownerIM                            = "im"
	capacityDatabasePool               = "im.database_pool"
	capacitySSEConnections             = "im.sse_connections"
	capacityProviderQuota              = "im.provider_quota"
	dependencyMessagePersistence       = "im.message_persistence"
	sloMessageDelivery                 = "im.message_delivery"
	freshnessSeconds             int64 = 30
)

type DatabaseSource interface {
	IMMonitoringSnapshot() monitoringmodel.DatabaseSnapshot
}

type TraceDetailSource interface {
	IMTraceDetail(context.Context, monitoringcontract.TraceDetailRequest, monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error)
}

type Sources struct {
	Database DatabaseSource
	Runtime  func() monitoringmodel.RuntimeSnapshot
}

type Provider struct {
	sources    Sources
	descriptor monitoringcontract.OwnerDescriptor
	now        func() time.Time
}

func NewProvider(sources Sources, topology string) (*Provider, error) {
	if sources.Database == nil || sources.Runtime == nil {
		return nil, fmt.Errorf("IM monitoring database and Runtime sources are required")
	}
	if topology != "module" && topology != "saas" {
		return nil, fmt.Errorf("IM monitoring topology %q is invalid", topology)
	}
	descriptor := monitoringcontract.SealOwnerDescriptor(monitoringcontract.OwnerDescriptor{
		Owner: ownerIM, Module: ownerIM, Service: "domainry-im", Topology: topology, FreshnessSeconds: freshnessSeconds,
		CapacityKeys:   []string{capacityDatabasePool, capacitySSEConnections, capacityProviderQuota},
		DependencyKeys: []string{dependencyMessagePersistence}, SLOKeys: []string{sloMessageDelivery},
	})
	return &Provider{sources: sources, descriptor: descriptor, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (provider *Provider) Descriptor() monitoringcontract.OwnerDescriptor { return provider.descriptor }

func (provider *Provider) ResolveTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if err := request.Validate(); err != nil || request.Owner != ownerIM {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	source, ok := provider.sources.Database.(TraceDetailSource)
	if !ok || source == nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	detail, err := source.IMTraceDetail(ctx, request, principal)
	if err != nil {
		return monitoringcontract.TraceDetail{}, err
	}
	if err := detail.ValidateFor(request); err != nil {
		return monitoringcontract.TraceDetail{}, monitoringcontract.NewTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return detail, nil
}

func (provider *Provider) Observe(context.Context) (monitoringcontract.OwnerObservation, error) {
	observedAt := provider.now().UTC()
	database := provider.sources.Database.IMMonitoringSnapshot()
	runtime := provider.sources.Runtime()
	observation := monitoringcontract.OwnerObservation{
		Descriptor: provider.descriptor, ObservedAt: observedAt,
		Capacities: []monitoringcontract.CapacityObservation{
			databaseCapacity(database, observedAt), sseCapacity(runtime, observedAt), providerQuotaCapacity(),
		},
		Dependencies: []monitoringcontract.DependencyObservation{messagePersistenceDependency(runtime, observedAt)},
		SLOInputs:    []monitoringcontract.SLOInput{messageDeliverySLO(runtime, observedAt)},
	}
	observation.Status = imStatus(observation)
	return observation.Normalize(), nil
}

func databaseCapacity(snapshot monitoringmodel.DatabaseSnapshot, observedAt time.Time) monitoringcontract.CapacityObservation {
	if snapshot.MaxOpenConnections <= 0 {
		return monitoringcontract.CapacityObservation{
			Key: capacityDatabasePool, Owner: ownerIM, ResourceKind: "database_connections",
			Meta: monitoringcontract.UnknownMeta("im_database_pool", "connections", "im.database_pool_limit_unknown"), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: "im.database_pool",
		}
	}
	state := monitoringcontract.CapacityStateNormal
	ratio := float64(snapshot.InUse) / float64(snapshot.MaxOpenConnections)
	switch {
	case snapshot.InUse >= snapshot.MaxOpenConnections:
		state = monitoringcontract.CapacityStateExhausted
	case ratio >= .9:
		state = monitoringcontract.CapacityStateCritical
	case ratio >= .7:
		state = monitoringcontract.CapacityStateWarning
	}
	return monitoringcontract.CapacityObservation{
		Key: capacityDatabasePool, Owner: ownerIM, ResourceKind: "database_connections",
		Meta:    monitoringcontract.AvailableMeta(observedAt, "im_database_pool", "connections", 0),
		Current: monitoringcontract.Number(float64(snapshot.InUse)), ConfiguredLimit: monitoringcontract.Number(float64(snapshot.MaxOpenConnections)),
		WaitCountTotal: monitoringcontract.Number(float64(snapshot.WaitCount)), WaitDurationTotal: monitoringcontract.Number(snapshot.WaitDuration.Seconds()),
		State: state, ThresholdProfile: "im.database_pool",
	}
}

func sseCapacity(snapshot monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.CapacityObservation {
	return monitoringcontract.CapacityObservation{
		Key: capacitySSEConnections, Owner: ownerIM, ResourceKind: "stream_connections",
		Meta:    monitoringcontract.AvailableMeta(observedAt, "im_sse_runtime", "connections", 0),
		Current: monitoringcontract.Number(float64(snapshot.SSEConnections)), State: monitoringcontract.CapacityStateNormal, ThresholdProfile: "im.sse_connections",
	}
}

func providerQuotaCapacity() monitoringcontract.CapacityObservation {
	return monitoringcontract.CapacityObservation{
		Key: capacityProviderQuota, Owner: ownerIM, ResourceKind: "provider_quota",
		Meta: monitoringcontract.NotConfiguredMeta("im_delivery_topology", "requests"), State: monitoringcontract.CapacityStateUnknown, ThresholdProfile: "im.provider_quota",
	}
}

func messagePersistenceDependency(snapshot monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.DependencyObservation {
	windowSeconds := int64(monitoringmodel.ObservationWindow.Seconds())
	out := monitoringcontract.DependencyObservation{
		Key: dependencyMessagePersistence, Owner: ownerIM, Kind: "message_store", Required: true,
		Meta: monitoringcontract.AvailableMeta(observedAt, "im_message_delivery", "state", windowSeconds), State: monitoringcontract.DependencyAvailable,
	}
	if snapshot.Delivery.Total > 0 {
		ratio := float64(snapshot.Delivery.Failures) / float64(snapshot.Delivery.Total)
		out.ErrorRatio = monitoringcontract.Number(ratio)
		out.LatencySeconds = monitoringcontract.Number(snapshot.Delivery.LatencyTotal.Seconds() / float64(snapshot.Delivery.Total))
		if ratio > .01 {
			out.State = monitoringcontract.DependencyDegraded
		}
	}
	return out
}

func messageDeliverySLO(snapshot monitoringmodel.RuntimeSnapshot, observedAt time.Time) monitoringcontract.SLOInput {
	return monitoringcontract.SLOInput{
		Key: sloMessageDelivery, Owner: ownerIM,
		Meta:      monitoringcontract.AvailableMeta(observedAt, "im_message_delivery", "messages", int64(monitoringmodel.ObservationWindow.Seconds())),
		Objective: monitoringcontract.Number(.99), Total: monitoringcontract.Number(float64(snapshot.Delivery.Total)),
		Good: monitoringcontract.Number(float64(snapshot.Delivery.Total - snapshot.Delivery.Failures)), Bad: monitoringcontract.Number(float64(snapshot.Delivery.Failures)),
	}
}

func imStatus(observation monitoringcontract.OwnerObservation) monitoringcontract.OwnerStatus {
	status := monitoringcontract.OwnerStatusHealthy
	for _, capacity := range observation.Capacities {
		if capacity.Key == capacityProviderQuota {
			continue
		}
		if capacity.State == monitoringcontract.CapacityStateWarning || capacity.State == monitoringcontract.CapacityStateCritical || capacity.State == monitoringcontract.CapacityStateExhausted {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, dependency := range observation.Dependencies {
		if dependency.Required && dependency.State == monitoringcontract.DependencyUnavailable {
			return monitoringcontract.OwnerStatusUnavailable
		}
		if dependency.Required && dependency.State != monitoringcontract.DependencyAvailable {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	for _, slo := range observation.SLOInputs {
		if slo.Total != nil && slo.Bad != nil && *slo.Total > 0 && *slo.Bad / *slo.Total > .01 {
			status = monitoringcontract.OwnerStatusDegraded
		}
	}
	return status
}

var _ monitoringmodulehost.Provider = (*Provider)(nil)
var _ monitoringmodulehost.TraceDetailResolver = (*Provider)(nil)
