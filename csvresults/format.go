package csvresults

/*
==================================================================================
  Number formatting and KPI arithmetic of the reference results.

  The CSV files of the supplementary repository of Adamczyk & Kliks
  (https://github.com/czezy/O-RAN_CMF_CM2023, simulation_results/) were written
  by a Python simulator: floats are Python repr() strings ("1.0", "0.08",
  "17.140000000000107", "nan") and the network KPIs come from the per-BS
  values with a specific summation order. The functions below reproduce both,
  so that the same inputs give byte-identical files (verified against the
  78 reference files, see results_test.go).
==================================================================================
*/

import (
	"math"
	"strconv"
	"strings"
)

// PyFloat formats v like Python's repr(float): shortest round-trip digits,
// fixed notation for 1e-4 <= |v| < 1e16 with ".0" for integral values,
// scientific notation ("1e-05", "1.5e+16") otherwise, "nan", "inf", "-inf".
func PyFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "nan"
	case math.IsInf(v, 1):
		return "inf"
	case math.IsInf(v, -1):
		return "-inf"
	}
	if v == 0 {
		if math.Signbit(v) {
			return "-0.0"
		}
		return "0.0"
	}
	e := strconv.FormatFloat(v, 'e', -1, 64)
	exp, _ := strconv.Atoi(e[strings.IndexByte(e, 'e')+1:])
	if exp < -4 || exp >= 16 {
		// Go and Python agree here: at least two exponent digits, explicit sign.
		return e
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsRune(s, '.') {
		s += ".0"
	}
	return s
}

// numpyMean is numpy.mean of a float64 array: numpy's pairwise summation
// (8 accumulators, blocks of 128) divided by the number of elements. It is
// how the reference "avail" files average the per-BS availability.
func numpyMean(a []float64) float64 {
	if len(a) == 0 {
		return math.NaN()
	}
	return pairwiseSum(a) / float64(len(a))
}

// pairwiseSum mirrors numpy's pairwise_sum (numpy/core/src/umath/loops_utils.h).
func pairwiseSum(a []float64) float64 {
	n := len(a)
	switch {
	case n < 8:
		res := math.Copysign(0, -1)
		for _, x := range a {
			res += x
		}
		return res
	case n <= 128:
		var r [8]float64
		copy(r[:], a[:8])
		i := 8
		for ; i < n-n%8; i += 8 {
			for k := 0; k < 8; k++ {
				r[k] += a[i+k]
			}
		}
		res := ((r[0] + r[1]) + (r[2] + r[3])) + ((r[4] + r[5]) + (r[6] + r[7]))
		for ; i < n; i++ {
			res += a[i]
		}
		return res
	default:
		n2 := n / 2
		n2 -= n2 % 8
		return pairwiseSum(a[:n2]) + pairwiseSum(a[n2:])
	}
}

// jainIndex is the "lb ratio" of the reference results: Jain's fairness index
// (sum x)^2 / (n * sum x^2) of the BS loads (load = 1 - availability), with
// plain left-to-right sums. All loads zero gives nan (0/0), as in the files.
func jainIndex(loads []float64) float64 {
	if len(loads) == 0 {
		return math.NaN()
	}
	s, q := 0.0, 0.0
	for _, x := range loads {
		s += x
	}
	for _, x := range loads {
		q += x * x
	}
	return s * s / (float64(len(loads)) * q)
}

// meanOf is a plain left-to-right mean; nan for an empty list.
func meanOf(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}
