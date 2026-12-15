package platform

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDetectTrueNAS(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	dir := t.TempDir()
	version := filepath.Join(dir, "version")
	if err := os.WriteFile(version, []byte("25.10.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	found := func(string) (string, error) { return "/usr/bin/midclt", nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }

	tests := []struct {
		name string
		file string
		lp   func(string) (string, error)
		want bool
	}{
		{"both present", version, found, true},
		{"no midclt", version, missing, false},
		{"no version file", filepath.Join(dir, "nope"), found, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detectTrueNAS(tt.file, tt.lp); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
