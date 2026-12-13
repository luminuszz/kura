package crypto

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
)

// GenerateKeyFile generates a new X25519 age identity and writes it to path
// with 0600 permissions, creating parent directories with 0700 if needed.
// It fails if path already exists.
func GenerateKeyFile(path string) (publicKey string, err error) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return "", fmt.Errorf("generate age identity: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", fmt.Errorf("create key directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", fmt.Errorf("create key file: %w", err)
	}

	pub := id.Recipient().String()
	_, writeErr := fmt.Fprintf(f, "# public key: %s\n%s\n", pub, id.String())
	closeErr := f.Close()
	if writeErr != nil {
		return "", fmt.Errorf("write key file: %w", writeErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close key file: %w", closeErr)
	}

	return pub, nil
}

// LoadIdentity loads the first X25519 age identity from keyFile, or from
// KURA_AGE_KEY / KURA_AGE_KEY_FILE when keyFile is empty. File-based keys
// must not be group- or world-accessible (mode & 0077 == 0).
func LoadIdentity(keyFile string) (*age.X25519Identity, error) {
	if keyFile == "" {
		if envKey := os.Getenv("KURA_AGE_KEY"); envKey != "" {
			return parseFirstX25519Identity(strings.NewReader(envKey))
		}
		keyFile = os.Getenv("KURA_AGE_KEY_FILE")
		if keyFile == "" {
			return nil, errors.New("no age key file or KURA_AGE_KEY provided")
		}
	}

	info, err := os.Stat(keyFile)
	if err != nil {
		return nil, fmt.Errorf("stat key file: %w", err)
	}
	if perm := info.Mode().Perm(); (perm & 0077) != 0 {
		return nil, fmt.Errorf("key file %s has insecure permissions %04o; run: chmod 600 %s", keyFile, perm, keyFile)
	}

	f, err := os.Open(keyFile)
	if err != nil {
		return nil, fmt.Errorf("open key file: %w", err)
	}
	defer f.Close()

	return parseFirstX25519Identity(f)
}

func parseFirstX25519Identity(r io.Reader) (*age.X25519Identity, error) {
	identities, err := age.ParseIdentities(r)
	if err != nil {
		return nil, fmt.Errorf("parse age identities: %w", err)
	}
	for _, raw := range identities {
		if id, ok := raw.(*age.X25519Identity); ok {
			return id, nil
		}
	}
	return nil, errors.New("no X25519 age identity found")
}

// EncryptStream streams plaintext from src to dst encrypted for recipient.
func EncryptStream(dst io.Writer, src io.Reader, recipient age.Recipient) error {
	w, err := age.Encrypt(dst, recipient)
	if err != nil {
		return fmt.Errorf("age encrypt: %w", err)
	}
	if _, err := io.Copy(w, src); err != nil {
		return fmt.Errorf("encrypt stream: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("finalize age stream: %w", err)
	}
	return nil
}

// DecryptStream streams age-encrypted data from src to dst using identity.
func DecryptStream(dst io.Writer, src io.Reader, identity age.Identity) error {
	r, err := age.Decrypt(src, identity)
	if err != nil {
		return fmt.Errorf("age decrypt: %w", err)
	}
	if _, err := io.Copy(dst, r); err != nil {
		return fmt.Errorf("decrypt stream: %w", err)
	}
	return nil
}

// HashFileSHA256 computes the SHA-256 hex digest and byte size of the file at path.
func HashFileSHA256(path string) (hexDigest string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("open file for hashing: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fmt.Errorf("hash file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
