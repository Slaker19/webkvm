package api

import "testing"

// rc4 is numerically newer than the last stable release: the panel offered a
// downgrade to v0.1.15-fix01 because the source checkout's commit label was
// "local".
func TestUpdateAvailableDoesNotOfferDowngrade(t *testing.T) {
	if updateAvailable("v0.1.15-fix01", "0.1.16-rc4", "local", "abc123", true) {
		t.Fatal("rc4 must not be offered a downgrade")
	}
	if updateAvailable("v0.1.15-fix01", "0.1.16-rc4", "local", "abc123", false) {
		t.Fatal("rc4 must not be offered a downgrade in release mode either")
	}
}

func TestUpdateAvailableOffersNewerRelease(t *testing.T) {
	if !updateAvailable("v0.1.16", "0.1.15", "abc", "def", false) {
		t.Fatal("a newer release must be offered")
	}
	if !updateAvailable("v0.1.15-fix01", "0.1.15", "abc", "def", false) {
		t.Fatal("a -fix release must be offered")
	}
}

func TestUpdateAvailableDevCheckout(t *testing.T) {
	if !updateAvailable("v0.1.15", "dev", "abc", "def", true) {
		t.Fatal("a dev checkout behind main must be offered an update")
	}
	if updateAvailable("v0.1.15", "dev", "abc", "abc", true) {
		t.Fatal("a dev checkout at the latest commit must not nag")
	}
}
