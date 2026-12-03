package urn

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

type DeviceProfile struct {
	ID uuid.UUID

	checked bool
	err     error
}

func NewDeviceProfile(id uuid.UUID) DeviceProfile {
	c := DeviceProfile{
		ID:      id,
		checked: false,
		err:     nil,
	}

	_ = c.validate()

	return c
}

func ParseDeviceProfile(value string) (DeviceProfile, error) {
	if value == "" {
		return DeviceProfile{}, fmt.Errorf("%w: empty string", ErrInvalid)
	}

	parts := strings.SplitN(value, delimiter, 2)
	if len(parts) != 2 || parts[1] == "" || strings.Contains(parts[1], delimiter) {
		return DeviceProfile{}, fmt.Errorf("%w: expected two segments (device_profile:<uuid>)", ErrInvalid)
	}

	if parts[0] != "device_profile" {
		truncated := parts[0][:min(maxSegmentLength, len(parts[0]))]
		return DeviceProfile{}, fmt.Errorf("%w: expected device_profile urn (got: %q)", ErrInvalid, truncated)
	}

	id, err := uuid.Parse(parts[1])
	if err != nil {
		return DeviceProfile{}, fmt.Errorf("%w: invalid device_profile uuid", ErrInvalid)
	}

	return NewDeviceProfile(id), nil
}

func (u DeviceProfile) IsZero() bool {
	return u.ID == uuid.Nil
}

func (u DeviceProfile) String() string {
	return "device_profile" + delimiter + u.ID.String()
}

func (u DeviceProfile) MarshalJSON() ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}

	b, err := json.Marshal(u.String())
	if err != nil {
		return nil, fmt.Errorf("device_profile urn to json: %w", err)
	}

	return b, nil
}

func (u *DeviceProfile) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("read device_profile urn string from json: %w", err)
	}

	parsed, err := ParseDeviceProfile(s)
	if err != nil {
		return fmt.Errorf("parse device_profile urn json string: %w", err)
	}

	*u = parsed

	return nil
}

func (u *DeviceProfile) Scan(value any) error {
	if value == nil {
		return nil
	}

	var s string
	switch v := value.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("cannot scan %T into DeviceProfile", value)
	}

	parsed, err := ParseDeviceProfile(s)
	if err != nil {
		return fmt.Errorf("scan database value: %w", err)
	}

	*u = parsed

	return nil
}

func (u DeviceProfile) Value() (driver.Value, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}

	return u.String(), nil
}

func (u DeviceProfile) MarshalText() ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, fmt.Errorf("marshal device_profile urn text: %w", err)
	}

	return []byte(u.String()), nil
}

func (u *DeviceProfile) UnmarshalText(text []byte) error {
	parsed, err := ParseDeviceProfile(string(text))
	if err != nil {
		return fmt.Errorf("unmarshal device_profile urn text: %w", err)
	}

	*u = parsed

	return nil
}

func (u *DeviceProfile) validate() error {
	if u.checked {
		return u.err
	}

	u.checked = true

	if u.ID == uuid.Nil {
		u.err = fmt.Errorf("%w: empty id", ErrInvalid)
		return u.err
	}

	return nil
}
