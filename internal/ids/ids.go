// Package ids generates the prefixed random identifiers from TECH_SPEC §3.
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"unicode"
)

const alphabet = "0123456789abcdefghjkmnpqrstvwxyz" // Crockford base32, lowercase

// New returns prefix + "_" + 16 random base32 characters (80 bits).
func New(prefix string) string {
	return prefix + "_" + Random(16)
}

// Random returns n random characters from the lowercase base32 alphabet.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// Player returns a player ID: "p_" + 8 hex characters (BRIEF canonical
// values). It is unique per environment; callers retry on conflict.
func Player() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "p_" + hex.EncodeToString(b)
}

// ProjectID returns a human project ID such as "sc-7c2e91": the initials of
// the first two words of the game name (or "gm") and 6 hex characters.
func ProjectID(gameName string) string {
	var initials []rune
	for _, w := range strings.Fields(gameName) {
		for _, r := range w {
			if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
				initials = append(initials, unicode.ToLower(r))
				break
			}
		}
		if len(initials) == 2 {
			break
		}
	}
	prefix := string(initials)
	if len(prefix) < 2 {
		prefix = "gm"
	}
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + "-" + hex.EncodeToString(b)
}

// Token returns n random bytes encoded as base62, for secrets shown to people.
func Token(n int) string {
	const b62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	out := make([]byte, n)
	buf := make([]byte, n*2)
	i := 0
	for i < n {
		if _, err := rand.Read(buf); err != nil {
			panic(err)
		}
		for _, c := range buf {
			if c >= 248 { // reject to avoid modulo bias (248 = 62*4)
				continue
			}
			out[i] = b62[int(c)%62]
			i++
			if i == n {
				break
			}
		}
	}
	return string(out)
}
