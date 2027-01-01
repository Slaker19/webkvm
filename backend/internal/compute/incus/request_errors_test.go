package incus

import (
	"errors"
	"testing"

	"webkvm/internal/compute"
)

func TestRequestAndStateErrors(t *testing.T) {
	for text, want := range map[string]error{
		`Profile not found`:          compute.ErrInvalidInput,
		`Name "qa-b" already in use`: compute.ErrConflict,
		`Instance DNS name "a" conflict between "eth1" and "eth0"`:     compute.ErrConflict,
		`Failed to listen on 0.0.0.0:80: bind: address already in use`: compute.ErrConflict,
	} {
		if err := mapRequestErr(errors.New(text)); !errors.Is(err, want) {
			t.Errorf("%s: got %v", text, err)
		}
	}
	other := errors.New("disk full")
	if mapRequestErr(other) != other || mapRequestErr(nil) != nil {
		t.Fatal("an unknown error must not change")
	}
	for text, want := range map[string]error{
		"The container is already frozen": compute.ErrDomainAlreadyPaused,
		"Instance is not running":         compute.ErrDomainNotRunning,
		"The instance is already stopped": compute.ErrDomainNotRunning,
	} {
		if err := mapStateConflict(errors.New(text)); !errors.Is(err, want) {
			t.Errorf("%s: got %v", text, err)
		}
	}
}
