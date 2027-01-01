// Package stats has the results maths for Crossroads (TECH_SPEC §7.4):
// two-proportion z-tests, Welch's t-tests, confidence intervals and sample
// sizes. Everything is two-sided at α = 0.05 with power 0.8.
package stats

import "math"

// Summary is one arm's metric: n players, sum and sum of squares of the
// per-player value (0/1 for binary metrics).
type Summary struct {
	N     float64
	Sum   float64
	SumSq float64
}

// Mean of the per-player values.
func (s Summary) Mean() float64 {
	if s.N == 0 {
		return 0
	}
	return s.Sum / s.N
}

// Variance is the sample variance (n−1).
func (s Summary) Variance() float64 {
	if s.N < 2 {
		return 0
	}
	v := (s.SumSq - s.Sum*s.Sum/s.N) / (s.N - 1)
	return math.Max(v, 0)
}

// Result compares a variant to control.
type Result struct {
	Lift       float64 // relative: (variant − control) / control
	LiftLow    float64 // 95% CI of the relative lift
	LiftHigh   float64
	Confidence float64 // 1 − p (two-sided), 0–1
	PValue     float64
}

const (
	zAlpha = 1.959963984540054 // z(0.975)
	zBeta  = 0.841621233572914 // z(0.8)
)

// NormalCDF is Φ(x).
func NormalCDF(x float64) float64 { return 0.5 * math.Erfc(-x/math.Sqrt2) }

// TwoProportion runs a pooled two-proportion z-test for binary metrics.
func TwoProportion(control, variant Summary) Result {
	if control.N == 0 || variant.N == 0 {
		return Result{PValue: 1}
	}
	p1, p2 := control.Mean(), variant.Mean()
	pool := (control.Sum + variant.Sum) / (control.N + variant.N)
	se := math.Sqrt(pool * (1 - pool) * (1/control.N + 1/variant.N))
	r := Result{PValue: 1}
	if se > 0 {
		z := (p2 - p1) / se
		r.PValue = 2 * (1 - NormalCDF(math.Abs(z)))
	}
	// Unpooled standard error for the interval.
	seDiff := math.Sqrt(p1*(1-p1)/control.N + p2*(1-p2)/variant.N)
	r.finish(p1, p2-p1, seDiff)
	return r
}

// Welch runs Welch's unequal-variance t-test for mean metrics.
func Welch(control, variant Summary) Result {
	if control.N < 2 || variant.N < 2 {
		return Result{PValue: 1}
	}
	m1, m2 := control.Mean(), variant.Mean()
	v1, v2 := control.Variance()/control.N, variant.Variance()/variant.N
	se := math.Sqrt(v1 + v2)
	r := Result{PValue: 1}
	if se > 0 {
		t := (m2 - m1) / se
		df := (v1 + v2) * (v1 + v2) / (v1*v1/(control.N-1) + v2*v2/(variant.N-1))
		r.PValue = 2 * (1 - StudentCDF(math.Abs(t), df))
	}
	r.finish(m1, m2-m1, se)
	return r
}

func (r *Result) finish(base, diff, seDiff float64) {
	r.Confidence = 1 - r.PValue
	if base != 0 {
		r.Lift = diff / base
		r.LiftLow = (diff - zAlpha*seDiff) / base
		r.LiftHigh = (diff + zAlpha*seDiff) / base
	}
}

// SampleSizeProportion is players needed per arm to detect a relative
// change mde from baseline p: n = 2 (z₁₋α/₂ + z₁₋β)² p(1−p) / δ², δ = p·mde.
func SampleSizeProportion(p, mde float64) float64 {
	d := p * mde
	if d <= 0 || p <= 0 || p >= 1 {
		return math.Inf(1)
	}
	return math.Ceil(2 * (zAlpha + zBeta) * (zAlpha + zBeta) * p * (1 - p) / (d * d))
}

// SampleSizeMean is the same for a mean with variance σ²: δ = mean·mde.
func SampleSizeMean(mean, variance, mde float64) float64 {
	d := math.Abs(mean * mde)
	if d <= 0 || variance <= 0 {
		return math.Inf(1)
	}
	return math.Ceil(2 * (zAlpha + zBeta) * (zAlpha + zBeta) * variance / (d * d))
}

// MinGuardrailSample is the players per arm before a guardrail can act, so
// a rollout isn't paused on noise from a handful of players.
const MinGuardrailSample = 100

// GuardrailBreached reports whether the variant's metric dropped by more
// than maxDrop (absolute, in the metric's units) versus control, with at
// least 95% one-sided confidence that the drop exceeds zero.
func GuardrailBreached(control, variant Summary, binary bool, maxDrop float64) bool {
	if control.N < MinGuardrailSample || variant.N < MinGuardrailSample {
		return false
	}
	drop := control.Mean() - variant.Mean()
	if drop <= maxDrop {
		return false
	}
	var r Result
	if binary {
		r = TwoProportion(control, variant)
	} else {
		r = Welch(control, variant)
	}
	return r.PValue/2 < 0.05 // one-sided
}

// StudentCDF is the CDF of Student's t with df degrees of freedom.
func StudentCDF(t, df float64) float64 {
	if df <= 0 {
		return NormalCDF(t)
	}
	x := df / (df + t*t)
	p := 0.5 * regIncBeta(df/2, 0.5, x)
	if t > 0 {
		return 1 - p
	}
	return p
}

// regIncBeta is the regularized incomplete beta I_x(a, b) (Numerical
// Recipes continued fraction).
func regIncBeta(a, b, x float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	lbeta, _ := math.Lgamma(a + b)
	la, _ := math.Lgamma(a)
	lb, _ := math.Lgamma(b)
	front := math.Exp(math.Log(x)*a + math.Log(1-x)*b - (la + lb - lbeta))
	if x < (a+1)/(a+b+2) {
		return front * betacf(a, b, x) / a
	}
	return 1 - front*betacf(b, a, 1-x)/b
}

func betacf(a, b, x float64) float64 {
	const eps, tiny = 1e-14, 1e-300
	qab, qap, qam := a+b, a+1, a-1
	c, d := 1.0, 1-qab*x/qap
	if math.Abs(d) < tiny {
		d = tiny
	}
	d = 1 / d
	h := d
	for m := 1; m <= 300; m++ {
		mf := float64(m)
		m2 := 2 * mf
		aa := mf * (b - mf) * x / ((qam + m2) * (a + m2))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		h *= d * c
		aa = -(a + mf) * (qab + mf) * x / ((a + m2) * (qap + m2))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		del := d * c
		h *= del
		if math.Abs(del-1) < eps {
			break
		}
	}
	return h
}
