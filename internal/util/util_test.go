package util

import (
	"math"
	"testing"
)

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
		{5.000000000000001, -1, 10},
	}
	for _, tc := range cases {
		if got := Round(tc.value, tc.places); got != tc.want {
			t.Errorf("Round(%v, %d) = %v, want %v", tc.value, tc.places, got, tc.want)
		}
	}
}

// Above 2^52 a float64 division by ten drops low bits; Python rounds the
// exact value.
func TestRoundToTensKeepsLargeValuesExact(t *testing.T) {
	cases := []struct {
		value  float64
		places int
		want   float64
	}{
		{1.0000000000000005e17, -1, 1.0000000000000005e17},
		{-1.0000000000000005e17, -1, -1.0000000000000005e17},
		{1e300, -290, 1e300},
	}
	for _, tc := range cases {
		if got := Round(tc.value, tc.places); got != tc.want {
			t.Errorf("Round(%v, %d) = %v, want %v", tc.value, tc.places, got, tc.want)
		}
	}
}

func TestRoundToTensKeepsTheSignOfZero(t *testing.T) {
	for _, places := range []int{-1, -400, math.MinInt} {
		if got := Round(-4, places); got != 0 || !math.Signbit(got) {
			t.Errorf("Round(-4, %d) = %v, want -0", places, got)
		}
	}
}

func TestRoundToUnitsBeyondEveryFloatIsZero(t *testing.T) {
	for _, places := range []int{-309, -400, math.MinInt} {
		if got := Round(math.MaxFloat64, places); got != 0 {
			t.Errorf("Round(MaxFloat64, %d) = %v, want 0", places, got)
		}
	}
}

// Python raises OverflowError here; Round has no error to return.
func TestRoundAboveTheLargestFloatIsInfinite(t *testing.T) {
	if got := Round(math.MaxFloat64, -308); !math.IsInf(got, 1) {
		t.Errorf("Round(MaxFloat64, -308) = %v, want +Inf", got)
	}
}
