package diskguard

import "testing"

// NaN and Inf parse as floats; uint64(NaN) is platform-defined (0 on
// arm64: the guard silently off), so they must be refused.
func TestParseBytesRefusesNonFinite(t *testing.T) {
	for _, s := range []string{"NaN", "nanMiB", "Inf", "+InfGiB", "1e30TiB"} {
		if v, err := ParseBytes(s); err == nil {
			t.Errorf("ParseBytes(%q) = %d, want an error", s, v)
		}
	}
	if v, err := ParseBytes("256MiB"); err != nil || v != 256<<20 {
		t.Fatalf("256MiB: %d %v", v, err)
	}
}

func TestValidatePercent(t *testing.T) {
	nan := 0.0
	nan = nan / nan
	for _, p := range []float64{-1, 100, 250, nan} {
		if err := (&Guard{MinFreePercent: p}).Validate(); err == nil {
			t.Errorf("percent %v accepted", p)
		}
	}
	if err := (&Guard{MinFreePercent: 5}).Validate(); err != nil {
		t.Fatal(err)
	}
}
