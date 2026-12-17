package util

import "testing"

// Expected values are Python's round(value, places).
var roundCases = []struct {
	value  float64
	places int
	want   float64
}{
	{0.0005, 3, 0.001},
	{0.0025, 3, 0.003},
	{0.0055, 3, 0.005},
	{1.115, 2, 1.11},
	{0.03125, 4, 0.0312},
	{2.5, 0, 2},
	{-0.0025, 3, -0.003},
	{12.3456, 3, 12.346},
}

func TestRoundMatchesPythonAtTies(t *testing.T) {
	for _, tc := range roundCases {
		if got := Round(tc.value, tc.places); got != tc.want {
			t.Errorf("Round(%v, %d) = %v, want %v", tc.value, tc.places, got, tc.want)
		}
	}
}

func TestSecondsBetweenRoundsLikePython(t *testing.T) {
	got := SecondsBetween("2026-01-01T00:00:00Z", "2026-01-01T00:00:00.0025Z")
	if got == nil || *got != 0.003 {
		t.Errorf("SecondsBetween = %v, want 0.003", got)
	}
}

func TestRoundToTensAndHundredsLikePython(t *testing.T) {
	cases := []struct {
		value  float64
		places int
		want   float64
	}{
		{125, -1, 120},
		{135, -1, 140},
		{-125, -1, -120},
		{1250, -2, 1200},
		{149, -2, 100},
		{4, -1, 0},
	}
	for _, tc := range cases {
		if got := Round(tc.value, tc.places); got != tc.want {
			t.Errorf("Round(%v, %d) = %v, want %v", tc.value, tc.places, got, tc.want)
		}
	}
}
