package identity

import (
	"crypto/rand"
	"encoding/hex"
)

func RandomID(prefix string, size int) string {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + "_" + hex.EncodeToString(b)
}
