package setup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"golang.org/x/crypto/pbkdf2"
	_ "modernc.org/sqlite"
)

// ExtractSlackDCookie reads the "d" cookie directly from Chrome's encrypted
// Cookies SQLite database without launching Chrome.
//
// Steps:
//  1. Copy the Cookies file (Chrome holds a lock on the original)
//  2. Query for the "d" cookie on slack.com
//  3. Get the decryption key from the platform keychain (OS-specific)
//  4. Decrypt: PBKDF2-SHA1(password, "saltysalt", per-platform iterations) → AES-128-CBC
//  5. Strip 32-byte SHA256 domain hash (cookie DB version 24+)
//  6. Delete the copy
func ExtractSlackDCookie(userDataDir, profileDir string) (string, error) {
	cookiesPath := filepath.Join(userDataDir, profileDir, "Cookies")
	if _, err := os.Stat(cookiesPath); err != nil {
		return "", fmt.Errorf("cookies file not found: %s", cookiesPath)
	}

	// Copy to temp file to avoid SQLite lock conflicts
	tmpFile, err := os.CreateTemp("", "slack-mcp-cookies-*.db")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpPath)

	data, err := os.ReadFile(cookiesPath)
	if err != nil {
		return "", fmt.Errorf("failed to read cookies file: %w", err)
	}
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		return "", fmt.Errorf("failed to write temp cookies: %w", err)
	}

	log.Printf("Cookie extract: reading %s", cookiesPath)

	db, err := sql.Open("sqlite", tmpPath)
	if err != nil {
		return "", fmt.Errorf("failed to open cookies db: %w", err)
	}
	defer db.Close()

	// Check cookie database version (affects decrypted value format)
	var dbVersion int
	if err := db.QueryRow("SELECT value FROM meta WHERE key='version'").Scan(&dbVersion); err != nil {
		dbVersion = 0
	}

	var encryptedValue []byte
	err = db.QueryRow(
		`SELECT encrypted_value FROM cookies
		 WHERE name = 'd' AND host_key LIKE '%slack.com'
		 LIMIT 1`,
	).Scan(&encryptedValue)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("no d cookie found for slack.com in %s/%s", userDataDir, profileDir)
	}
	if err != nil {
		return "", fmt.Errorf("failed to query cookies: %w", err)
	}

	if len(encryptedValue) < 4 {
		return "", fmt.Errorf("encrypted cookie value too short (%d bytes)", len(encryptedValue))
	}

	prefix := string(encryptedValue[:3])
	if prefix != "v10" && prefix != "v11" {
		return "", fmt.Errorf("unknown encryption prefix: %q", prefix)
	}

	log.Printf("Cookie extract: found encrypted d cookie (prefix=%s, dbVersion=%d, %d bytes)", prefix, dbVersion, len(encryptedValue))

	// Get the encryption password from the platform keychain
	password, err := getChromeSafeStorageKey()
	if err != nil {
		return "", err
	}

	result, err := decryptChromeCookie(encryptedValue, password, chromeKDFIterations, dbVersion)
	if err != nil {
		return "", err
	}

	log.Printf("Cookie extract: successfully decrypted d cookie (%d chars)", len(result))
	return result, nil
}

// chromeIV is the fixed CBC IV Chrome's os_crypt uses on macOS and Linux:
// sixteen spaces.
var chromeIV = []byte("                ")

// decryptChromeCookie decrypts a v10/v11 Chrome cookie value:
// PBKDF2-SHA1(password, "saltysalt", iterations) → 16-byte key → AES-128-CBC
// with a space IV and PKCS#7 padding. The iteration count is per platform
// (chromeKDFIterations): 1003 on macOS, 1 on Linux. Cookie DB version 24+
// prefixes the plaintext with the SHA-256 of the host, which is removed.
//
// A wrong key or iteration count does not fail AES-CBC; it yields bytes.
// Bad padding or a non-printable result is therefore an error here, so it
// is reported as a decryption failure instead of reaching auth.test as an
// invalid Cookie header.
func decryptChromeCookie(encryptedValue []byte, password string, iterations, dbVersion int) (string, error) {
	if len(encryptedValue) < 4 {
		return "", fmt.Errorf("encrypted cookie value too short (%d bytes)", len(encryptedValue))
	}
	if prefix := string(encryptedValue[:3]); prefix != "v10" && prefix != "v11" {
		return "", fmt.Errorf("unknown encryption prefix: %q", prefix)
	}

	key := pbkdf2.Key([]byte(password), []byte("saltysalt"), iterations, 16, sha1.New)

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("failed to create cipher: %w", err)
	}

	ciphertext := encryptedValue[3:]
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return "", fmt.Errorf("ciphertext length %d not a multiple of block size", len(ciphertext))
	}

	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, chromeIV).CryptBlocks(plain, ciphertext)

	const failed = "cookie did not decrypt: wrong keychain key, or a Chrome cookie encryption this version does not support"

	// Remove PKCS#7 padding, which must be well formed.
	padLen := int(plain[len(plain)-1])
	if padLen < 1 || padLen > aes.BlockSize {
		return "", fmt.Errorf("%s (bad padding)", failed)
	}
	for _, b := range plain[len(plain)-padLen:] {
		if int(b) != padLen {
			return "", fmt.Errorf("%s (bad padding)", failed)
		}
	}
	plain = plain[:len(plain)-padLen]

	// Cookie DB version 24+: first 32 bytes are SHA256 hash of the domain
	if dbVersion >= 24 && len(plain) > 32 {
		plain = plain[32:]
	}

	if len(plain) == 0 {
		return "", fmt.Errorf("decrypted cookie is empty")
	}
	for _, b := range plain {
		if b < 0x20 || b >= 0x7f {
			return "", fmt.Errorf("%s (non-printable bytes)", failed)
		}
	}

	return string(plain), nil
}
