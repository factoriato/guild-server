package stats

import (
	"math"
	"testing"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.6f, want %.6f (±%g)", name, got, want, tol)
	}
}

// Worked example: 200/1000 vs 240/1000. Pooled p = 0.22,
// SE = sqrt(0.22·0.78·(2/1000)) = 0.018525, z = 0.04/0.018525 = 2.1592,
// p = 0.03083 (two-sided).
func TestTwoProportionWorkedExample(t *testing.T) {
	r := TwoProportion(Summary{N: 1000, Sum: 200, SumSq: 200}, Summary{N: 1000, Sum: 240, SumSq: 240})
	near(t, "p-value", r.PValue, 0.03083, 0.0002)
	near(t, "confidence", r.Confidence, 0.96917, 0.0002)
	near(t, "lift", r.Lift, 0.20, 1e-9)
	// Unpooled SE of the difference = sqrt(.2·.8/1000 + .24·.76/1000) = 0.018515
	near(t, "lift low", r.LiftLow, (0.04-1.959964*0.018515)/0.2, 0.0005)
}

// Worked example (Welch): means 20 vs 22, SD 5 (n 30) vs 6 (n 35).
// SE = sqrt(25/30 + 36/35) = 1.36454, t = 1.46570, df = 62.96, p = 0.1477.
func TestWelchWorkedExample(t *testing.T) {
	mk := func(n, mean, sd float64) Summary {
		sum := n * mean
		return Summary{N: n, Sum: sum, SumSq: sd*sd*(n-1) + sum*sum/n}
	}
	r := Welch(mk(30, 20, 5), mk(35, 22, 6))
	near(t, "p-value", r.PValue, 0.1477, 0.001)
	near(t, "lift", r.Lift, 0.10, 1e-9)
}

// Student's t: known quantiles.
func TestStudentCDF(t *testing.T) {
	near(t, "t(2.228, df 10)", StudentCDF(2.228, 10), 0.975, 0.0005)
	near(t, "t(1.96, df ∞≈1e6)", StudentCDF(1.96, 1e6), 0.975, 0.0005)
	near(t, "t(0, df 5)", StudentCDF(0, 5), 0.5, 1e-9)
	near(t, "t(-2.571, df 5)", StudentCDF(-2.571, 5), 0.025, 0.0005)
}

// n = 2(1.95996 + 0.84162)² · 0.2 · 0.8 / 0.02² = 6279.2 → 6280.
func TestSampleSize(t *testing.T) {
	near(t, "proportion", SampleSizeProportion(0.2, 0.1), 6280, 0)
	// Mean: σ² = 100, mean 50, mde 5% → δ = 2.5: n = 2·7.8489·100/6.25 = 251.2 → 252.
	near(t, "mean", SampleSizeMean(50, 100, 0.05), 252, 0)
	if !math.IsInf(SampleSizeProportion(0, 0.1), 1) {
		t.Fatal("no baseline means no estimate")
	}
}

func TestGuardrail(t *testing.T) {
	control := Summary{N: 5000, Sum: 4950, SumSq: 4950} // 99% crash-free
	bad := Summary{N: 5000, Sum: 4800, SumSq: 4800}     // 96%
	ok := Summary{N: 5000, Sum: 4945, SumSq: 4945}      // 98.9%
	if !GuardrailBreached(control, bad, true, 0.01) {
		t.Fatal("a 3-point drop must breach a 1-point guardrail")
	}
	if GuardrailBreached(control, ok, true, 0.01) {
		t.Fatal("a 0.1-point drop must not breach")
	}
	if GuardrailBreached(Summary{N: 10, Sum: 10}, Summary{N: 10, Sum: 7}, true, 0.01) {
		t.Fatal("tiny samples can't be significant")
	}
}
