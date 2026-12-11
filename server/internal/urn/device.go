package urn

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

type Device struct {
	ID uuid.UUID

	checked bool
	err     error
}

func NewDevice(id uuid.UUID) Device {
	c := Device{
		ID:      id,
		checked: false,
		err:     nil,
	}

	_ = c.validate()

	return c
}

func ParseDevice(value string) (Device, error) {
	if value == "" {
		return Device{}, fmt.Errorf("%w: empty string", ErrInvalid)
	}

	parts := strings.SplitN(value, delimiter, 2)
	if len(parts) != 2 || parts[1] == "" || strings.Contains(parts[1], delimiter) {
		return Device{}, fmt.Errorf("%w: expected two segments (device:<uuid>)", ErrInvalid)
	}

	if parts[0] != "device" {
		truncated := parts[0][:min(maxSegmentLength, len(parts[0]))]
		return Device{}, fmt.Errorf("%w: expected device urn (got: %q)", ErrInvalid, truncated)
	}

	id, err := uuid.Parse(parts[1])
	if err != nil {
		return Device{}, fmt.Errorf("%w: invalid device uuid", ErrInvalid)
	}
	if id == uuid.Nil {
		return Device{}, fmt.Errorf("%w: empty device uuid", ErrInvalid)
	}

	return NewDevice(id), nil
}

func (u Device) IsZero() bool {
	return u.ID == uuid.Nil
}

func (u Device) String() string {
	return "device" + delimiter + u.ID.String()
}

func (u Device) MarshalJSON() ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}

	b, err := json.Marshal(u.String())
	if err != nil {
		return nil, fmt.Errorf("device urn to json: %w", err)
	}

	return b, nil
}

func (u *Device) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("read device urn string from json: %w", err)
	}

	parsed, err := ParseDevice(s)
	if err != nil {
		return fmt.Errorf("parse device urn json string: %w", err)
	}

	*u = parsed

	return nil
}

func (u *Device) Scan(value any) error {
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
		return fmt.Errorf("cannot scan %T into Device", value)
	}

	parsed, err := ParseDevice(s)
	if err != nil {
		return fmt.Errorf("scan database value: %w", err)
	}

	*u = parsed

	return nil
}

func (u Device) Value() (driver.Value, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}

	return u.String(), nil
}

func (u Device) MarshalText() ([]byte, error) {
	if err := u.validate(); err != nil {
		return nil, fmt.Errorf("marshal device urn text: %w", err)
	}

	return []byte(u.String()), nil
}

func (u *Device) UnmarshalText(text []byte) error {
	parsed, err := ParseDevice(string(text))
	if err != nil {
		return fmt.Errorf("unmarshal device urn text: %w", err)
	}

	*u = parsed

	return nil
}

func (u *Device) validate() error {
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
