package main

import "testing"

func TestIsNewerRelease(t *testing.T) {
	cases := []struct {
		latest  string
		current string
		want    bool
	}{
		{"weknora-plus-v0.9.1-r34", "0.9.1", true},
		{"weknora-plus-v0.9.1-r34", "0.9.1-r33", true},
		{"weknora-plus-v0.9.1-r33", "0.9.1-r34", false},
		{"weknora-plus-v0.9.1-r34", "weknora-plus-v0.9.1-r34", false},
		{"v0.9.2", "0.9.1-r34", true},
		{"v0.9.1", "0.9.1-r34", false},
		{"v0.9.1", "v0.9.1", false},
	}
	for _, tc := range cases {
		if got := isNewerRelease(tc.latest, tc.current); got != tc.want {
			t.Errorf("isNewerRelease(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestNormalizeReleaseTagKeepsForkPrefix(t *testing.T) {
	cases := map[string]string{
		"weknora-plus-v0.9.1-r34": "weknora-plus-v0.9.1-r34",
		"v0.9.1":                  "v0.9.1",
		"0.9.1-r34":               "v0.9.1-r34",
	}
	for input, want := range cases {
		if got := normalizeReleaseTag(input); got != want {
			t.Errorf("normalizeReleaseTag(%q) = %q, want %q", input, got, want)
		}
	}
	full := normalizeReleaseTag("weknora-plus-v0.9.1-r34")
	if !isNewerRelease(full, "0.9.1") {
		t.Errorf("API-style fork tag %q should be newer than 0.9.1", full)
	}
}
