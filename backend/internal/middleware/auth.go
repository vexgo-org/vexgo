// Package middleware provides HTTP middleware for authentication,
// authorization and request logging.
package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/vexgo-org/vexgo/backend/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"
)

// Context keys used to carry the authenticated user through the gin context.
const (
	CtxUserKey   = "user"
	CtxUserIDKey = "userID"
)

// Auth holds the database connection and JWT secret used to validate tokens.
type Auth struct {
	db        *gorm.DB
	jwtSecret []byte
}

// NewAuth creates the authentication middleware with the given database and JWT secret.
func NewAuth(db *gorm.DB, jwtSecret []byte) *Auth {
	return &Auth{db: db, jwtSecret: jwtSecret}
}

// CurrentUser extracts the authenticated user from the gin context.
// It returns the user and true when the context holds a complete user
// record (id, username and role); otherwise it returns a zero-value User
// and false.
func CurrentUser(c *gin.Context) (model.User, bool) {
	userContext, exists := c.Get(CtxUserKey)
	if !exists {
		return model.User{}, false
	}
	userMap, ok := userContext.(map[string]any)
	if !ok {
		return model.User{}, false
	}
	id, ok := userMap["id"].(uint)
	if !ok {
		return model.User{}, false
	}
	username, ok := userMap["username"].(string)
	if !ok {
		return model.User{}, false
	}
	role, ok := userMap["role"].(model.UserRole)
	if !ok {
		return model.User{}, false
	}
	return model.User{ID: id, Username: username, Role: role}, true
}

// claimsUserID extracts the user_id claim as a uint, returning 0 when the
// claim is missing or not numeric.
func claimsUserID(claims jwt.MapClaims) uint {
	if v, ok := claims["user_id"].(float64); ok {
		return uint(v)
	}
	return 0
}

// claimsUsername extracts the username claim, returning "" when missing.
func claimsUsername(claims jwt.MapClaims) string {
	if v, ok := claims["username"].(string); ok {
		return v
	}
	return ""
}

// CurrentUserID extracts only the user ID from the context.
// Returns 0 when no user is authenticated.
func CurrentUserID(c *gin.Context) uint {
	if uid, exists := c.Get(CtxUserIDKey); exists {
		switch v := uid.(type) {
		case uint:
			return v
		case int:
			return uint(v)
		case float64:
			return uint(v)
		}
	}
	return 0
}

// BearerToken extracts the credential from an Authorization header value of
// the form "Bearer <token>". It reports false for a missing header, another
// scheme, a malformed value, or an empty token, so every caller applies one
// definition of a well-formed bearer credential. Callers decide how to react:
// JWTAuth rejects the request while OptionalJWTAuth treats it as anonymous.
func BearerToken(header string) (string, bool) {
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || parts[0] != "Bearer" {
		return "", false
	}
	if parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

// JWTAuth authenticates requests via a Bearer JWT and writes the user info
// into the gin context.
func (a *Auth) JWTAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "No authentication information provided"})
			return
		}

		rawToken, ok := BearerToken(authHeader)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Authentication format error"})
			return
		}

		token, err := jwt.Parse(rawToken, func(token *jwt.Token) (any, error) {
			// Pin the signing method: only tokens this server signed with
			// HS256 are accepted, so a token using another HMAC variant (or an
			// asymmetric algorithm) is rejected instead of verified.
			if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
				return nil, jwt.ErrTokenUnverifiable
			}
			return a.jwtSecret, nil
		})

		if err != nil || !token.Valid {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid token"})
			return
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid token"})
			return
		}
		userID := claimsUserID(claims)
		if userID == 0 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid token"})
			return
		}

		// Verify password version and get latest role
		var dbRole model.UserRole
		if a.db != nil {
			var user model.User
			if err := a.db.First(&user, userID).Error; err != nil {
				// The user was deleted after the token was issued; do not
				// fall back to the token's role claim.
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "User no longer exists"})
				return
			}
			// Check if password version in token matches current user's password version
			if tokenPasswordVersion, ok := claims["password_version"].(float64); ok {
				if int(tokenPasswordVersion) != user.PasswordVersion {
					c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Password has been changed, please log in again"})
					return
				}
			}
			// Check if token was issued before last login to prevent token reuse
			if tokenIat, ok := claims["iat"].(float64); ok {
				if int64(tokenIat) < user.LastLoginAt.Unix() {
					c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Token is invalid, please log in again"})
					return
				}
			}
			dbRole = user.Role
		}

		c.Set(CtxUserIDKey, userID)

		// Get complete user information and set in context
		userInfo := map[string]any{
			"id":       userID,
			"username": claimsUsername(claims),
		}

		// Safely get role information, prefer database role
		if dbRole != "" {
			userInfo["role"] = dbRole
		} else if role, ok := claims["role"].(string); ok {
			userInfo["role"] = model.UserRole(role)
		} else {
			userInfo["role"] = model.UserRole("")
		}

		c.Set(CtxUserKey, userInfo)

		c.Next()
	}
}

// OptionalJWTAuth attempts to parse a JWT from the Authorization header and
// write the user info to the context. If the token is missing or invalid the
// request is not blocked (used for public endpoints that can detect a
// logged-in user without requiring authentication).
func (a *Auth) OptionalJWTAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.Next()
			return
		}

		rawToken, ok := BearerToken(authHeader)
		if !ok {
			c.Next()
			return
		}

		token, err := jwt.Parse(rawToken, func(token *jwt.Token) (any, error) {
			// Same pin as JWTAuth: only this server's HS256 tokens are valid.
			if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
				return nil, jwt.ErrTokenUnverifiable
			}
			return a.jwtSecret, nil
		})

		if err != nil || !token.Valid {
			// Do not interrupt request, only ignore invalid token
			c.Next()
			return
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			// Do not interrupt request, only ignore unparseable token
			c.Next()
			return
		}
		userID := claimsUserID(claims)
		validToken := true

		// Verify password version and get latest role. A user that no longer
		// exists makes the token invalid (treated as anonymous).
		var dbRole model.UserRole
		if a.db != nil && userID != 0 {
			var user model.User
			if err := a.db.First(&user, userID).Error; err != nil {
				validToken = false
			} else {
				// Check if password version in token matches current user's password version
				if tokenPasswordVersion, ok := claims["password_version"].(float64); ok {
					if int(tokenPasswordVersion) != user.PasswordVersion {
						validToken = false
					}
				}
				// Check if token was issued before last login to prevent token reuse
				if tokenIat, ok := claims["iat"].(float64); ok {
					if int64(tokenIat) < user.LastLoginAt.Unix() {
						validToken = false
					}
				}
				dbRole = user.Role
			}
		}

		if !validToken {
			// Do not interrupt request, only ignore invalid token
			c.Next()
			return
		}

		// Safely set userID/username/role
		if userID != 0 {
			c.Set(CtxUserIDKey, userID)
		}
		userInfo := map[string]any{
			"id":       userID,
			"username": claimsUsername(claims),
			"role":     model.UserRole(""),
		}

		if dbRole != "" {
			userInfo["role"] = dbRole
		} else if role, ok := claims["role"].(string); ok {
			userInfo["role"] = model.UserRole(role)
		}
		c.Set(CtxUserKey, userInfo)

		c.Next()
	}
}

// UserLookup resolves a user id to the account it names. It lets callers
// outside the middleware chain resolve the account through their own
// persistence layer instead of handing a database handle to the middleware.
type UserLookup func(ctx context.Context, id uint) (model.User, error)

// TokenUser validates a raw bearer token and resolves it to the current
// database user, applying every rule JWTAuth applies to a request: the token
// must be HS256-signed with this server's secret, carry a usable user_id, and
// name an account that still exists with a matching password version and a last
// login no later than the token's iat.
//
// It is the shared entry point for callers outside the middleware chain (the
// public renderer's draft-page preview) so they cannot re-derive authorization
// from the token's role claim. The returned role is read from the database, and
// a missing lookup fails closed rather than trusting the signature alone.
//
// The lookup runs under the caller's context, so a cancelled request does not
// leave the user query running.
func TokenUser(ctx context.Context, secret []byte, rawToken string, lookup UserLookup) (model.User, bool) {
	hasLookup := lookup != nil
	hasToken := rawToken != ""
	hasSecret := len(secret) > 0
	if !hasLookup || !hasToken || !hasSecret {
		return model.User{}, false
	}

	token, err := jwt.Parse(rawToken, func(token *jwt.Token) (any, error) {
		// Same pin as JWTAuth: only this server's HS256 tokens are verified.
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, jwt.ErrTokenUnverifiable
		}
		return secret, nil
	})
	if err != nil || !token.Valid {
		return model.User{}, false
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return model.User{}, false
	}
	userID := claimsUserID(claims)
	if userID == 0 {
		return model.User{}, false
	}

	user, err := lookup(ctx, userID)
	if err != nil {
		// The token names an account that no longer exists; never fall back
		// to its role claim.
		return model.User{}, false
	}
	if tokenPasswordVersion, ok := claims["password_version"].(float64); ok {
		if int(tokenPasswordVersion) != user.PasswordVersion {
			return model.User{}, false
		}
	}
	if tokenIat, ok := claims["iat"].(float64); ok {
		if int64(tokenIat) < user.LastLoginAt.Unix() {
			return model.User{}, false
		}
	}

	return user, true
}
