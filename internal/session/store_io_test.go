package session

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestValidDigestIOPreservesHexLanguage(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("0", 64), strings.Repeat("aBcDeF09", 8), strings.Repeat("F", 64),
		"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 64),
		strings.Repeat("a", 63) + "\x00", strings.Repeat("a", 62) + "é",
	} {
		_, err := hex.DecodeString(value)
		want := len(value) == 64 && err == nil
		if got := validDigest(value); got != want {
			t.Fatalf("validDigest(%q)=%v, want %v", value, got, want)
		}
	}
}

func TestOwnsIOPreservesNamespaceAndLowerHex(t *testing.T) {
	nonce := strings.Repeat("0123456789abcdef", 2)
	for _, namespace := range []string{"", "owner", "owner.nested", strings.Repeat("f", 64)} {
		for _, id := range []string{
			namespace + "." + nonce, namespace + "." + strings.ToUpper(nonce),
			namespace + "." + nonce[:31], namespace + "." + nonce + "0", namespace + nonce,
			namespace + ".." + nonce, "wrong." + nonce, namespace + "." + nonce[:30] + "é",
			namespace + "." + nonce[:31] + "\x00", "", namespace,
		} {
			suffix, ok := strings.CutPrefix(id, namespace+".")
			want := ok && len(suffix) == 32 && strings.IndexFunc(suffix, func(r rune) bool {
				return (r < 'a' || r > 'f') && (r < '0' || r > '9')
			}) < 0
			if got := Owns(namespace, contract.RunID(id)); got != want {
				t.Fatalf("Owns(%q, %q)=%v, want %v", namespace, id, got, want)
			}
		}
	}
}
