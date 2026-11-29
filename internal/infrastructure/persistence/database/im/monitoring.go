package im

import "github.com/domainry/domainry-im/internal/monitoringmodel"

func (s *Store) IMMonitoringSnapshot() monitoringmodel.DatabaseSnapshot {
	if s == nil || s.database == nil {
		return monitoringmodel.DatabaseSnapshot{}
	}
	stats := s.database.Stats()
	return monitoringmodel.DatabaseSnapshot{
		InUse:              int64(stats.InUse),
		MaxOpenConnections: int64(stats.MaxOpenConnections),
		WaitCount:          stats.WaitCount,
		WaitDuration:       stats.WaitDuration,
	}
}
