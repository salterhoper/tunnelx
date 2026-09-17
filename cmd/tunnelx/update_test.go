package main

import (
	"testing"
)

func TestParseSemver(t *testing.T) {
	tests := []struct {
		in    string
		major int
		minor int
		patch int
		ok    bool
	}{
		{"v1.0.0", 1, 0, 0, true},
		{"v1.2.3", 1, 2, 3, true},
		{"1.2.3", 1, 2, 3, true},
		{"v2.0", 2, 0, 0, true},
		{"v1.0.0-beta.1", 1, 0, 0, true},
		{"invalid", 0, 0, 0, false},
		{"", 0, 0, 0, false},
	}

	for _, tt := range tests {
		maj, min, patch, ok := parseSemver(tt.in)
		if ok != tt.ok {
			t.Errorf("parseSemver(%q) ok = %v, want %v", tt.in, ok, tt.ok)
		}
		if ok {
			if maj != tt.major || min != tt.minor || patch != tt.patch {
				t.Errorf("parseSemver(%q) = (%d, %d, %d), want (%d, %d, %d)",
					tt.in, maj, min, patch, tt.major, tt.minor, tt.patch)
			}
		}
	}
}

func TestIsNewer(t *testing.T) {
	tests := []struct {
		latest  string
		current string
		want    bool
	}{
		{"v1.1.0", "v1.0.0", true},
		{"v1.0.1", "v1.0.0", true},
		{"v2.0.0", "v1.9.9", true},
		{"v1.0.0", "v1.0.0", false},
		{"v1.0.0", "v1.1.0", false},
		{"v1.0.0", "dev", false},
		{"v1.0.0", "", false},
		{"", "v1.0.0", false},
	}

	for _, tt := range tests {
		got := isNewer(tt.latest, tt.current)
		if got != tt.want {
			t.Errorf("isNewer(%q, %q) = %v, want %v", tt.latest, tt.current, got, tt.want)
		}
	}
}
