//go:build darwin

package setup

import "testing"

// Chrome on macOS derives its cookie key with 1003 PBKDF2 iterations
// (os_crypt_mac.mm); 1 is the Linux count and decrypts nothing here.
func TestChromeKDFIterationsDarwin(t *testing.T) {
	if chromeKDFIterations != 1003 {
		t.Fatalf("chromeKDFIterations = %d on macOS, want 1003", chromeKDFIterations)
	}
}
