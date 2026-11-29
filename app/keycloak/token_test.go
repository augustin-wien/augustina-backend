package keycloak

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeKeycloak issues numbered service account tokens and answers admin API
// requests with 401 for the tokens in rejected. The next unavailable admin API
// requests get a 503, the next dropped ones have their connection closed.
type fakeKeycloak struct {
	logins        atomic.Int32
	failLogins    atomic.Bool
	droppedLogins atomic.Int32
	loginRequests atomic.Int32
	rejected      []string
	unavailable   atomic.Int32
	dropped       atomic.Int32
	adminRequests atomic.Int32
}

func newFakeKeycloak(t *testing.T, rejected ...string) (*Keycloak, *fakeKeycloak) {
	fake := &fakeKeycloak{rejected: rejected}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
			fake.loginRequests.Add(1)
			if fake.droppedLogins.Add(-1) >= 0 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				_ = conn.Close()
				return
			}
			if fake.failLogins.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
				return
			}
			n := fake.logins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("token-%d", n), "expires_in": 300})
		case strings.Contains(r.URL.Path, "/admin/realms/"):
			fake.adminRequests.Add(1)
			if fake.dropped.Add(-1) >= 0 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				_ = conn.Close()
				return
			}
			if fake.unavailable.Add(-1) >= 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if slices.Contains(fake.rejected, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"HTTP 401 Unauthorized"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"user-1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	k := &Keycloak{
		hostname:     srv.URL,
		ClientID:     "backend",
		ClientSecret: "secret",
		Realm:        "augustin",
		Context:      context.Background(),
	}
	k.Client = k.newGoCloakClient()
	k.checkAdminToken()
	require.Equal(t, "token-1", k.clientToken.AccessToken)
	return k, fake
}

func TestRejectedAdminTokenIsRenewed(t *testing.T) {
	k, fake := newFakeKeycloak(t, "token-1")

	user, err := k.GetUserByID("user-1")
	require.NoError(t, err)
	require.Equal(t, "user-1", *user.ID)
	require.EqualValues(t, 2, fake.logins.Load())
	require.Equal(t, "token-2", k.clientToken.AccessToken)
}

func TestRejectedAdminTokenIsRetriedOnlyOnce(t *testing.T) {
	k, fake := newFakeKeycloak(t, "token-1", "token-2")

	_, err := k.GetUserByID("user-1")
	require.ErrorContains(t, err, "401")
	require.EqualValues(t, 2, fake.logins.Load())
}

func TestAdminTokenIsRenewedBeforeExpiry(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	require.WithinDuration(t, time.Now().Add(300*time.Second-tokenRenewMargin), k.clientTokenRenewAt, time.Second)

	k.checkAdminToken()
	require.EqualValues(t, 1, fake.logins.Load())

	k.clientTokenRenewAt = time.Now().Add(-time.Second)
	k.checkAdminToken()
	require.EqualValues(t, 2, fake.logins.Load())
	require.Equal(t, "token-2", k.clientToken.AccessToken)
}

func TestFailedLoginKeepsAdminToken(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	fake.failLogins.Store(true)

	k.clientTokenRenewAt = time.Now().Add(-time.Second)
	k.checkAdminToken()
	require.NotNil(t, k.clientToken)
	require.Equal(t, "token-1", k.clientToken.AccessToken)
}

func TestFailedLoginIsUnreachableOnlyWithoutResponse(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	fake.failLogins.Store(true)
	_, err := k.LoginClient()
	require.Error(t, err)
	require.False(t, isUnreachable(err))

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	k.hostname = srv.URL
	k.Client = k.newGoCloakClient()
	k.Client.RestyClient().SetRetryCount(0)
	_, err = k.LoginClient()
	require.Error(t, err)
	require.True(t, isUnreachable(err))
}

func TestUnavailableKeycloakIsRetried(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	fake.dropped.Store(1)
	fake.unavailable.Store(2)

	user, err := k.GetUserByID("user-1")
	require.NoError(t, err)
	require.Equal(t, "user-1", *user.ID)
	require.EqualValues(t, 4, fake.adminRequests.Load())
	require.EqualValues(t, 1, fake.logins.Load())
}

func TestUnavailableKeycloakIsRetriedOnlyThreeTimes(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	fake.unavailable.Store(10)

	_, err := k.GetUserByID("user-1")
	require.ErrorContains(t, err, "503")
	require.EqualValues(t, 4, fake.adminRequests.Load())
}

func TestUnreachableLoginIsRetried(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	k.Client.RestyClient().SetRetryCount(0)
	loginRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { loginRetryWaits = []time.Duration{2 * time.Second, 5 * time.Second} })

	fake.droppedLogins.Store(2)
	k.clientTokenRenewAt = time.Now().Add(-time.Second)
	k.checkAdminToken()
	require.Equal(t, "token-2", k.clientToken.AccessToken)
	require.EqualValues(t, 4, fake.loginRequests.Load())

	fake.droppedLogins.Store(10)
	k.clientTokenRenewAt = time.Now().Add(-time.Second)
	require.True(t, isUnreachable(k.renewClientToken()))
	require.Equal(t, "token-2", k.clientToken.AccessToken)
	require.EqualValues(t, 7, fake.loginRequests.Load())
}

func TestRejectedLoginIsNotRetried(t *testing.T) {
	k, fake := newFakeKeycloak(t)
	fake.failLogins.Store(true)

	require.Error(t, k.renewClientToken())
	require.EqualValues(t, 2, fake.loginRequests.Load())
}
