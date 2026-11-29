package monitoringmodel

import (
	"errors"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/apperror"
)

type classifiedError struct{ kind apperror.ErrorKind }

func (err classifiedError) Error() string                { return string(err.kind) }
func (err classifiedError) ApplicationErrorKind() string { return string(err.kind) }

func TestRuntimeStateTracksOnlyServerDeliveryOutcomesInBoundedWindow(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	state := NewRuntimeState()
	state.now = func() time.Time { return now }
	state.RecordMessageDelivery(20*time.Millisecond, nil)
	state.RecordMessageDelivery(30*time.Millisecond, classifiedError{kind: apperror.KindUnavailable})
	state.RecordMessageDelivery(time.Second, classifiedError{kind: apperror.KindBadRequest})
	state.RecordMessageDelivery(time.Second, errors.New("unclassified client-facing error"))

	snapshot := state.Snapshot(now)
	if snapshot.Delivery.Total != 3 || snapshot.Delivery.Failures != 2 || snapshot.Delivery.LatencyTotal != 1050*time.Millisecond {
		t.Fatalf("unexpected delivery window: %#v", snapshot.Delivery)
	}
	if expired := state.Snapshot(now.Add(ObservationWindow + bucketWidth)); expired.Delivery.Total != 0 {
		t.Fatalf("expired observations remain in the bounded window: %#v", expired.Delivery)
	}
}

func TestRuntimeStateCountsSSEConnectionsExactlyOnce(t *testing.T) {
	state := NewRuntimeState()
	closeConnection := state.SSEConnectionOpened()
	if got := state.Snapshot(time.Now()).SSEConnections; got != 1 {
		t.Fatalf("open connections=%d", got)
	}
	closeConnection()
	closeConnection()
	if got := state.Snapshot(time.Now()).SSEConnections; got != 0 {
		t.Fatalf("closed connections=%d", got)
	}
}
