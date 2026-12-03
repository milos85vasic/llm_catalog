package provider

import (
	"errors"
	"fmt"
)

var (
	// ErrDuplicateProvider is returned when two providers claim the same identity.
	ErrDuplicateProvider = errors.New("provider: duplicate provider id")
	// ErrUnsupported is returned when a provider is asked for a capability it does not
	// declare. It is not a failure of the provider.
	ErrUnsupported = errors.New("provider: capability not supported")
	// ErrProviderDisabled is returned when a provider is called while disabled.
	ErrProviderDisabled = errors.New("provider: provider is disabled")
	// ErrNotRegistered is returned when a provider id is unknown.
	ErrNotRegistered = errors.New("provider: provider not registered")
	// ErrInvalidCapability is returned for a capability outside the known set.
	ErrInvalidCapability = errors.New("provider: invalid capability")
	// ErrNotImplemented is returned when a provider declares a capability it cannot honour.
	ErrNotImplemented = errors.New("provider: capability declared but not implemented")
	// ErrNoProvider is returned when no enabled provider can perform a capability.
	ErrNoProvider = errors.New("provider: no enabled provider for capability")
)

// DuplicateError names both conflicting providers so the operator does not have to guess
// which registration to remove.
type DuplicateError struct {
	ID       string
	Existing string
	Incoming string
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("%v %q (registered: %s, incoming: %s)", ErrDuplicateProvider, e.ID, e.Existing, e.Incoming)
}

// Unwrap allows errors.Is(err, ErrDuplicateProvider).
func (e *DuplicateError) Unwrap() error { return ErrDuplicateProvider }

// NotImplementedError reports a provider advertising a capability it does not implement.
type NotImplementedError struct {
	ID         string
	Capability Capability
}

func (e *NotImplementedError) Error() string {
	return fmt.Sprintf("%v: provider %q declares %q", ErrNotImplemented, e.ID, e.Capability)
}

// Unwrap allows errors.Is(err, ErrNotImplemented).
func (e *NotImplementedError) Unwrap() error { return ErrNotImplemented }

// NoProviderError reports that a capability has no usable provider, naming what was tried.
type NoProviderError struct {
	Capability Capability
	Registered int
	Enabled    int
}

func (e *NoProviderError) Error() string {
	return fmt.Sprintf("%v %q (registered: %d, enabled: %d)", ErrNoProvider, e.Capability, e.Registered, e.Enabled)
}

// Unwrap allows errors.Is(err, ErrNoProvider).
func (e *NoProviderError) Unwrap() error { return ErrNoProvider }
