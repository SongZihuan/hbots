package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
)

func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	serverPub, err := ecdh.X25519().NewPublicKey(serverPubKey)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(serverPub)
	if err != nil {
		return nil, err
	}
	ephPub := eph.PublicKey().Bytes()
	key, err := deriveSealKey(shared, ephPub, serverPubKey)
	if err != nil {
		return nil, err
	}
	nonce, ct, err := gcmSeal(key, []byte(plaintext), ephPub)
	if err != nil {
		return nil, err
	}
	return append(append(ephPub, nonce...), ct...), nil
}

func unseal(priv *ecdh.PrivateKey, sealed []byte) (string, error) {
	if len(sealed) < keySize+nonceSize+16 {
		return "", fmt.Errorf("sealed payload is truncated")
	}
	ephPub, nonce, ct := sealed[:keySize], sealed[keySize:keySize+nonceSize], sealed[keySize+nonceSize:]
	peer, err := ecdh.X25519().NewPublicKey(ephPub)
	if err != nil {
		return "", err
	}
	shared, err := priv.ECDH(peer)
	if err != nil {
		return "", err
	}
	key, err := deriveSealKey(shared, ephPub, priv.PublicKey().Bytes())
	if err != nil {
		return "", err
	}
	plain, err := gcmOpen(key, nonce, ct, ephPub)
	return string(plain), err
}

func deriveSealKey(shared, ephPub, serverPub []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, shared, append(append([]byte(nil), ephPub...), serverPub...), "hbots/secret/seal", keySize)
}

func gcmSeal(key, plaintext, aad []byte) ([]byte, []byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, gcm.Seal(nil, nonce, plaintext, aad), nil
}

func gcmOpen(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("invalid nonce size")
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
