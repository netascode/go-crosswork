package crosswork

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClientLogout ends the session so that it no longer counts against the session limit.
func TestClientLogout(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	require.Equal(t, 1, f.sessions())

	require.NoError(t, c.Logout())
	assert.Equal(t, 0, f.sessions(), "the ticket is gone, so it no longer counts against the limit")
	del := f.last()
	assert.Equal(t, "DELETE", del.Method)
	assert.Equal(t, "/crosswork/sso/v1/tickets/TGT-1-abc-cas", del.Path)
	assert.True(t, strings.HasPrefix(del.Header.Get("Authorization"), "Bearer "), "the call needs the bearer token")
	tok, _ := c.s.current()
	assert.Empty(t, tok)
	assert.Empty(t, c.s.ticket())
}

// TestClientLogout_NoSession sends nothing when there is no session.
func TestClientLogout_NoSession(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Logout())
	assert.Empty(t, f.reqs, "nothing was logged in, so nothing is sent")
}

// TestClientLogout_Twice sends nothing for a second logout.
func TestClientLogout_Twice(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	require.NoError(t, c.Logout())
	n := len(f.reqs)
	require.NoError(t, c.Logout())
	assert.Len(t, f.reqs, n, "the second call sends nothing")
}

// TestClientLogout_WithTokenDoesNothing does nothing for a client built with a token and keeps the token.
func TestClientLogout_WithTokenDoesNothing(t *testing.T) {
	f := newFake(t)
	c := f.client(t, WithToken(f.tokenFor(time.Hour)))
	require.NoError(t, c.Logout())
	assert.Empty(t, f.reqs)
	tok, _ := c.s.current()
	assert.NotEmpty(t, tok, "the supplied token is kept")
}

// TestClientLogout_LogsInAgainAfterwards logs in again for the next call after a logout.
func TestClientLogout_LogsInAgainAfterwards(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	_, err := c.Get(apiPath)
	require.NoError(t, err)
	require.NoError(t, c.Logout())
	_, err = c.Get(apiPath)
	require.NoError(t, err)
	logins, _ := f.counts()
	assert.Equal(t, 2, logins)
	assert.Equal(t, 1, f.sessions())
}

// TestClientLogout_ExpiredJWTGetsANewOneFromTheTicket gets a new token from the ticket first when the token is out of date.
func TestClientLogout_ExpiredJWTGetsANewOneFromTheTicket(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	c.s.mu.Lock()
	c.s.exp = time.Now().Add(-time.Minute) // the JWT is out of date, the ticket is not
	c.s.mu.Unlock()
	require.NoError(t, c.Logout())
	logins, mints := f.counts()
	assert.Equal(t, 1, logins, "no second session is created to log out")
	assert.Equal(t, 2, mints)
	assert.Equal(t, 0, f.sessions())
}

// TestClientLogout_AlreadyEnded treats a ticket that Crosswork already ended as logged out.
func TestClientLogout_AlreadyEnded(t *testing.T) {
	for name, status := range map[string]int{"403": 403, "401": 401, "404": 404} {
		f := newFake(t)
		c := f.client(t)
		require.NoError(t, c.Login())
		f.logoutCode = status
		assert.NoError(t, c.Logout(), name)
		assert.Empty(t, c.s.ticket(), name)
	}
}

// TestClientLogout_ServerErrorKeepsTheSession keeps the session and returns the error when the logout fails with a server error.
func TestClientLogout_ServerErrorKeepsTheSession(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	require.NoError(t, c.Login())
	f.logoutCode = 500
	err := c.Logout()
	require.Error(t, err)
	assert.Equal(t, 500, StatusCode(err))
	assert.NotEmpty(t, c.s.ticket(), "the ticket is kept so that Logout can be tried again")
	f.logoutCode = 0
	require.NoError(t, c.Logout())
	assert.Equal(t, 0, f.sessions())
}

// TestClientLogout_SharedByCopies ends the one session that a client and its copies share.
func TestClientLogout_SharedByCopies(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	cp := c.WithContext(context.Background())
	require.NoError(t, cp.Login())
	require.NoError(t, c.Logout())
	assert.Equal(t, 0, f.sessions(), "a copy and the original share one session")
}
