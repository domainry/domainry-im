package monitoring

import (
	"testing"
	"time"

	"github.com/domainry/domainry-im/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
)

type databaseStub struct {
	snapshot monitoringmodel.DatabaseSnapshot
}

func (stub databaseStub) IMMonitoringSnapshot() monitoringmodel.DatabaseSnapshot {
	return stub.snapshot
}

func TestProviderExposesIMRuntimeFactsWithoutInventingAQueueOrQuota(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	provider, err := NewProvider(Sources{
		Database: databaseStub{snapshot: monitoringmodel.DatabaseSnapshot{InUse: 9, MaxOpenConnections: 10}},
		Runtime: func() monitoringmodel.RuntimeSnapshot {
			return monitoringmodel.RuntimeSnapshot{SSEConnections: 4, Delivery: monitoringmodel.DeliverySnapshot{Total: 10, Failures: 1, LatencyTotal: time.Second}}
		},
	}, "saas")
	if err != nil {
		t.Fatal(err)
	}
	provider.now = func() time.Time { return now }
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := observation.Validate(); err != nil {
		t.Fatal(err)
	}
	if observation.Status != monitoringcontract.OwnerStatusDegraded || observation.Descriptor.Owner != "im" || observation.Descriptor.Topology != "saas" {
		t.Fatalf("unexpected IM observation: %#v", observation)
	}
	if len(observation.Queues) != 0 || len(observation.Descriptor.QueueKeys) != 0 {
		t.Fatalf("IM invented a server-side delivery queue: %#v", observation.Queues)
	}
	database := capacityByKey(observation, capacityDatabasePool)
	if database == nil || database.Current == nil || *database.Current != 9 || database.ConfiguredLimit == nil || *database.ConfiguredLimit != 10 || database.State != monitoringcontract.CapacityStateCritical {
		t.Fatalf("database pool capacity is incomplete: %#v", database)
	}
	sse := capacityByKey(observation, capacitySSEConnections)
	if sse == nil || sse.Current == nil || *sse.Current != 4 || sse.ConfiguredLimit != nil {
		t.Fatalf("SSE current usage should be known without a fake limit: %#v", sse)
	}
	quota := capacityByKey(observation, capacityProviderQuota)
	if quota == nil || quota.Meta.Availability != monitoringcontract.AvailabilityNotConfigured || quota.Current != nil || quota.ConfiguredLimit != nil {
		t.Fatalf("external provider quota should be explicitly not configured: %#v", quota)
	}
	dependency := observation.Dependencies[0]
	if dependency.State != monitoringcontract.DependencyDegraded || dependency.ErrorRatio == nil || *dependency.ErrorRatio != .1 || dependency.LatencySeconds == nil || *dependency.LatencySeconds != .1 {
		t.Fatalf("message persistence dependency is incomplete: %#v", dependency)
	}
	slo := observation.SLOInputs[0]
	if slo.Total == nil || *slo.Total != 10 || slo.Good == nil || *slo.Good != 9 || slo.Bad == nil || *slo.Bad != 1 {
		t.Fatalf("message delivery SLO is incomplete: %#v", slo)
	}
}

func TestProviderRejectsMissingSourcesAndUnknownDatabaseLimit(t *testing.T) {
	if _, err := NewProvider(Sources{}, "saas"); err == nil {
		t.Fatal("missing sources were accepted")
	}
	provider, err := NewProvider(Sources{Database: databaseStub{}, Runtime: func() monitoringmodel.RuntimeSnapshot { return monitoringmodel.RuntimeSnapshot{} }}, "module")
	if err != nil {
		t.Fatal(err)
	}
	observation, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	database := capacityByKey(observation, capacityDatabasePool)
	if database == nil || database.Meta.Availability != monitoringcontract.AvailabilityUnknown || database.Current != nil || database.ConfiguredLimit != nil {
		t.Fatalf("unknown database limit was exposed as numeric capacity: %#v", database)
	}
}

func capacityByKey(observation monitoringcontract.OwnerObservation, key string) *monitoringcontract.CapacityObservation {
	for index := range observation.Capacities {
		if observation.Capacities[index].Key == key {
			return &observation.Capacities[index]
		}
	}
	return nil
}
