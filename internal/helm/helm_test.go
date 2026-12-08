package helm

import "testing"

func TestIsTransient(t *testing.T) {
	for msg, want := range map[string]bool{
		`Error: UPGRADE FAILED: Patch "https://1.2.3.4:6443/api/v1/...": http2: client connection lost`: true,
		"read tcp 10.0.0.1:5000->1.2.3.4:6443: read: connection reset by peer":                          true,
		`Error: INSTALLATION FAILED: chart "nope" version "1.0" not found`:                              false,
		"Error: UPGRADE FAILED: another operation (install/upgrade/rollback) is in progress":            false,
	} {
		if got := isTransient(msg); got != want {
			t.Errorf("isTransient(%q) = %t, want %t", msg, got, want)
		}
	}
}

func TestPendingRecovery(t *testing.T) {
	for status, want := range map[string]string{
		"pending-install":  "uninstall",
		"pending-upgrade":  "rollback",
		"pending-rollback": "rollback",
		"deployed":         "",
		"failed":           "",
		"":                 "",
	} {
		if got := pendingRecovery(status); got != want {
			t.Errorf("pendingRecovery(%q) = %q, want %q", status, got, want)
		}
	}
}
