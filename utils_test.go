package crosswork

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestRedact hides passwords, communities and tokens and keeps the other fields.
func TestRedact(t *testing.T) {
	in := `{"profile":"p","user_pass":[{"user_name":"u","password":"a\"b","enable_password_data":"x"}],"read_community":"public","token":"t","remote-password":"r","note":"keep"}`
	out := redact(in)
	for _, secret := range []string{`a\"b`, `"x"`, `public`, `"t"`, `"r"`} {
		assert.NotContains(t, out, secret)
	}
	assert.Contains(t, out, `"user_name":"u"`)
	assert.Contains(t, out, `"note":"keep"`)
}

// TestTruncate shortens a long text.
func TestTruncate(t *testing.T) {
	assert.Equal(t, "abc...", truncate("abcdef", 3))
	assert.Equal(t, "abc", truncate("abc", 3))
}

// TestOneLine joins the lines and the white space of a text into one line.
func TestOneLine(t *testing.T) { assert.Equal(t, "a b c", oneLine("a\n  b\t c")) }

// TestCollapseSlashes collapses repeated slashes in a path.
func TestCollapseSlashes(t *testing.T) { assert.Equal(t, "/a/b/c", collapseSlashes("//a///b/c")) }

// TestContains checks whether a value is in a list.
func TestContains(t *testing.T) {
	assert.True(t, contains([]string{"a", "b"}, "b"))
	assert.False(t, contains([]string{"a"}, "z"))
}
