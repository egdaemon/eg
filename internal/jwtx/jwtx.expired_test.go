package jwtx_test

import (
	"testing"
	"time"

	"github.com/egdaemon/eg/internal/jwtx"
	"github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/require"
)

func TestExpired(t *testing.T) {
	t.Run("is true once the token passed its expiry", func(t *testing.T) {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour))}).SignedString([]byte("secret"))
		require.NoError(t, err)
		require.True(t, jwtx.Expired(token))
	})

	t.Run("is false before the token expires", func(t *testing.T) {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}).SignedString([]byte("secret"))
		require.NoError(t, err)
		require.False(t, jwtx.Expired(token))
	})

	t.Run("does not verify the signature", func(t *testing.T) {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour))}).SignedString([]byte("some other secret"))
		require.NoError(t, err)
		require.True(t, jwtx.Expired(token))
	})

	t.Run("is false for a token without an expiry", func(t *testing.T) {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: "forever"}).SignedString([]byte("secret"))
		require.NoError(t, err)
		require.False(t, jwtx.Expired(token))
	})

	t.Run("is false for a blank or malformed token", func(t *testing.T) {
		require.False(t, jwtx.Expired(""))
		require.False(t, jwtx.Expired("not a jwt"))
	})
}
