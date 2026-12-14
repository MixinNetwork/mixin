package bulletproofs

import (
	"bytes"
	"io"
	"math"
	"slices"
	"testing"

	"filippo.io/edwards25519"
	"github.com/stretchr/testify/require"
)

// The first non-canonical scalar, in little-endian order.
var testScalarOrder = Scalar{
	0xed, 0xd3, 0xf5, 0x5c, 0x1a, 0x63, 0x12, 0x58,
	0xd6, 0x9c, 0xf7, 0xa2, 0xde, 0xf9, 0xde, 0x14,
	31: 0x10,
}

func TestParseScalarBoundaries(t *testing.T) {
	last := testScalarOrder
	last[0]--
	got, err := ParseScalar(last[:])
	require.NoError(t, err)
	require.Equal(t, last, got)
	for _, input := range [][]byte{last[:31], make([]byte, 33), testScalarOrder[:]} {
		got, err := ParseScalar(input)
		require.ErrorIs(t, err, ErrInvalidScalar)
		require.Zero(t, got)
	}
}

func TestProofFieldValidation(t *testing.T) {
	proof, commitments, err := Prove([]uint64{42}, []Scalar{testBlind(9)}, newScalarSequenceReader())
	require.NoError(t, err)
	wire, err := proof.MarshalBinary()
	require.NoError(t, err)

	// Verify normally rejects malformed encodings before the range reduction
	// and inner-product verifier see them. Exercise both steps directly and
	// check that rejected inputs contribute no terms to the batch.
	point, err := decodeCommitment(commitments[0])
	require.NoError(t, err)
	points := []*edwards25519.Point{point}
	accumulate := func(v *batchVerifier, candidate *Proof) bool {
		tr := startTranscript(points)
		data, err := computeRange(points, tr, candidate.A)
		if err != nil {
			return false
		}
		return v.accumulateWeighted(data.aHat, &data.y, tr, candidate, scalarOne)
	}
	var control batchVerifier
	require.True(t, accumulate(&control, proof))
	require.True(t, control.verify())
	checkRejected := func(t *testing.T, candidate *Proof) {
		t.Helper()
		var v batchVerifier
		require.False(t, accumulate(&v, candidate))
		require.Equal(t, batchVerifier{}, v)
	}

	// y = 2 has no corresponding x. The identity with its sign bit set
	// decodes in edwards25519 but is not a canonical encoding of x = 0.
	offCurve := EncodedPoint{2}
	negativeZero := EncodedPoint{1, 31: 0x80}
	const left = 6*32 + 1
	right := left + len(proof.L)*32 + 1
	for _, tc := range []struct {
		name   string
		offset int
		bad    [32]byte
		field  func(*Proof) []byte
	}{
		{"A", 0, offCurve, func(p *Proof) []byte { return p.A[:] }},
		{"A1", 32, negativeZero, func(p *Proof) []byte { return p.A1[:] }},
		{"B", 64, offCurve, func(p *Proof) []byte { return p.B[:] }},
		{"r1", 96, testScalarOrder, func(p *Proof) []byte { return p.R1[:] }},
		{"s1", 128, testScalarOrder, func(p *Proof) []byte { return p.S1[:] }},
		{"d1", 160, testScalarOrder, func(p *Proof) []byte { return p.D1[:] }},
		{"L", left, negativeZero, func(p *Proof) []byte { return p.L[0][:] }},
		{"R", right, offCurve, func(p *Proof) []byte { return p.R[0][:] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			malformed := bytes.Clone(wire)
			copy(malformed[tc.offset:], tc.bad[:])
			decoded := cloneProof(proof)
			require.ErrorIs(t, decoded.UnmarshalBinary(malformed), ErrInvalidProof)
			require.Equal(t, proof, decoded, "a failed parse must leave the receiver intact")

			// Callers can construct a Proof directly, bypassing the parser.
			copy(tc.field(decoded), tc.bad[:])
			_, err := decoded.MarshalBinary()
			require.ErrorIs(t, err, ErrInvalidProof)
			require.False(t, decoded.Verify(commitments))
			ok, err := VerifyBatch([]BatchItem{{Proof: decoded, Commitments: commitments}})
			require.NoError(t, err)
			require.False(t, ok)
			checkRejected(t, decoded)
		})
	}

	// Keep L and R equally long and every point canonical to isolate the
	// lower and upper bounds on the number of folds.
	for _, rounds := range []int{minRounds - 1, maxRounds + 1} {
		malformed := *proof
		malformed.L = slices.Repeat(proof.L[:1], rounds)
		malformed.R = slices.Repeat(proof.R[:1], rounds)
		checkRejected(t, &malformed)
	}
}

func TestProofVectorLengths(t *testing.T) {
	proof, _, err := Prove([]uint64{1}, []Scalar{testBlind(1)}, newScalarSequenceReader())
	require.NoError(t, err)
	wire, err := proof.MarshalBinary()
	require.NoError(t, err)
	const left = 6 * 32
	right := left + 1 + len(proof.L)*32
	for _, tc := range []struct {
		offset int
		length []byte
	}{
		{left, []byte{minRounds - 1}},
		{left, []byte{maxRounds + 1}},
		{right, []byte{minRounds + 1}},
		{right, []byte{minRounds | 0x80, 0}},
		{right, bytes.Repeat([]byte{0xff}, 11)},
	} {
		malformed := append(bytes.Clone(wire[:tc.offset]), tc.length...)
		malformed = append(malformed, wire[tc.offset+1:]...)
		var decoded Proof
		require.ErrorIs(t, decoded.UnmarshalBinary(malformed), ErrInvalidProof, "offset %d, length %x", tc.offset, tc.length)
	}
	proof.R = proof.R[:len(proof.R)-1]
	_, err = proof.MarshalBinary()
	require.ErrorIs(t, err, ErrInvalidProof)
}

func TestStatementBinding(t *testing.T) {
	proof, c, err := Prove([]uint64{3, 5, 7}, []Scalar{testBlind(1), testBlind(2), testBlind(3)}, newScalarSequenceReader())
	require.NoError(t, err)
	require.True(t, proof.Verify(c))
	var missing *Proof
	require.ErrorIs(t, missing.validateEncoding(), ErrInvalidProof)
	require.ErrorIs(t, missing.UnmarshalBinary(nil), ErrInvalidProof)
	// An explicit fourth identity and implicit zero padding have the same
	// range equation terms and round count, but different transcripts.
	for name, item := range map[string]BatchItem{
		"nil proof":     {Proof: missing, Commitments: c},
		"empty":         {Proof: proof},
		"too many":      {Proof: proof, Commitments: make([]Commitment, MaxCommitments+1)},
		"off curve":     {Proof: proof, Commitments: []Commitment{c[0], c[1], {2}}},
		"reordered":     {Proof: proof, Commitments: []Commitment{c[1], c[0], c[2]}},
		"explicit zero": {Proof: proof, Commitments: []Commitment{c[0], c[1], c[2], {1}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, item.Proof.Verify(item.Commitments))
			ok, err := VerifyBatch([]BatchItem{{Proof: proof, Commitments: c}, item})
			require.NoError(t, err)
			require.False(t, ok)
		})
	}
}

func TestRangeReductionChecksWitness(t *testing.T) {
	// A commitment to one with zero blinding is H. The range reduction
	// must bind both the bit decomposition and the blinding to this point.
	points := []*edwards25519.Point{loadGenerators().value}
	_, err := computeRange(points, startTranscript(points), EncodedPoint{2})
	require.ErrorIs(t, err, ErrInvalidPoint)

	prove := func(statement []*edwards25519.Point, value, blind uint64) error {
		aL := decompose(value)
		aR := aL.clone().subtractScalar(scalarOne)
		_, err := proveAttempt(statement, scalarVector{*scalarFromUint64(blind)}, aL, aR, newScalarSequenceReader())
		return err
	}
	require.NoError(t, prove(points, 1, 0))
	require.ErrorIs(t, prove(points, 0, 0), errWitnessRelationship)
	require.ErrorIs(t, prove(points, 1, 1), errWitnessRelationship)
	require.ErrorIs(t, prove(nil, 1, 0), ErrEmptyStatement)
}

func TestInnerProductDimensions(t *testing.T) {
	// Folding requires equal, nonempty vectors of power-of-two length.
	for _, sizes := range [][2]int{{0, 0}, {2, 1}, {3, 3}} {
		a := scalarPowers(scalarOne, sizes[0])
		b := scalarPowers(scalarOne, sizes[1])
		_, err := proveWeightedInnerProduct(edwards25519.NewIdentityPoint(), scalarOne, a, b,
			scalarZero, edwards25519.NewScalar(), newScalarSequenceReader())
		require.ErrorIs(t, err, ErrInvalidProof, "sizes %v", sizes)
	}
}

func TestVectorLengthMismatch(t *testing.T) {
	// Longer right operands would silently lose their last term if the
	// arithmetic helpers iterated over the left operand without checking.
	one := scalarVector{*scalarOne}
	two := scalarVector{*scalarOne, *scalarOne}
	require.Panics(t, func() { one.addVector(two) })
	require.Panics(t, func() { one.addVectorTimes(two, scalarOne) })
	require.Panics(t, func() { weightedInnerProduct(one, two, one) })
	require.Panics(t, func() { weightedInnerProduct(one, one, two) })

	scalars := []*edwards25519.Scalar{scalarOne}
	points := []*edwards25519.Point{edwards25519.NewGeneratorPoint(), loadGenerators().value}
	for _, constantTime := range []bool{true, false} {
		require.PanicsWithValue(t, "bulletproofs+: multiscalar length mismatch", func() {
			multiScalar(constantTime, scalars, points)
		})
	}
}

func TestChallengeProducts(t *testing.T) {
	// Compute each product directly from the index bits as in section 6.1
	// of the Bulletproofs+ paper. The first fold uses the highest bit.
	primes := [...]uint64{2, 3, 5, 7, 11, 13, 17, 19, 23, 29}
	x, inv := make(scalarVector, maxRounds), make(scalarVector, maxRounds)
	for j := range x {
		x[j].Set(scalarFromUint64(primes[j]))
		inv[j].Invert(&x[j])
	}
	require.Nil(t, challengeProducts(x, inv[:maxRounds-1]))
	for rounds := 0; rounds <= maxRounds; rounds++ {
		products := challengeProducts(x[:rounds], inv[:rounds])
		require.Len(t, products, 1<<rounds)
		for i := range products {
			want := new(edwards25519.Scalar).Set(scalarOne)
			for j := range rounds {
				if i&(1<<(rounds-1-j)) != 0 {
					want.Multiply(want, &x[j])
				} else {
					want.Multiply(want, &inv[j])
				}
			}
			require.Equal(t, 1, want.Equal(&products[i]), "rounds %d, index %d", rounds, i)
		}
	}
}

func TestRandomnessFailures(t *testing.T) {
	// A single-value proof draws alpha, one pair per fold, then r, s, delta
	// and eta. Interrupt every draw, including the last byte of the last one.
	const draws = 1 + 2*minRounds + 4
	for i := range draws {
		short := io.LimitReader(newScalarSequenceReader(), int64((i+1)*32-1))
		p, c, err := Prove([]uint64{1}, []Scalar{testBlind(1)}, short)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF, "draw %d", i)
		require.Nil(t, p)
		require.Nil(t, c)
	}
	blind, err := RandomScalar(bytes.NewReader(testScalarOrder[:]))
	require.ErrorIs(t, err, io.EOF)
	require.Zero(t, blind)

	blind, err = RandomScalar(nil)
	require.NoError(t, err)
	require.NotZero(t, blind)
	proof, c, err := Prove([]uint64{math.MaxUint64}, []Scalar{blind}, nil)
	require.NoError(t, err)
	require.True(t, proof.Verify(c))
	item := BatchItem{Proof: proof, Commitments: c}
	ok, err := verifyBatch([]BatchItem{item}, nil)
	require.Error(t, err)
	require.False(t, ok)
	ok, err = verifyBatch([]BatchItem{item, item}, io.LimitReader(newScalarSequenceReader(), 32))
	require.ErrorIs(t, err, io.EOF, "each proof needs a fresh weight")
	require.False(t, ok)
}

func TestIndependentBatchWeights(t *testing.T) {
	proof, c, err := Prove([]uint64{12}, []Scalar{testBlind(3)}, newScalarSequenceReader())
	require.NoError(t, err)
	// Opposite errors in d1 cancel if the verifier reuses one weight.
	d, err := decodeScalar(proof.D1)
	require.NoError(t, err)
	plus, minus := *proof, *proof
	plus.D1 = encodeScalar(new(edwards25519.Scalar).Add(d, scalarOne))
	minus.D1 = encodeScalar(new(edwards25519.Scalar).Subtract(d, scalarOne))
	require.False(t, plus.Verify(c))
	require.False(t, minus.Verify(c))
	items := []BatchItem{{Proof: &plus, Commitments: c}, {Proof: &minus, Commitments: c}}
	ok, err := verifyBatch(items, newScalarSequenceReader())
	require.NoError(t, err)
	require.False(t, ok)
}
