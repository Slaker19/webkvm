package backupstore

import (
	"path/filepath"
	"testing"
)

func TestRemoteRunPath(t *testing.T) {
	s := &Store{dataDir: "data"}
	absoluteTarget, err := filepath.Abs("target-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		targetID string
		suffix   string
		want     string
	}{
		{"valid", "target-1", remoteTestSuffix, filepath.Join(s.dataDir, "remote-runs", "target-1", remoteTestSuffix+".json")},
		{"suffix with separator", "target-1", "nested/" + remoteTestSuffix, ""},
		{"parent suffix", "target-1", "..", ""},
		{"empty suffix", "target-1", "", ""},
		{"parent target", "..", remoteTestSuffix, ""},
		{"absolute target", absoluteTarget, remoteTestSuffix, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.remoteRunPath(tt.targetID, tt.suffix)
			if tt.want == "" {
				if err == nil || got != "" {
					t.Fatalf("got (%q, %v), want an error and no path", got, err)
				}
			} else if err != nil || got != tt.want {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}
}
