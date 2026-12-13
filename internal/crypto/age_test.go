package crypto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func TestGenerateKeyFile(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "nested", "keys", "kura.key")

	pub, err := GenerateKeyFile(keyPath)
	if err != nil {
		t.Fatalf("GenerateKeyFile failed: %v", err)
	}
	if !strings.HasPrefix(pub, "age1") {
		t.Fatalf("expected public key to start with age1, got %q", pub)
	}

	dirInfo, err := os.Stat(filepath.Dir(keyPath))
	if err != nil {
		t.Fatalf("stat parent dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("expected parent dir mode 0700, got %o", dirInfo.Mode().Perm())
	}

	fileInfo, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0600 {
		t.Fatalf("expected key file mode 0600, got %o", fileInfo.Mode().Perm())
	}

	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, "# public key: "+pub+"\n") {
		t.Fatalf("expected public key comment in file, got:\n%s", content)
	}
	if !strings.Contains(content, "AGE-SECRET-KEY-1") {
		t.Fatalf("expected secret key in file, got:\n%s", content)
	}

	id, err := LoadIdentity(keyPath)
	if err != nil {
		t.Fatalf("LoadIdentity failed: %v", err)
	}
	if id.Recipient().String() != pub {
		t.Fatalf("loaded recipient %q != generated %q", id.Recipient().String(), pub)
	}
}

func TestGenerateKeyFileDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "existing.key")

	const sentinel = "do-not-overwrite\n"
	if err := os.WriteFile(keyPath, []byte(sentinel), 0600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	if _, err := GenerateKeyFile(keyPath); err == nil {
		t.Fatal("expected error when key file already exists, got nil")
	}

	got, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if string(got) != sentinel {
		t.Fatalf("existing file was modified: got %q", string(got))
	}
}

func TestLoadIdentityPermissions(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "kura.key")

	if _, err := GenerateKeyFile(keyPath); err != nil {
		t.Fatalf("GenerateKeyFile: %v", err)
	}

	for _, perm := range []os.FileMode{0644, 0640, 0604, 0660, 0606} {
		if err := os.Chmod(keyPath, perm); err != nil {
			t.Fatalf("chmod %o: %v", perm, err)
		}
		_, err := LoadIdentity(keyPath)
		if err == nil {
			t.Fatalf("expected error for permissions %o, got nil", perm)
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("expected error mentioning chmod 600 for %o, got: %v", perm, err)
		}
	}

	if err := os.Chmod(keyPath, 0600); err != nil {
		t.Fatalf("chmod 0600: %v", err)
	}
	if _, err := LoadIdentity(keyPath); err != nil {
		t.Fatalf("expected 0600 key file to load, got: %v", err)
	}
}

func TestLoadIdentityEnvVars(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "env.key")
	pub, err := GenerateKeyFile(keyPath)
	if err != nil {
		t.Fatalf("GenerateKeyFile: %v", err)
	}

	idFromFile, err := LoadIdentity(keyPath)
	if err != nil {
		t.Fatalf("LoadIdentity(file): %v", err)
	}

	t.Run("KURA_AGE_KEY", func(t *testing.T) {
		t.Setenv("KURA_AGE_KEY", idFromFile.String())
		t.Setenv("KURA_AGE_KEY_FILE", "/nonexistent/should-not-be-used")

		id, err := LoadIdentity("")
		if err != nil {
			t.Fatalf("LoadIdentity from KURA_AGE_KEY: %v", err)
		}
		if id.Recipient().String() != pub {
			t.Fatalf("got recipient %q, want %q", id.Recipient().String(), pub)
		}
	})

	t.Run("KURA_AGE_KEY_FILE", func(t *testing.T) {
		t.Setenv("KURA_AGE_KEY", "")
		t.Setenv("KURA_AGE_KEY_FILE", keyPath)

		id, err := LoadIdentity("")
		if err != nil {
			t.Fatalf("LoadIdentity from KURA_AGE_KEY_FILE: %v", err)
		}
		if id.Recipient().String() != pub {
			t.Fatalf("got recipient %q, want %q", id.Recipient().String(), pub)
		}
	})

	t.Run("KURA_AGE_KEY_FILE enforces permissions", func(t *testing.T) {
		t.Setenv("KURA_AGE_KEY", "")
		t.Setenv("KURA_AGE_KEY_FILE", keyPath)
		if err := os.Chmod(keyPath, 0644); err != nil {
			t.Fatalf("chmod 0644: %v", err)
		}
		defer os.Chmod(keyPath, 0600)

		if _, err := LoadIdentity(""); err == nil {
			t.Fatal("expected permission error for KURA_AGE_KEY_FILE with 0644")
		}
	})

	t.Run("explicit keyFile overrides env vars", func(t *testing.T) {
		otherPath := filepath.Join(dir, "other.key")
		otherPub, err := GenerateKeyFile(otherPath)
		if err != nil {
			t.Fatalf("GenerateKeyFile(other): %v", err)
		}
		t.Setenv("KURA_AGE_KEY", idFromFile.String())
		t.Setenv("KURA_AGE_KEY_FILE", keyPath)

		id, err := LoadIdentity(otherPath)
		if err != nil {
			t.Fatalf("LoadIdentity(otherPath): %v", err)
		}
		if id.Recipient().String() != otherPub {
			t.Fatalf("got recipient %q, want %q", id.Recipient().String(), otherPub)
		}
	})

	t.Run("no key source returns error", func(t *testing.T) {
		t.Setenv("KURA_AGE_KEY", "")
		t.Setenv("KURA_AGE_KEY_FILE", "")

		if _, err := LoadIdentity(""); err == nil {
			t.Fatal("expected error when no key file or env var is set")
		}
	})
}

func TestLoadIdentityInvalidFiles(t *testing.T) {
	dir := t.TempDir()

	if _, err := LoadIdentity(filepath.Join(dir, "missing.key")); err == nil {
		t.Fatal("expected error for missing key file")
	}

	emptyPath := filepath.Join(dir, "empty.key")
	if err := os.WriteFile(emptyPath, []byte("# just a comment\n"), 0600); err != nil {
		t.Fatalf("write empty key: %v", err)
	}
	if _, err := LoadIdentity(emptyPath); err == nil {
		t.Fatal("expected error for file with no identities")
	}
}

func TestEncryptDecryptStreamRoundTrip(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("GenerateX25519Identity: %v", err)
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", []byte{}},
		{"small", []byte("kura backup payload")},
		{"large", bytes.Repeat([]byte("0123456789abcdef"), 20*1024)}, // 320 KiB
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var encrypted bytes.Buffer
			if err := EncryptStream(&encrypted, bytes.NewReader(tc.data), id.Recipient()); err != nil {
				t.Fatalf("EncryptStream: %v", err)
			}

			var decrypted bytes.Buffer
			if err := DecryptStream(&decrypted, &encrypted, id); err != nil {
				t.Fatalf("DecryptStream: %v", err)
			}

			if !bytes.Equal(decrypted.Bytes(), tc.data) {
				t.Fatalf("decrypted bytes mismatch: got len %d, want len %d", decrypted.Len(), len(tc.data))
			}
		})
	}

	t.Run("wrong identity fails", func(t *testing.T) {
		other, err := age.GenerateX25519Identity()
		if err != nil {
			t.Fatalf("GenerateX25519Identity: %v", err)
		}

		var encrypted bytes.Buffer
		if err := EncryptStream(&encrypted, strings.NewReader("secret"), id.Recipient()); err != nil {
			t.Fatalf("EncryptStream: %v", err)
		}

		var decrypted bytes.Buffer
		if err := DecryptStream(&decrypted, &encrypted, other); err == nil {
			t.Fatal("expected error decrypting with wrong identity")
		}
	})
}

func TestHashFileSHA256(t *testing.T) {
	dir := t.TempDir()

	t.Run("known content", func(t *testing.T) {
		p := filepath.Join(dir, "data.bin")
		payload := []byte("hello kura sha256\n")
		if err := os.WriteFile(p, payload, 0600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		sum := sha256.Sum256(payload)
		wantHex := hex.EncodeToString(sum[:])

		gotHex, gotSize, err := HashFileSHA256(p)
		if err != nil {
			t.Fatalf("HashFileSHA256: %v", err)
		}
		if gotHex != wantHex {
			t.Fatalf("digest mismatch: got %q, want %q", gotHex, wantHex)
		}
		if gotSize != int64(len(payload)) {
			t.Fatalf("size mismatch: got %d, want %d", gotSize, len(payload))
		}
	})

	t.Run("empty file", func(t *testing.T) {
		p := filepath.Join(dir, "empty.bin")
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		gotHex, gotSize, err := HashFileSHA256(p)
		if err != nil {
			t.Fatalf("HashFileSHA256: %v", err)
		}
		const wantEmpty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
		if gotHex != wantEmpty {
			t.Fatalf("digest mismatch: got %q, want %q", gotHex, wantEmpty)
		}
		if gotSize != 0 {
			t.Fatalf("size mismatch: got %d, want 0", gotSize)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if _, _, err := HashFileSHA256(filepath.Join(dir, "missing.bin")); err == nil {
			t.Fatal("expected error for missing file")
		}
	})
}
