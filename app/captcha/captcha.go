// Package captcha issues and verifies ALTCHA proof-of-work challenges. They need no
// third-party service and set no cookies: the browser solves a small computation that
// is cheap once but expensive in bulk.
package captcha

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	mathrand "math/rand/v2"
	"sync"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

// challengeTTL bounds how long a challenge is accepted; it has to cover solving it and
// filling in the form
const challengeTTL = 15 * time.Minute

// The work is cost key derivations per tried counter; the answer lies between minCounter and
// minCounter+counterRange. That takes about half a second in a browser.
const (
	algorithm    = "PBKDF2/SHA-256"
	cost         = 1000
	minCounter   = 500
	counterRange = 2000
)

var (
	// ErrInvalid is returned for a missing, malformed, wrong or expired solution
	ErrInvalid = errors.New("captcha invalid")
	// ErrReused is returned for a solution that was already used once
	ErrReused = errors.New("captcha already used")
)

// The secret is made at start-up; challenges issued before a restart then no longer
// verify, which only means solving one again.
var secret = func() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}()

var deriveKey = altcha.DeriveKeyPBKDF2()

// used holds the signatures of verified solutions until they expire, so one solution
// cannot be sent many times
var used = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

// NewChallenge returns a challenge for the ALTCHA widget
func NewChallenge() (altcha.Challenge, error) {
	counter := minCounter + mathrand.IntN(counterRange)
	expiresAt := time.Now().Add(challengeTTL)
	return altcha.CreateChallenge(altcha.CreateChallengeOptions{
		Algorithm:              algorithm,
		DeriveKey:              deriveKey,
		HMACSignatureSecret:    secret,
		HMACKeySignatureSecret: secret,
		Cost:                   cost,
		KeyLength:              32,
		Counter:                &counter,
		ExpiresAt:              &expiresAt,
	})
}

// Verify checks the base64 encoded payload the widget puts into the form and marks it used
func Verify(payload string) error {
	if payload == "" || len(payload) > 4096 {
		return ErrInvalid
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ErrInvalid
	}
	var p altcha.Payload
	if err := json.Unmarshal(decoded, &p); err != nil {
		return ErrInvalid
	}
	result, err := altcha.VerifySolution(altcha.VerifySolutionOptions{
		Challenge:           p.Challenge,
		Solution:            p.Solution,
		DeriveKey:           deriveKey,
		HMACSignatureSecret: secret,
	})
	if err != nil || !result.Verified || result.Expired {
		return ErrInvalid
	}
	return markUsed(p.Challenge.Signature, time.Unix(p.Challenge.Parameters.ExpiresAt, 0))
}

func markUsed(signature string, expiresAt time.Time) error {
	used.Lock()
	defer used.Unlock()
	now := time.Now()
	for s, exp := range used.m {
		if now.After(exp) {
			delete(used.m, s)
		}
	}
	if _, ok := used.m[signature]; ok {
		return ErrReused
	}
	used.m[signature] = expiresAt
	return nil
}

// Solve issues a challenge and solves it, returning the payload a browser would send. It
// is meant for tests; solving takes as long as it does in the browser.
func Solve() (string, error) {
	c, err := NewChallenge()
	if err != nil {
		return "", err
	}
	solution, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: c, DeriveKey: deriveKey})
	if err != nil {
		return "", err
	}
	if solution == nil {
		return "", ErrInvalid
	}
	b, err := json.Marshal(altcha.Payload{Challenge: c, Solution: *solution})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}
