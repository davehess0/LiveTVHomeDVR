package main

import (
	"strings"
	"testing"
)

func TestParseEDL(t *testing.T) {
	got := parseEDL(strings.NewReader("612.41\t733.20\t0\n0.00\t31.50\t0\n\nbad line\n900\t880\t0\n1400.1 1520.9 3\n"))
	want := [][2]float64{{0, 31.5}, {612.41, 733.2}, {1400.1, 1520.9}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("break %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func TestSaneBreaks(t *testing.T) {
	// A 35-minute recording: a detector thrown by Pluto's jumping clock reported a 26-hour break.
	got := saneBreaks([][2]float64{{0, 95}, {34.67, 95353.55}, {600, 780}, {1900, 2500}, {2300, 2390}}, 2100)
	want := [][2]float64{{0, 95}, {600, 780}, {2300, 2390}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("break %d: %v, want %v", i, got[i], want[i])
		}
	}
}
