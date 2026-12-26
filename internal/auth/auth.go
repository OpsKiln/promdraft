// Package auth holds password hashing, random tokens and the login limiter.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id with the parameters that OWASP recommends (19 MiB, 2 passes).
const (
	memory  = 19 * 1024
	passes  = 2
	threads = 1
	keyLen  = 32
)

// Hashing costs memory on purpose, so only a few may run at the same time.
var slots = make(chan struct{}, 4)

func derive(password string, salt []byte) []byte {
	slots <- struct{}{}
	defer func() { <-slots }()
	return argon2.IDKey([]byte(password), salt, passes, memory, threads, keyLen)
}

// Hash returns a salted Argon2id hash.
func Hash(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, passes, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(derive(password, salt)))
}

var dummySalt = []byte("promdraft-dummy!")

// Verify checks a password. An empty hash stands for an unknown user. It costs
// the same time, so the answer does not reveal which user names exist.
func Verify(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[3] != fmt.Sprintf("m=%d,t=%d,p=%d", memory, passes, threads) {
		derive(password, dummySalt)
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) != keyLen {
		derive(password, dummySalt)
		return false
	}
	return subtle.ConstantTimeCompare(derive(password, salt), want) == 1
}

// CheckPassword enforces the password policy.
func CheckPassword(username, password string) error {
	switch {
	case utf8.RuneCountInString(password) < 12:
		return errors.New("the password needs at least 12 characters")
	case len(password) > 256:
		return errors.New("the password is too long")
	case strings.Contains(strings.ToLower(password), strings.ToLower(username)):
		return errors.New("the password must not contain the user name")
	case strings.Count(password, password[:1]) == len(password):
		return errors.New("the password must not repeat one character")
	}
	return nil
}

// Token returns 256 random bits as hex.
func Token() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// TokenHash is what the database stores, so a stolen database holds no
// usable session.
func TokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Limiter slows down password guessing.
type Limiter struct {
	Window time.Duration
	mu     sync.Mutex
	fails  map[string][]time.Time
	Now    func() time.Time
}

// NewLimiter returns a limiter with a sliding window.
func NewLimiter(window time.Duration) *Limiter {
	return &Limiter{Window: window, fails: map[string][]time.Time{}, Now: time.Now}
}

// Take counts an attempt and reports whether it is allowed. The attempt counts
// before the password check, so parallel requests cannot slip through.
func (l *Limiter) Take(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	if len(l.fails) > 10000 {
		for k, v := range l.fails {
			if now.Sub(v[len(v)-1]) > l.Window {
				delete(l.fails, k)
			}
		}
	}
	keep := l.fails[key][:0:0]
	for _, t := range l.fails[key] {
		if now.Sub(t) < l.Window {
			keep = append(keep, t)
		}
	}
	if len(keep) >= max {
		l.fails[key] = keep
		return false
	}
	l.fails[key] = append(keep, now)
	return true
}

// Reset forgets a key after a successful login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
