// Package bwcrypto implements the Bitwarden client-side crypto needed to
// decrypt vault items: KDF (PBKDF2 / Argon2id), key stretching, and the
// "2.<iv>.<ct>.<mac>" protected-string format (AES-256-CBC + HMAC-SHA256).
package bwcrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/pbkdf2"
)

// KdfType mirrors the Bitwarden KDF enumeration.
const (
	KdfPBKDF2   = 0
	KdfArgon2id = 1
)

// KdfParams describes the server-configured KDF for a user.
type KdfParams struct {
	Type        int `json:"type"`
	Iterations  int `json:"iterations"`
	MemoryMiB   int `json:"memory_mib"`
	Parallelism int `json:"parallelism"`
}

// DeriveMasterKey derives the 32-byte master key from the master password.
// email is the KDF salt (Bitwarden convention).
func DeriveMasterKey(password string, email string, p KdfParams) ([]byte, error) {
	switch p.Type {
	case KdfPBKDF2:
		if p.Iterations < 100_000 {
			return nil, fmt.Errorf("pbkdf2 iterations (%d) below the 100k minimum, refusing", p.Iterations)
		}
		return pbkdf2.Key([]byte(password), []byte(strings.ToLower(email)), p.Iterations, 32, sha256.New), nil
	case KdfArgon2id:
		if p.Iterations < 1 || p.MemoryMiB < 1 || p.Parallelism < 1 {
			return nil, fmt.Errorf("invalid argon2id parameters: t=%d m=%d p=%d", p.Iterations, p.MemoryMiB, p.Parallelism)
		}
		// Bitwarden pre-hashes the password with SHA-256 before Argon2id.
		pwHash := sha256.Sum256([]byte(password))
		return argon2.IDKey(pwHash[:], []byte(strings.ToLower(email)), uint32(p.Iterations), uint32(p.MemoryMiB)*1024, uint8(p.Parallelism), 32), nil
	default:
		return nil, fmt.Errorf("unsupported kdf type %d", p.Type)
	}
}

// StretchKeys expands a master key into the 32-byte "enc" and 32-byte "mac"
// keys used to decrypt the user's protected symmetric key. This is HKDF-Expand
// only (the master key is used directly as the PRK), per the Bitwarden spec.
func StretchKeys(master []byte) (enc, mac []byte, err error) {
	enc, err = HkdfExpand(master, []byte("enc"), 32)
	if err != nil {
		return nil, nil, fmt.Errorf("hkdf expand enc: %w", err)
	}
	mac, err = HkdfExpand(master, []byte("mac"), 32)
	if err != nil {
		return nil, nil, fmt.Errorf("hkdf expand mac: %w", err)
	}
	return enc, mac, nil
}

// HkdfExpand performs HKDF-Expand (RFC 5869) with SHA-256 using the stdlib.
func HkdfExpand(prk, info []byte, length int) ([]byte, error) {
	return hkdf.Expand(sha256.New, prk, string(info), length)
}

// SymmetricKey is a decrypted 64-byte Bitwarden symmetric key: 32-byte
// encryption key + 32-byte MAC key.
type SymmetricKey struct {
	EncKey []byte
	MacKey []byte
}

// NewSymmetricKey validates and splits a raw 64-byte symmetric key.
func NewSymmetricKey(raw []byte) (*SymmetricKey, error) {
	if len(raw) != 64 {
		return nil, fmt.Errorf("symmetric key must be 64 bytes, got %d", len(raw))
	}
	return &SymmetricKey{EncKey: raw[:32], MacKey: raw[32:]}, nil
}

// Decrypt decrypts a protected string ("2.<iv>.<ct>.<mac>" or legacy
// "0.<iv>.<ct>") with this key. Returns nil, nil for empty input.
func (k *SymmetricKey) Decrypt(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.SplitN(s, ".", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("malformed protected string (no version): %.16s", s)
	}
	// Bitwarden format: "2.<iv>|<ct>|<mac>" — version separated by a dot,
	// the payload segments by pipes.
	rest := parts[1]
	switch parts[0] {
	case "2":
		seg := strings.Split(rest, "|")
		if len(seg) != 3 {
			return nil, fmt.Errorf("malformed type-2 protected string (want iv.ct.mac, got %d parts)", len(seg))
		}
		iv, err := b64d(seg[0])
		if err != nil {
			return nil, fmt.Errorf("bad iv base64: %w", err)
		}
		ct, err := b64d(seg[1])
		if err != nil {
			return nil, fmt.Errorf("bad ciphertext base64: %w", err)
		}
		mac, err := b64d(seg[2])
		if err != nil {
			return nil, fmt.Errorf("bad mac base64: %w", err)
		}
		hm := hmac.New(sha256.New, k.MacKey)
		hm.Write(iv)
		hm.Write(ct)
		if subtle.ConstantTimeCompare(hm.Sum(nil), mac) != 1 {
			return nil, errors.New("mac mismatch: wrong key or corrupted data")
		}
		return aesCbcDecrypt(k.EncKey, iv, ct)
	case "0":
		seg := strings.Split(rest, "|")
		if len(seg) != 2 {
			return nil, fmt.Errorf("malformed type-0 protected string")
		}
		iv, err := b64d(seg[0])
		if err != nil {
			return nil, fmt.Errorf("bad iv base64: %w", err)
		}
		ct, err := b64d(seg[1])
		if err != nil {
			return nil, fmt.Errorf("bad ciphertext base64: %w", err)
		}
		return aesCbcDecrypt(k.EncKey, iv, ct)
	default:
		return nil, fmt.Errorf("unsupported protected string version %q", parts[0])
	}
}

// DecryptString is Decrypt with a string result. Empty input yields "".
func (k *SymmetricKey) DecryptString(s string) (string, error) {
	b, err := k.Decrypt(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func aesCbcDecrypt(key, iv, ct []byte) ([]byte, error) {
	if len(ct) == 0 {
		return nil, nil
	}
	if len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a multiple of the block size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	// Strip PKCS#7 padding.
	if len(pt) == 0 {
		return nil, nil
	}
	pad := int(pt[len(pt)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(pt) {
		return nil, errors.New("invalid PKCS#7 padding")
	}
	for _, b := range pt[len(pt)-pad:] {
		if int(b) != pad {
			return nil, errors.New("invalid PKCS#7 padding")
		}
	}
	return pt[:len(pt)-pad], nil
}

func b64d(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}
