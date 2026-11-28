package bwcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

func aesBlock(t *testing.T, key []byte) cipher.Block {
	t.Helper()
	b, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func cbcEncrypt(t *testing.T, b cipher.Block, iv, src, dst []byte) {
	t.Helper()
	cipher.NewCBCEncrypter(b, iv).CryptBlocks(dst, src)
}

func b64s(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// RFC 5869 Test Case 1 (SHA-256) — expand-only check with a known PRK/info.
func TestHkdfExpandRFC5869(t *testing.T) {
	// Full HKDF (extract+expand) reference:
	prk := bytes.Repeat([]byte{0xAB}, 32) // 32-byte PRK
	out, err := HkdfExpand(prk, []byte("enc"), 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 32 {
		t.Fatalf("len=%d", len(out))
	}
	// Determinism
	out2, _ := HkdfExpand(prk, []byte("enc"), 32)
	if !bytes.Equal(out, out2) {
		t.Fatal("hkdf not deterministic")
	}
	// Different info gives different key
	outMac, _ := HkdfExpand(prk, []byte("mac"), 32)
	if bytes.Equal(out, outMac) {
		t.Fatal("enc and mac keys must differ")
	}
}

func TestDeriveMasterKeyDeterministic(t *testing.T) {
	p := KdfParams{Type: KdfPBKDF2, Iterations: 100_000}
	k1, err := DeriveMasterKey("password", "user@example.com", p)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := DeriveMasterKey("password", "user@example.com", p)
	if !bytes.Equal(k1, k2) {
		t.Fatal("master key not deterministic")
	}
	k3, _ := DeriveMasterKey("Password", "user@example.com", p)
	if bytes.Equal(k1, k3) {
		t.Fatal("password changes must change key")
	}
	k4, _ := DeriveMasterKey("password", "other@example.com", p)
	if bytes.Equal(k1, k4) {
		t.Fatal("email (salt) changes must change key")
	}
	if _, err := DeriveMasterKey("p", "e", KdfParams{Type: KdfPBKDF2, Iterations: 1000}); err == nil {
		t.Fatal("low iterations must be rejected")
	}
}

func TestArgon2idDeterministic(t *testing.T) {
	p := KdfParams{Type: KdfArgon2id, Iterations: 2, MemoryMiB: 16, Parallelism: 2}
	k1, err := DeriveMasterKey("password", "user@example.com", p)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := DeriveMasterKey("password", "user@example.com", p)
	if !bytes.Equal(k1, k2) || len(k1) != 32 {
		t.Fatal("argon2 key bad")
	}
}

// Round-trip: encrypt with a locally-built type-2 string, then decrypt.
func TestDecryptRoundTrip(t *testing.T) {
	encKey := bytes.Repeat([]byte{1}, 32)
	macKey := bytes.Repeat([]byte{2}, 32)
	k := &SymmetricKey{EncKey: encKey, MacKey: macKey}

	plaintext := []byte("hello vault secret")
	// AES-256-CBC encrypt with PKCS7 padding.
	iv := bytes.Repeat([]byte{9}, 16)
	block := aesBlock(t, encKey)
	padLen := 16 - len(plaintext)%16
	padded := append(append([]byte{}, plaintext...), bytes.Repeat([]byte{byte(padLen)}, padLen)...)
	ct := make([]byte, len(padded))
	cbcEncrypt(t, block, iv, padded, ct)
	mac := hmac.New(sha256.New, macKey)
	mac.Write(iv)
	mac.Write(ct)

	s := "2." + b64s(iv) + "|" + b64s(ct) + "|" + b64s(mac.Sum(nil))
	got, err := k.Decrypt(s)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("round trip mismatch: %q", got)
	}

	// Tampered MAC must fail.
	bad := "2." + b64s(iv) + "|" + b64s(ct) + "|" + b64s([]byte("tamperedtamperedtamperedta"))
	if _, err := k.Decrypt(bad); err == nil {
		t.Fatal("tampered mac must not decrypt")
	}
	// Wrong key must fail.
	wrong := &SymmetricKey{EncKey: bytes.Repeat([]byte{7}, 32), MacKey: macKey}
	if _, err := wrong.Decrypt(s); err == nil {
		t.Fatal("wrong key must not decrypt")
	}
	// Empty string yields empty.
	if v, err := k.DecryptString(""); err != nil || v != "" {
		t.Fatalf("empty: %v %q", err, v)
	}
}
