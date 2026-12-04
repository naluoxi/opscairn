package inventory

import "testing"

func TestSmartDecimalGrammar(t *testing.T) {
	for _, value := range []string{"1/2", "1e999999", "NaN", "Infinity", "+3", "0x10", "201", "-101", "32.1234567"} {
		if validSmartDecimal("temperature", value) {
			t.Errorf("invalid temperature accepted: %s", value)
		}
	}
	for _, value := range []string{"1.5", "-1", "1/2", "1e10"} {
		if validSmartDecimal("media_errors", value) {
			t.Errorf("invalid counter accepted: %s", value)
		}
	}
	for _, value := range []string{"18446744073709551616", "0", "0001"} {
		if !validSmartDecimal("media_errors", value) {
			t.Errorf("exact integer rejected: %s", value)
		}
	}
	for _, value := range []string{"-12.5", "60.1", "200", "0"} {
		if !validSmartDecimal("temperature", value) {
			t.Errorf("valid temperature rejected: %s", value)
		}
	}
}
