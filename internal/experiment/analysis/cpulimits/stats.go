package cpulimits

import "math"

func betaFraction(a, b, x float64) float64 {
	const tiny = 1e-300

	c := 1.0

	d := 1 - (a+b)*x/(a+1)
	if math.Abs(d) < tiny {
		d = tiny
	}

	d = 1 / d
	result := d

	for iteration := 1; iteration <= 200; iteration++ {
		i := float64(iteration)
		twice := 2 * i
		coef := i * (b - i) * x / ((a + twice - 1) * (a + twice))

		d = 1 + coef*d
		if math.Abs(d) < tiny {
			d = tiny
		}

		c = 1 + coef/c
		if math.Abs(c) < tiny {
			c = tiny
		}

		d = 1 / d
		result *= d * c
		coef = -(a + i) * (a + b + i) * x / ((a + twice) * (a + twice + 1))

		d = 1 + coef*d
		if math.Abs(d) < tiny {
			d = tiny
		}

		c = 1 + coef/c
		if math.Abs(c) < tiny {
			c = tiny
		}

		d = 1 / d
		change := d * c

		result *= change
		if math.Abs(change-1) < 3e-14 {
			return result
		}
	}

	return math.NaN()
}

func beta(x, a, b float64) float64 {
	if x <= 0 {
		return 0
	}

	if x >= 1 {
		return 1
	}

	ab, _ := math.Lgamma(a + b)
	aa, _ := math.Lgamma(a)
	bb, _ := math.Lgamma(b)

	front := math.Exp(ab - aa - bb + a*math.Log(x) + b*math.Log1p(-x))
	if x < (a+1)/(a+b+2) {
		return front * betaFraction(a, b, x) / a
	}

	return 1 - front*betaFraction(b, a, 1-x)/b
}

func studentCDF(v float64, df int) float64 {
	if v == 0 {
		return 0.5
	}

	d := float64(df)

	b := beta(d/(d+v*v), d/2, 0.5)
	if v > 0 {
		return 1 - b/2
	}

	return b / 2
}

func studentQuantile(p float64, df int) float64 {
	lo, hi := 0.0, 1.0
	for studentCDF(hi, df) < p {
		hi *= 2
	}

	for range 80 {
		mid := (lo + hi) / 2
		if studentCDF(mid, df) < p {
			lo = mid
		} else {
			hi = mid
		}
	}

	return (lo + hi) / 2
}
