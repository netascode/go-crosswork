package crosswork

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClientWaitForLogin_RecoversAfterFailures returns when logins work again after some failures.
func TestClientWaitForLogin_RecoversAfterFailures(t *testing.T) {
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 && n <= 4 } // call 1 is the login itself
	c := f.client(t)
	require.NoError(t, c.Login())
	require.NoError(t, c.WaitForLogin(0, time.Millisecond, 5*time.Second))
	assert.Equal(t, 6, f.callCount("/crosswork/sso/v2/tickets/jwt"), "three failures, then two successes in a row")
	logins, _ := f.counts()
	assert.Equal(t, 1, logins, "the ticket of the session is reused, no new session is opened")
}

// TestClientWaitForLogin_OneSuccessIsNotEnough needs more than one good login before it returns.
func TestClientWaitForLogin_OneSuccessIsNotEnough(t *testing.T) {
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n == 3 } // login, ok, fail, ok, ok
	c := f.client(t)
	require.NoError(t, c.Login())
	require.NoError(t, c.WaitForLogin(0, time.Millisecond, 5*time.Second))
	assert.Equal(t, 5, f.callCount("/crosswork/sso/v2/tickets/jwt"))
}

// TestClientWaitForLogin_NeverRecovers gives up with an error when logins never work again.
func TestClientWaitForLogin_NeverRecovers(t *testing.T) {
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 }
	c := f.client(t)
	require.NoError(t, c.Login())
	err := c.WaitForLogin(0, time.Millisecond, 100*time.Millisecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "had not accepted a new login")
	assert.Equal(t, http.StatusInternalServerError, StatusCode(err), "the last status of Crosswork is kept")
}

// TestClientWaitForLogin_SettlesBeforeTheFirstCall waits for the settle time before the first call.
func TestClientWaitForLogin_SettlesBeforeTheFirstCall(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	start := time.Now()
	require.NoError(t, c.WaitForLogin(150*time.Millisecond, time.Millisecond, 5*time.Second))
	assert.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond)
}

// TestClientWaitForLogin_DeadTicketLogsInAgain logs in again when the ticket is dead.
func TestClientWaitForLogin_DeadTicketLogsInAgain(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	f.terminate()
	require.NoError(t, c.WaitForLogin(0, time.Millisecond, 5*time.Second))
	logins, _ := f.counts()
	assert.Equal(t, 2, logins)
}

// TestClientWaitForLogin_ContextCancelled stops when the context is cancelled.
func TestClientWaitForLogin_ContextCancelled(t *testing.T) {
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 }
	c := f.client(t)
	require.NoError(t, c.Login())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	cc := c.WithContext(ctx)
	err := cc.WaitForLogin(0, time.Millisecond, 10*time.Second)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestClientWaitForLogin_WithTokenDoesNothing does nothing for a client built with a token.
func TestClientWaitForLogin_WithTokenDoesNothing(t *testing.T) {
	f := newFake(t)
	c := f.client(t, WithToken(f.tokenFor(time.Hour)))
	require.NoError(t, c.WaitForLogin(time.Hour, time.Hour, time.Hour))
	assert.Equal(t, 0, f.callCount("/crosswork/sso/v2/tickets/jwt"))
}

// TestClientPut_AuthenticationChangeWaitsForLogin waits until logins work again after a write that restarts the login service.
func TestClientPut_AuthenticationChangeWaitsForLogin(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusNoContent) }
	// call 1 is the login; the window opens after the write (call 2 is the first probe) and closes after three failures
	f.jwtFail = func(n int) bool { return n >= 2 && n <= 4 }
	c := f.client(t)
	_, err := c.Put("/crosswork/authconfig/v1/remote/tacacs", `{"tacacs_servers":[]}`, UseMutex)
	require.NoError(t, err)
	assert.Equal(t, 6, f.callCount("/crosswork/sso/v2/tickets/jwt"), "three failures, then two successes")
}

// TestClientPut_AuthenticationChangeThatNeverRecoversFails fails when logins do not work again after such a write.
func TestClientPut_AuthenticationChangeThatNeverRecoversFails(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.timeout = 100 * time.Millisecond
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusNoContent) }
	f.jwtFail = func(n int) bool { return n >= 2 }
	c := f.client(t)
	_, err := c.Put("/crosswork/authconfig/v1/sso/idp/services", `{"registeredServiceProvider":[]}`, UseMutex)
	var werr *WaitError
	require.ErrorAs(t, err, &werr)
	assert.Contains(t, err.Error(), "had not accepted a new login")
}

// TestClientPut_AuthenticationChangeKeepsAnExplicitAfterWrite keeps the AfterWrite function that the caller gave.
func TestClientPut_AuthenticationChangeKeepsAnExplicitAfterWrite(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(http.StatusNoContent) }
	called := false
	c := f.client(t)
	_, err := c.Put("/crosswork/authconfig/v1/remote/tacacs", `{}`, AfterWrite(func(_ context.Context, _ Res) error { called = true; return nil }))
	require.NoError(t, err)
	assert.True(t, called)
	assert.Equal(t, 1, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the caller's function replaces the default wait")
}

// TestIsAuthRestart recognises the answers of a restarting login service.
func TestIsAuthRestart(t *testing.T) {
	restart := `{"error":"There was a problem proxying the request"}`
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"the restart":              {500, restart, true},
		"another 500":              {500, `{"error":"boom"}`, false},
		"the message with a 502":   {502, restart, false},
		"a rejected password":      {401, `{"authentication_exceptions":["Invalid credentials"]}`, false},
		"no answer at all":         {0, "", false},
		"a 500 with an empty body": {500, "", false},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, isAuthRestart(tc.status, tc.body)) })
	}
}

// TestIsHeld recognises a request that got no answer in time, and no other error.
func TestIsHeld(t *testing.T) {
	assert.False(t, isHeld(nil))
	assert.False(t, isHeld(http.ErrServerClosed), "an error that is not a timeout")
	assert.True(t, isHeld(&url.Error{Op: "Post", URL: "https://x", Err: context.DeadlineExceeded}), "no answer in time")
	assert.False(t, isHeld(&net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}), "no connection was made")
}

// TestClientLogin_WaitsOutTheRestart waits and tries again while the login service restarts.
func TestClientLogin_WaitsOutTheRestart(t *testing.T) {
	shortLoginWindow(t)
	f := newFake(t)
	f.ticketFail = func(n int) bool { return n <= 2 }
	f.jwtFail = func(n int) bool { return n <= 2 }
	c := f.client(t)
	require.NoError(t, c.Login())
	assert.Equal(t, 3, f.callCount("/crosswork/sso/v1/tickets"), "two refused, then one that works")
	assert.Equal(t, 3, f.callCount("/crosswork/sso/v2/tickets/jwt"))
	assert.Equal(t, 1, f.sessions())
}

// TestClientLogin_OtherServerErrorsFailAtOnce fails at once for server errors that are not a restart.
func TestClientLogin_OtherServerErrorsFailAtOnce(t *testing.T) {
	shortLoginWindow(t)
	for name, tc := range map[string]struct {
		mod               func(f *fakeCW)
		tickets, jwtCalls int
	}{
		"ticket": {func(f *fakeCW) { f.ticketFail = func(int) bool { return true } }, 1, 0},
		"jwt":    {func(f *fakeCW) { f.jwtFail = func(int) bool { return true } }, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.plain500 = true // a 500 that is not the answer of the restart
			tc.mod(f)
			c := f.client(t)
			err := c.Login()
			require.Error(t, err)
			assert.Equal(t, http.StatusInternalServerError, StatusCode(err))
			assert.Equal(t, tc.tickets, f.callCount("/crosswork/sso/v1/tickets"), "one attempt")
			assert.Equal(t, tc.jwtCalls, f.callCount("/crosswork/sso/v2/tickets/jwt"), "one attempt")
		})
	}
}

// TestClientLogin_GivesUpWhenTheRestartDoesNotEnd gives up when the restart does not end.
func TestClientLogin_GivesUpWhenTheRestartDoesNotEnd(t *testing.T) {
	shortLoginWindow(t)
	loginWindow.retryBudget = 50 * time.Millisecond
	f := newFake(t)
	f.jwtFail = func(int) bool { return true }
	c := f.client(t)
	err := c.Login()
	require.Error(t, err)
	assert.Equal(t, http.StatusInternalServerError, StatusCode(err), "the answer of Crosswork is returned")
	assert.Greater(t, f.callCount("/crosswork/sso/v2/tickets/jwt"), 1, "it tried more than once")
}

// TestClientLogin_HeldRequestGetsTheLongTimeout gives a held login the long timeout.
func TestClientLogin_HeldRequestGetsTheLongTimeout(t *testing.T) {
	shortLoginWindow(t)
	f := newFake(t)
	f.jwtHold = func(n int) time.Duration {
		if n == 1 {
			return 400 * time.Millisecond
		}
		return 0
	}
	c := f.client(t)
	c.HttpClient.Timeout = 100 * time.Millisecond
	require.NoError(t, c.Login())
	assert.Equal(t, 2, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the held request timed out and was tried again")
}

// TestClientWaitForLogin_PollIsNotCutOffByTheClientTimeout does not cut off a poll at the timeout of the client.
func TestClientWaitForLogin_PollIsNotCutOffByTheClientTimeout(t *testing.T) {
	shortLoginWindow(t)
	f := newFake(t)
	f.jwtHold = func(n int) time.Duration {
		if n == 2 { // call 1 is the login
			return 300 * time.Millisecond
		}
		return 0
	}
	c := f.client(t)
	require.NoError(t, c.Login())
	c.HttpClient.Timeout = 100 * time.Millisecond
	require.NoError(t, c.WaitForLogin(0, time.Millisecond, 5*time.Second))
	assert.Equal(t, 3, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the login, the held poll (the first confirmation) and the second confirmation")
}

// TestAwaitAuthChange_BurstSharesOneWait shares one wait between writes that come in a burst.
func TestAwaitAuthChange_BurstSharesOneWait(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 && n <= 4 }
	c := f.client(t)
	require.NoError(t, c.Login())
	writes := make([]uint64, 4)
	for i := range writes {
		writes[i] = c.s.change.note()
	}
	errs := make([]error, len(writes))
	var wg sync.WaitGroup
	for i := range writes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.awaitAuthChange(writes[i])
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 6, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the login, three failures and two successes: one wait for four writes")
}

// TestAwaitAuthChange_LaterWriteGetsItsOwnWait gives a later write its own wait.
func TestAwaitAuthChange_LaterWriteGetsItsOwnWait(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	require.NoError(t, c.awaitAuthChange(c.s.change.note()))
	assert.Equal(t, 3, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the login and two successes")
	require.NoError(t, c.awaitAuthChange(c.s.change.note()))
	assert.Equal(t, 5, f.callCount("/crosswork/sso/v2/tickets/jwt"), "a write made after the wait is not covered by it")
}

// TestAwaitAuthChange_FailureIsSharedNotRepeated shares a failed wait instead of repeating it.
func TestAwaitAuthChange_FailureIsSharedNotRepeated(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.timeout = 200 * time.Millisecond
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 }
	c := f.client(t)
	require.NoError(t, c.Login())
	writes := []uint64{c.s.change.note(), c.s.change.note(), c.s.change.note()}
	errs := make([]error, len(writes))
	var wg sync.WaitGroup
	start := time.Now()
	for i := range writes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.awaitAuthChange(writes[i])
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.Error(t, err)
		assert.Contains(t, err.Error(), "had not accepted a new login")
	}
	assert.Less(t, time.Since(start), 500*time.Millisecond, "the three writers share one failed wait, not three")
}

// TestAwaitAuthChange_PauseCountsFromTheLatestWrite counts the pause from the latest write.
func TestAwaitAuthChange_PauseCountsFromTheLatestWrite(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = 200 * time.Millisecond
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	start := time.Now()
	n := c.s.change.note()
	time.Sleep(150 * time.Millisecond)
	require.NoError(t, c.awaitAuthChange(n))
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, 200*time.Millisecond, "the pause is over before the first poll")
	assert.Less(t, elapsed, 345*time.Millisecond, "the time since the write counts towards the pause")
}

// TestAwaitAuthChange_CancelledWaitIsNotRecorded does not record a wait that was cancelled.
func TestAwaitAuthChange_CancelledWaitIsNotRecorded(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 && n <= 1000 }
	c := f.client(t)
	require.NoError(t, c.Login())
	n := c.s.change.note()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	cc := c.WithContext(ctx)
	require.Error(t, cc.awaitAuthChange(n))
	done, _ := c.s.change.outcome(n)
	assert.False(t, done, "a wait that was cancelled says nothing about the restart")
}

// TestClientLogin_HeldRequestsStopAtTheBudget stops held requests when the time budget is used.
func TestClientLogin_HeldRequestsStopAtTheBudget(t *testing.T) {
	shortLoginWindow(t)
	loginWindow.retryBudget = 150 * time.Millisecond
	loginWindow.callTimeout = 60 * time.Millisecond
	f := newFake(t)
	f.jwtHold = func(int) time.Duration { return 300 * time.Millisecond }
	c := f.client(t)
	c.HttpClient.Timeout = 40 * time.Millisecond
	start := time.Now()
	err := c.Login()
	require.Error(t, err)
	assert.True(t, isHeld(err), "the request was held: %v", err)
	assert.Less(t, time.Since(start), time.Second, "no retries on top of the budget")
}

// TestAwaitAuthChange_WritesDuringThePauseShareThePoll lets writes during the pause share the poll.
func TestAwaitAuthChange_WritesDuringThePauseShareThePoll(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = 300 * time.Millisecond
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	var wg sync.WaitGroup
	errs := make([]error, 3)
	start := time.Now()
	for i := range errs {
		n := c.s.change.note()
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.awaitAuthChange(n)
		}()
		time.Sleep(100 * time.Millisecond) // the next write lands while the first waiter is still pausing
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 3, f.callCount("/crosswork/sso/v2/tickets/jwt"), "the login and one poll of two successes for the three writes")
	assert.GreaterOrEqual(t, time.Since(start), 500*time.Millisecond, "the pause ran from the latest write (at 200 ms)")
}

// TestAwaitAuthChange_WriteDuringThePollStartsTheWaitAgain starts the wait again when a write lands during the poll.
func TestAwaitAuthChange_WriteDuringThePollStartsTheWaitAgain(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.timeout = 150 * time.Millisecond
	f := newFake(t)
	var failing atomic.Bool
	failing.Store(true)
	f.jwtFail = func(n int) bool { return n >= 2 && failing.Load() }
	c := f.client(t)
	require.NoError(t, c.Login())
	first := c.s.change.note()
	done := make(chan error, 1)
	go func() { done <- c.awaitAuthChange(first) }()
	time.Sleep(50 * time.Millisecond)
	second := c.s.change.note() // lands while the poll of the first write runs
	select {
	case err := <-done:
		t.Fatalf("the wait ended with %v although a later write had started another restart", err)
	case <-time.After(200 * time.Millisecond): // the first poll ran out its limit at 150 ms; the wait started again
	}
	failing.Store(false)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the wait did not end after logins worked again")
	}
	require.NoError(t, c.awaitAuthChange(second))
}

// TestClientDo_AuthenticationChangeIgnoresTheWriteLock does not take the write lock for a write that restarts the login service.
func TestClientDo_AuthenticationChangeIgnoresTheWriteLock(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, _ int) { w.WriteHeader(http.StatusNoContent) }
	c := f.client(t)
	c.s.writeMu.Lock()
	defer c.s.writeMu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := c.Put(authChangePath, `{}`, UseMutex)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err, "the write takes its own lock, not the one that is held")
	case <-time.After(3 * time.Second):
		t.Fatal("a write that restarts the authentication service waited for the client's write lock")
	}
}

// TestClientDo_OtherWritesStillTakeTheWriteLock still takes the write lock for other writes.
func TestClientDo_OtherWritesStillTakeTheWriteLock(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request, _ int) { w.WriteHeader(http.StatusNoContent) }
	c := f.client(t)
	c.s.writeMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := c.Put("/crosswork/aaa/v1/sessionconfig", `{}`, UseMutex)
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("the write did not wait for the lock")
	case <-time.After(150 * time.Millisecond):
	}
	c.s.writeMu.Unlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the write did not go on after the lock was released")
	}
}

// TestClientDo_AuthenticationChangesAreWrittenOneAtATime writes the authentication changes one at a time.
func TestClientDo_AuthenticationChangesAreWrittenOneAtATime(t *testing.T) {
	shortAuthChangeWait(t)
	f := newFake(t)
	var inflight, peak int32
	f.api = func(w http.ResponseWriter, r *http.Request, _ int) {
		cur := atomic.AddInt32(&inflight, 1)
		for p := atomic.LoadInt32(&peak); cur > p && !atomic.CompareAndSwapInt32(&peak, p, cur); p = atomic.LoadInt32(&peak) {
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&inflight, -1)
		w.WriteHeader(http.StatusNoContent)
	}
	c := f.client(t)
	_, _ = c.Get(apiPath) // log in first
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Put(authChangePath, `{}`, UseMutex)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 1, atomic.LoadInt32(&peak), "the writes to the authentication servers and SSO never overlap")
}

// TestClientDo_RequestsAreHeldWhileTheAuthenticationServiceRestarts holds other requests while the login service restarts.
func TestClientDo_RequestsAreHeldWhileTheAuthenticationServiceRestarts(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = 400 * time.Millisecond
	f, c, write := holdFake(t)
	require.NoError(t, c.Login())
	waiting := write()
	require.Eventually(t, func() bool { return f.callCount(authChangePath) == 1 }, 3*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond) // the write is noted once the answer has arrived
	sends := map[string]func() error{
		"a write with the client's lock": func() error {
			_, err := c.Put("/crosswork/aaa/v1/passwordPolicyConfig", `{}`, UseMutex)
			return err
		},
		"a read": func() error { _, err := c.Get(apiPath); return err },
	}
	start := time.Now()
	var wg sync.WaitGroup
	for name, send := range sends { // together, so that both are sent while the restart is under way
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, send(), name)
			assert.GreaterOrEqual(t, time.Since(start), 250*time.Millisecond, name+" is held until the restart is over")
		}()
	}
	wg.Wait()
	require.NoError(t, <-waiting)
}

// TestClientDo_WritesOfTheChangeAreNotHeld does not hold the writes of the change itself.
func TestClientDo_WritesOfTheChangeAreNotHeld(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = 600 * time.Millisecond
	f, c, write := holdFake(t)
	require.NoError(t, c.Login())
	first := write()
	require.Eventually(t, func() bool { return f.callCount(authChangePath) == 1 }, 3*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	second := write() // a second write of the same burst
	require.Eventually(t, func() bool { return f.callCount(authChangePath) == 2 }, 300*time.Millisecond, 5*time.Millisecond, "a write of the change is sent at once")
	assert.Less(t, time.Since(start), 300*time.Millisecond)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
}

// TestClientDo_NothingIsHeldWithoutARestart holds nothing when no restart is running.
func TestClientDo_NothingIsHeldWithoutARestart(t *testing.T) {
	f, c, _ := holdFake(t)
	require.NoError(t, c.Login())
	start := time.Now()
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	_, err = c.Put("/crosswork/aaa/v1/passwordPolicyConfig", `{}`, UseMutex)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 300*time.Millisecond)
	assert.Equal(t, 0, f.callCount(authChangePath))
}

// TestClientDo_RequestsAreReleasedWhenTheWaitFails releases the held requests when the wait fails.
func TestClientDo_RequestsAreReleasedWhenTheWaitFails(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.timeout = 150 * time.Millisecond
	f, c, write := holdFake(t)
	f.jwtFail = func(n int) bool { return n >= 2 }
	require.NoError(t, c.Login())
	waiting := write()
	require.Eventually(t, func() bool { return f.callCount(authChangePath) == 1 }, 3*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	_, err := c.Get(apiPath)
	require.NoError(t, err, "a request goes on when the wait has failed")
	var werr *WaitError
	require.ErrorAs(t, <-waiting, &werr)
}

// TestClientDo_HoldEndsWhenNoWaitRuns ends the hold when no wait is running.
func TestClientDo_HoldEndsWhenNoWaitRuns(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle, authChangeWait.timeout, authChangeWait.interval = 50*time.Millisecond, 50*time.Millisecond, time.Millisecond
	f, c, _ := holdFake(t)
	require.NoError(t, c.Login())
	c.s.change.note() // a write whose wait never runs, as when its caller was cancelled
	start := time.Now()
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, time.Since(start), 90*time.Millisecond)
	assert.Less(t, time.Since(start), 2*time.Second, "the hold cannot block requests for good")
	_ = f
}

// TestClientDo_HeldRequestStopsWithItsContext stops a held request when its context is cancelled.
func TestClientDo_HeldRequestStopsWithItsContext(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = time.Hour
	_, c, _ := holdFake(t)
	require.NoError(t, c.Login())
	c.s.change.note()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	cc := c.WithContext(ctx)
	_, err := cc.Get(apiPath)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestClientDo_RepeatAfterAnAuthenticationFailureWaitsForTheRestart waits for the restart before it repeats a call that failed to authenticate.
func TestClientDo_RepeatAfterAnAuthenticationFailureWaitsForTheRestart(t *testing.T) {
	shortAuthChangeWait(t)
	authChangeWait.settle = 300 * time.Millisecond
	f := newFake(t)
	noted := make(chan struct{})
	var mu sync.Mutex
	var repeat time.Time
	f.api = func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 { // sent before the restart: answered with the error of the NSO proxy once the write has been noted
			<-noted
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"ietf-restconf:errors":{"error":[{"error-type":"protocol","error-tag":"access-denied"}]}}`)
			return
		}
		mu.Lock()
		repeat = time.Now()
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
	c := f.client(t)
	require.NoError(t, c.Login())
	done := make(chan error, 1)
	go func() {
		_, err := c.Get(apiPath)
		done <- err
	}()
	require.Eventually(t, func() bool { return f.callCount(apiPath) == 1 }, 3*time.Second, 5*time.Millisecond)
	n := c.s.change.note() // an authentication write of the same apply lands while the request is in flight
	noted2 := time.Now()
	go func() { _ = c.awaitAuthChange(n) }()
	close(noted)
	require.NoError(t, <-done)
	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, repeat.Sub(noted2), 250*time.Millisecond, "the request is repeated only after the restart")
}
