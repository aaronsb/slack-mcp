package setup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/sha256"
	"strings"
	"testing"

	"golang.org/x/crypto/pbkdf2"
)

// chromeEncrypt builds an encrypted_value the way Chrome's os_crypt does on
// macOS and Linux, so decryption is tested against the format, not against
// itself.
func chromeEncrypt(t *testing.T, value, password string, iterations, dbVersion int) []byte {
	t.Helper()
	plain := []byte(value)
	if dbVersion >= 24 {
		h := sha256.Sum256([]byte(".slack.com"))
		plain = append(h[:], plain...)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)

	key := pbkdf2.Key([]byte(password), []byte("saltysalt"), iterations, 16, sha1.New)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, []byte(strings.Repeat(" ", aes.BlockSize))).CryptBlocks(out, plain)
	return append([]byte("v10"), out...)
}

const testCookie = "xoxd-AbCdEf%2BghIjK%2FlmNoPqRsTuVwXyZ0123456789%3D%3D"

func TestDecryptChromeCookie(t *testing.T) {
	cases := []struct {
		name       string
		iterations int
		dbVersion  int
	}{
		{"macOS, db v24 host hash", 1003, 24},
		{"macOS, db v23 no hash", 1003, 23},
		{"Linux, db v24 host hash", 1, 24},
		{"Linux, db v23 no hash", 1, 23},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			enc := chromeEncrypt(t, testCookie, "keychain-password", c.iterations, c.dbVersion)
			got, err := decryptChromeCookie(enc, "keychain-password", c.iterations, c.dbVersion)
			if err != nil {
				t.Fatalf("decrypt: %v", err)
			}
			if got != testCookie {
				t.Fatalf("got %q, want %q", got, testCookie)
			}
		})
	}
}

// The bug this guards: a macOS cookie (1003 iterations) decrypted with the
// Linux count produced garbage that reached auth.test as an invalid Cookie
// header. It must be an error naming decryption instead.
func TestDecryptChromeCookieWrongKeyIsAnError(t *testing.T) {
	enc := chromeEncrypt(t, testCookie, "keychain-password", 1003, 24)

	for name, try := range map[string]struct {
		password   string
		iterations int
	}{
		"wrong iteration count": {"keychain-password", 1},
		"wrong password":        {"another-password", 1003},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decryptChromeCookie(enc, try.password, try.iterations, 24)
			if err == nil {
				t.Fatalf("want an error, got a %d-byte value", len(got))
			}
			if !strings.Contains(err.Error(), "did not decrypt") {
				t.Fatalf("error should name decryption, got: %v", err)
			}
		})
	}
}

func TestDecryptChromeCookieRejectsMalformedInput(t *testing.T) {
	for name, enc := range map[string][]byte{
		"too short":       []byte("v1"),
		"unknown prefix":  append([]byte("v20"), make([]byte, 16)...),
		"partial block":   append([]byte("v10"), make([]byte, 15)...),
		"prefix only, 4b": []byte("v10x"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decryptChromeCookie(enc, "p", 1003, 24); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}
