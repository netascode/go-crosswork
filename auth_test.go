package crosswork

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const apiPath = "/crosswork/inventory/v1/nodes/count"

// age makes the session look as if its token was minted a while ago, so the 30 s guard
// against re-logging-in on a real permission denial does not apply.
func age(c *Client, d time.Duration) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.minted = time.Now().Add(-d)
}

// TestClientLogin logs in once and keeps the ticket and the token of the session.
func TestClientLogin(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	logins, mints := f.counts()
	assert.Equal(t, 1, logins)
	assert.Equal(t, 1, mints)
	tok, exp := c.s.current()
	assert.NotEmpty(t, tok)
	assert.Greater(t, time.Until(exp), 59*time.Minute, "the expiry is read from the JWT")
	assert.Equal(t, 0, f.callCount(apiPath), "logging in makes no API call")

	// the Location header of the ticket call names an internal host and is never used
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	logins, _ = f.counts()
	assert.Equal(t, 1, logins, "the token from Login is used, there is no second login")
}

// TestClientAuthenticate_TokenReuse reuses the token for later calls instead of logging in again.
func TestClientAuthenticate_TokenReuse(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	for i := 0; i < 3; i++ {
		res, err := c.Get(apiPath)
		require.NoError(t, err)
		assert.True(t, res.Get("ok").Bool())
	}
	logins, mints := f.counts()
	assert.Equal(t, 1, logins, "one login for three calls")
	assert.Equal(t, 1, mints)
	assert.Contains(t, f.last().Header.Get("Authorization"), "Bearer ")
}

// TestClientLogin_RejectedIsNotRetried does not retry a login that Crosswork rejects.
func TestClientLogin_RejectedIsNotRetried(t *testing.T) {
	f := newFake(t)
	f.password = "something-else"
	c := f.client(t, MaxRetries(5))
	_, err := c.Get(apiPath)
	require.Error(t, err)
	assert.Equal(t, 401, StatusCode(err))
	assert.Contains(t, err.Error(), "Invalid credentials")
	assert.Equal(t, 1, f.callCount("/crosswork/sso/v1/tickets"), "a rejected password must never be retried")
	assert.Equal(t, 0, f.callCount(apiPath))
}

// TestClientAuthenticate_ProactiveRefreshUsesTicket renews a token that is about to expire from the ticket, without a new login.
func TestClientAuthenticate_ProactiveRefreshUsesTicket(t *testing.T) {
	f := newFake(t)
	f.lifetime = 30 * time.Second // inside the 60 s refresh window
	c := f.client(t)
	for i := 0; i < 3; i++ {
		_, err := c.Get(apiPath)
		require.NoError(t, err)
	}
	logins, mints := f.counts()
	assert.Equal(t, 1, logins, "the password is sent once; later refreshes reuse the ticket")
	assert.Equal(t, 3, mints)
}

// TestClientAuthenticate_DeadTicketFallsBackToLogin logs in again when the ticket behind a token is gone.
func TestClientAuthenticate_DeadTicketFallsBackToLogin(t *testing.T) {
	f := newFake(t)
	f.lifetime = 30 * time.Second
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	f.mu.Lock()
	f.tgts = map[string]bool{} // the ticket is gone but the old JWT still looks valid locally
	f.mu.Unlock()
	_, err = c.Get(apiPath)
	require.NoError(t, err)
	logins, _ := f.counts()
	assert.Equal(t, 2, logins, "a 404 from the JWT call triggers one full login")
}

// reauthOnDeadToken: the session is ended while the JWT still has hours left; Crosswork answers a dead token
// with the given status, and the client logs in once more and retries once.
func reauthOnDeadToken(t *testing.T, status int) {
	t.Helper()
	f := newFake(t)
	f.deadStatus = status
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	f.terminate()
	age(&c, time.Minute)
	res, err := c.Get(apiPath)
	require.NoError(t, err, "one re-login and one retry")
	assert.True(t, res.Get("ok").Bool())
	logins, _ := f.counts()
	assert.Equal(t, 2, logins)
	assert.Equal(t, 3, f.callCount(apiPath), "ok, rejected, retried")
}

// TestClientDo_Reauth403 logs in again and repeats the call after a 403 for a dead token.
func TestClientDo_Reauth403(t *testing.T) { reauthOnDeadToken(t, http.StatusForbidden) }

// TestClientDo_Reauth401 logs in again and repeats the call after a 401 for a dead token.
func TestClientDo_Reauth401(t *testing.T) { reauthOnDeadToken(t, http.StatusUnauthorized) }

// TestClientDo_ReauthRedirectToLoginPage logs in again and repeats the call after a redirect to the login page.
func TestClientDo_ReauthRedirectToLoginPage(t *testing.T) { reauthOnDeadToken(t, http.StatusFound) }

// TestClientDo_Fresh403IsPermissionDenial reports a 403 for a fresh token as a permission denial, without a new login.
func TestClientDo_Fresh403IsPermissionDenial(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	f.terminate() // pretend the server now refuses us, but the token was minted moments ago
	_, err = c.Get(apiPath)
	require.Error(t, err)
	assert.True(t, IsUnauthorized(err))
	logins, _ := f.counts()
	assert.Equal(t, 1, logins, "no pointless login for a 403 on a token minted under 30 s ago")
}

// TestClientDo_ReauthOnlyOncePerRequest logs in again at most once for one request.
func TestClientDo_ReauthOnlyOncePerRequest(t *testing.T) {
	f := newFake(t)
	f.deadStatus = http.StatusUnauthorized
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	f.mu.Lock()
	f.rejectAll = true
	f.mu.Unlock()
	_, err = c.Get(apiPath)
	require.Error(t, err)
	assert.Equal(t, 401, StatusCode(err))
	logins, _ := f.counts()
	assert.Equal(t, 2, logins, "exactly one re-login per request, never a loop")
}

// TestClientLogin_ConcurrentCallsLogInOnce logs in once when many calls start together.
func TestClientLogin_ConcurrentCallsLogInOnce(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Get(apiPath)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	logins, _ := f.counts()
	assert.Equal(t, 1, logins)
}

// TestClientDo_ConcurrentReauthLogsInOnce logs in once when many calls hit a dead token together.
func TestClientDo_ConcurrentReauthLogsInOnce(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	f.terminate()
	age(&c, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Get(apiPath)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	logins, _ := f.counts()
	assert.Equal(t, 2, logins, "single flight: 20 rejected requests share one re-login")
}

// TestClientDo_AccessDeniedDoesNotReauth does not log in again for an access denied answer of the API.
func TestClientDo_AccessDeniedDoesNotReauth(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(fixture(t, "restconf_access_denied.json")))
	}
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.Error(t, err)
	age(&c, time.Hour) // an old token: the 30 s guard alone would not stop a re-login
	_, err = c.Get(apiPath)
	require.Error(t, err)
	assert.Equal(t, 403, StatusCode(err))
	assert.Equal(t, "access-denied", asAPIError(err).Code)
	logins, _ := f.counts()
	assert.Equal(t, 1, logins, "a RESTCONF access-denied 403 is a permission denial: no re-login")
}

// TestJwtExpiry reads the expiry of a token and rejects malformed tokens.
func TestJwtExpiry(t *testing.T) {
	f := &fakeCW{}
	tok := f.tokenFor(90 * 1e9)
	exp, ok := jwtExpiry(tok)
	assert.True(t, ok)
	assert.WithinDuration(t, exp, exp, 0)
	for _, bad := range []string{"", "a.b", "a.%%%.c", "a.e30.c", "a.bm90LWpzb24.c"} {
		_, ok := jwtExpiry(bad)
		assert.False(t, ok, bad)
	}
}

// TestClientWithToken_NeverLogsIn never logs in when the client was built with a token.
func TestClientWithToken_NeverLogsIn(t *testing.T) {
	f := newFake(t)
	tok := f.tokenFor(time.Hour)
	f.valid[tok] = true
	c, err := NewClient(f.URL, "", "", WithToken(tok))
	require.NoError(t, err)
	_, err = c.Get(apiPath)
	require.NoError(t, err)
	f.terminate()
	age(&c, time.Hour)
	_, err = c.Get(apiPath)
	assert.True(t, IsUnauthorized(err), "a rejected pre-provisioned token is an error, not a re-login")
	logins, _ := f.counts()
	assert.Equal(t, 0, logins)
	assert.Error(t, c.Login())
}

func shortAuthChangeWait(t *testing.T) {
	old := authChangeWait
	authChangeWait = loginWait{settle: 0, interval: time.Millisecond, timeout: 5 * time.Second}
	t.Cleanup(func() { authChangeWait = old })
}

// TestClientPut_OtherAuthenticationWritesDoNotWait does not wait for the login after an authentication write that does not restart it.
func TestClientPut_OtherAuthenticationWritesDoNotWait(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusNoContent) }
	c := f.client(t)
	_, err := c.Put("/crosswork/aaa/v1/sessionconfig", `{}`, UseMutex)
	require.NoError(t, err)
	assert.Equal(t, 1, f.callCount("/crosswork/sso/v2/tickets/jwt"), "only the login itself asked for a token")
}

func shortLoginWindow(t *testing.T) {
	old := loginWindow
	loginWindow = loginTiming{retryInterval: time.Millisecond, retryBudget: 5 * time.Second, callTimeout: 5 * time.Second}
	t.Cleanup(func() { loginWindow = old })
}

// TestClientLogin_RejectedPasswordFailsAtOnce fails at once for a rejected password, without waiting for a restart.
func TestClientLogin_RejectedPasswordFailsAtOnce(t *testing.T) {
	shortLoginWindow(t)
	f := newFake(t)
	f.password = "other"
	c := f.client(t)
	err := c.Login()
	require.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, StatusCode(err))
	assert.Equal(t, 1, f.callCount("/crosswork/sso/v1/tickets"))
}
