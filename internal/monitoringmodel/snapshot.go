package monitoringmodel

import (
	"sync"
	"time"

	"github.com/domainry/domainry-foundation/apperror"
)

const (
	ObservationWindow = 5 * time.Minute
	bucketWidth       = 10 * time.Second
	bucketCount       = int(ObservationWindow / bucketWidth)
)

type DatabaseSnapshot struct {
	InUse              int64
	MaxOpenConnections int64
	WaitCount          int64
	WaitDuration       time.Duration
}

type DeliverySnapshot struct {
	Total        int64
	Failures     int64
	LatencyTotal time.Duration
}

type RuntimeSnapshot struct {
	SSEConnections int64
	Delivery       DeliverySnapshot
}

type RuntimeObserver interface {
	RecordMessageDelivery(time.Duration, error)
	SSEConnectionOpened() func()
}

type deliveryBucket struct {
	slot         int64
	total        int64
	failures     int64
	latencyNanos int64
}

type RuntimeState struct {
	mu             sync.Mutex
	now            func() time.Time
	sseConnections int64
	delivery       [bucketCount]deliveryBucket
}

func NewRuntimeState() *RuntimeState {
	return &RuntimeState{now: func() time.Time { return time.Now().UTC() }}
}

func (state *RuntimeState) RecordMessageDelivery(duration time.Duration, err error) {
	if state == nil || !deliveryOutcome(err) {
		return
	}
	now := state.now().UTC()
	slot := now.UnixNano() / int64(bucketWidth)
	index := int(slot % int64(bucketCount))
	state.mu.Lock()
	defer state.mu.Unlock()
	bucket := &state.delivery[index]
	if bucket.slot != slot {
		*bucket = deliveryBucket{slot: slot}
	}
	bucket.total++
	if err != nil {
		bucket.failures++
	}
	bucket.latencyNanos += duration.Nanoseconds()
}

func (state *RuntimeState) SSEConnectionOpened() func() {
	if state == nil {
		return func() {}
	}
	state.mu.Lock()
	state.sseConnections++
	state.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			state.mu.Lock()
			if state.sseConnections > 0 {
				state.sseConnections--
			}
			state.mu.Unlock()
		})
	}
}

func (state *RuntimeState) Snapshot(now time.Time) RuntimeSnapshot {
	if state == nil {
		return RuntimeSnapshot{}
	}
	now = now.UTC()
	minimumSlot := now.Add(-ObservationWindow).UnixNano() / int64(bucketWidth)
	state.mu.Lock()
	defer state.mu.Unlock()
	out := RuntimeSnapshot{SSEConnections: state.sseConnections}
	for _, bucket := range state.delivery {
		if bucket.slot <= minimumSlot {
			continue
		}
		out.Delivery.Total += bucket.total
		out.Delivery.Failures += bucket.failures
		out.Delivery.LatencyTotal += time.Duration(bucket.latencyNanos)
	}
	return out
}

func deliveryOutcome(err error) bool {
	if err == nil {
		return true
	}
	switch apperror.KindOf(err) {
	case apperror.KindInternal, apperror.KindUnavailable, apperror.KindRateLimited:
		return true
	default:
		return false
	}
}

var _ RuntimeObserver = (*RuntimeState)(nil)
