package systemsettings

import (
	"context"
	"encoding/json"
	"strconv"
)

const PersonalSpaceDefaultCapacityBytes = "personal_space.default_capacity_bytes"

// WithPersonalSpaceDefault supplies the validated startup fallback. A persisted
// setting always takes precedence; reading the fallback does not create a row.
func (s *Service) WithPersonalSpaceDefault(capacity int64) *Service {
	s.personalSpaceDefaultBytes = capacity
	return s
}

// PersonalSpaceDefault is an internal configuration read, not an authorization.
func (s *Service) PersonalSpaceDefault(ctx context.Context) (int64, error) {
	setting, err := s.read(ctx, PersonalSpaceDefaultCapacityBytes)
	if err != nil {
		return 0, err
	}
	_, capacity, err := normalizePersonalSpaceCapacity(setting.Value)
	return capacity, err
}

func normalizePersonalSpaceCapacity(value json.RawMessage) (json.RawMessage, int64, error) {
	var text string
	if json.Unmarshal(value, &text) != nil {
		return nil, 0, ErrInvalid
	}
	capacity, err := strconv.ParseInt(text, 10, 64)
	if err != nil || capacity < 256<<20 || capacity > 16<<40 || strconv.FormatInt(capacity, 10) != text {
		return nil, 0, ErrInvalid
	}
	normalized, err := json.Marshal(text)
	return normalized, capacity, err
}
