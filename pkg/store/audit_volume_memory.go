package store

import "context"

// AddAuditVolume adds each day's events to the tenant's counts under the
// store lock, so a call applies whole.
//
// Spec: §4.7.8
func (s *Memory) AddAuditVolume(_ context.Context, tenantID string, days []AuditVolumeDay) error {
	norm, err := normalizeAuditVolume(days)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range norm {
		if s.auditVolume[tenantID] == nil {
			s.auditVolume[tenantID] = map[string]int64{}
		}
		s.auditVolume[tenantID][d.Day] += d.Events
	}
	return nil
}

// AuditVolume returns the tenant's count for day.
func (s *Memory) AuditVolume(_ context.Context, tenantID, day string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auditVolume[tenantID][day], nil
}

// DeleteAuditVolumeBefore removes every tenant's counts dated before day.
func (s *Memory) DeleteAuditVolumeBefore(_ context.Context, day string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, days := range s.auditVolume {
		for d := range days {
			if d < day {
				delete(days, d)
				n++
			}
		}
	}
	return n, nil
}
