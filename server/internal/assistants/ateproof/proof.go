// Package ateproof binds a bootstrap archive to one live initializer instance.
package ateproof

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
)

const (
	PublicKeyEnv = "ATE_BOOTSTRAP_PUBLIC_KEY"
	Header       = "X-ATE-Bootstrap-Signature"
	NonceSize    = 32
)

func message(nonce, archive []byte) []byte {
	digest := sha256.Sum256(archive)
	data := append([]byte("kit-ate-bootstrap-v1\x00"), nonce...)
	return append(data, digest[:]...)
}

func Sign(key ed25519.PrivateKey, nonce, archive []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, message(nonce, archive)))
}

func Verify(key ed25519.PublicKey, nonce, archive []byte, signature string) bool {
	sig, err := base64.StdEncoding.DecodeString(signature)
	return err == nil && len(key) == ed25519.PublicKeySize && len(nonce) == NonceSize && ed25519.Verify(key, message(nonce, archive), sig)
}
