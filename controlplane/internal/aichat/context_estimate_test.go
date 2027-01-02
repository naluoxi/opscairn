package aichat

import "testing"

func TestVisionEstimate(t *testing.T) {
	m := Model{Model: "gpt-6.3-astra", Protocol: "responses"}
	for size, want := range map[int]int{0: 2048, 256: 91, 1024: 1243, 2048: 4930} {
		if got := visionEstimate(m, size, size); got != want {
			t.Fatalf("size=%d got %d want %d", size, got, want)
		}
	}
}

func TestContextByteEstimate(t *testing.T) {
	for input, want := range map[string]int{"": 0, "1234": 1, "abcd!": 2, "你好呀": 3, "🌲": 1} {
		if got := textCost(input); got != want {
			t.Errorf("%q: got %d, want %d", input, got, want)
		}
	}
}
