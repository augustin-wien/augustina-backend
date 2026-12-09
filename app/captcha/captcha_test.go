package captcha

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"
	"github.com/stretchr/testify/require"
)

func solve(t *testing.T, c altcha.Challenge) string {
	t.Helper()
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: c, DeriveKey: deriveKey})
	require.NoError(t, err)
	require.NotNil(t, solution)
	return encode(t, altcha.Payload{Challenge: c, Solution: *solution})
}

func encode(t *testing.T, p altcha.Payload) string {
	t.Helper()
	b, err := json.Marshal(p)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(b)
}

func TestSolveHelperMatchesVerify(t *testing.T) {
	payload, err := Solve()
	require.NoError(t, err)
	require.NoError(t, Verify(payload))
}

func TestVerify(t *testing.T) {
	c, err := NewChallenge()
	require.NoError(t, err)
	require.Equal(t, algorithm, c.Parameters.Algorithm)
	require.Greater(t, c.Parameters.ExpiresAt, time.Now().Unix())

	payload := solve(t, c)
	require.NoError(t, Verify(payload))
	require.ErrorIs(t, Verify(payload), ErrReused, "a solution only counts once")
}

func TestVerifyRejectsInvalidPayloads(t *testing.T) {
	c, err := NewChallenge()
	require.NoError(t, err)
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: c, DeriveKey: deriveKey})
	require.NoError(t, err)

	wrong := *solution
	wrong.Counter++
	wrong.DerivedKey = "00"

	tampered := c
	tampered.Signature = "deadbeef"

	cases := map[string]string{
		"empty":           "",
		"too long":        string(make([]byte, 5000)),
		"not base64":      "%%%",
		"not json":        base64.StdEncoding.EncodeToString([]byte("nope")),
		"wrong solution":  encode(t, altcha.Payload{Challenge: c, Solution: wrong}),
		"wrong signature": encode(t, altcha.Payload{Challenge: tampered, Solution: *solution}),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, Verify(payload), ErrInvalid)
		})
	}
}

func TestVerifyRejectsExpiredChallenge(t *testing.T) {
	counter := 10
	expired := time.Now().Add(-time.Minute)
	c, err := altcha.CreateChallenge(altcha.CreateChallengeOptions{
		Algorithm:              algorithm,
		DeriveKey:              deriveKey,
		HMACSignatureSecret:    secret,
		HMACKeySignatureSecret: secret,
		Cost:                   cost,
		KeyLength:              32,
		Counter:                &counter,
		ExpiresAt:              &expired,
	})
	require.NoError(t, err)
	require.ErrorIs(t, Verify(solve(t, c)), ErrInvalid)
}

func TestMarkUsedForgetsExpiredSolutions(t *testing.T) {
	require.NoError(t, markUsed("old", time.Now().Add(-time.Second)))
	require.NoError(t, markUsed("other", time.Now().Add(time.Minute)))
	used.Lock()
	_, stillThere := used.m["old"]
	used.Unlock()
	require.False(t, stillThere)
	require.ErrorIs(t, markUsed("other", time.Now().Add(time.Minute)), ErrReused)
}
