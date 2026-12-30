package actuator

import "math"

// The coefficients and evaluation order below follow fdlibm e_pow.c.
// Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.
//
// Developed at SunPro, a Sun Microsystems, Inc. business.
// Permission to use, copy, modify, and distribute this
// software is freely granted, provided that this notice
// is preserved.

// exchangePow matches StrictMath.pow for the two SafeExchangeProcessor
// calls. Positive reserves put both bases in [1,2] and both results near
// [1,2]. A one-ulp difference in the first power is amplified by the second
// exponent (2000). Go's math.Pow uses a different algorithm.
func exchangePow(base, exponent float64) float64 {
	// A float64 conversion rounds each product before an addition, including
	// on architectures that can fuse a multiply and add.
	mul := func(a, b float64) float64 { return float64(a * b) }
	hi := func(x float64) float64 { return math.Float64frombits(math.Float64bits(x) & 0xffffffff00000000) }

	// Reduce around 1 or 1.5, retaining the split log2 of the center.
	center, centerHi, centerLo, shift := 1.0, 0.0, 0.0, 0.0
	top := math.Float64bits(base) >> 32
	switch {
	case top >= 0x3ffbb67a:
		base *= 0.5
		shift = 1
	case top > 0x3ff3988e:
		center, centerHi, centerLo = 1.5, 0x1.2b8034p-1, 0x1.cfdeb43cfd006p-27
	}
	delta, inv := base-center, 1/(base+center)
	ratio := mul(delta, inv)
	rh := hi(ratio)
	denomHi := hi(base + center)
	denomLo := base - (denomHi - center)
	rl := mul(inv, (delta-mul(rh, denomHi))-mul(rh, denomLo))

	// Compute log2(base) as a high part and a correction.
	q := mul(ratio, ratio)
	p := 0x1.d864a93c9db65p-3 + mul(q, 0x1.a7e284a454eefp-3)
	p = 0x1.17460a91d4101p-2 + mul(q, p)
	p = 0x1.55555518f264dp-2 + mul(q, p)
	p = 0x1.b6db6db6fabffp-2 + mul(q, p)
	p = 0x1.3333333333303p-1 + mul(q, p)
	p = mul(mul(q, q), p) + mul(rl, rh+ratio)
	q = mul(rh, rh)
	a := hi(3 + q + p)
	b := p - ((a - 3) - q)
	u, v := mul(rh, a), mul(rl, a)+mul(b, ratio)
	h := hi(u + v)
	l := v - (h - u)
	h, l = mul(0x1.ec709ep-1, h), mul(-0x1.e2fe0145b01f5p-28, h)+mul(0x1.ec709dc3a03fdp-1, l)+centerLo
	logHi := hi(h + l + centerHi + shift)
	logLo := l - (((logHi - shift) - centerHi) - h)

	// Split exponent*log2(base) into the nearest integer and a small
	// remainder, then evaluate 2^remainder with fdlibm's exp polynomial.
	y := hi(exponent)
	h, l = mul(y, logHi), mul(exponent-y, logHi)+mul(exponent, logLo)
	scale := 0
	if math.Float64bits(h+l)>>32 > 0x3fe00000 {
		scale = 1
		h--
	}
	t := hi(h + l)
	u, v = mul(t, 0x1.62e43p-1), mul(l-(t-h), 0x1.62e42fefa39efp-1)+mul(t, -0x1.05c610ca86c39p-29)
	z := u + v
	w := v - (z - u)
	q = mul(z, z)
	p = -0x1.bbd41c5d26bf1p-20 + mul(q, 0x1.6376972bea4d0p-25)
	p = 0x1.1566aaf25de2cp-14 + mul(q, p)
	p = -0x1.6c16c16bebd93p-9 + mul(q, p)
	p = 0x1.555555555553ep-3 + mul(q, p)
	t = z - mul(q, p)
	r := mul(z, t)/(t-2) - (w + mul(z, w))
	return math.Ldexp(1-(r-z), scale)
}
