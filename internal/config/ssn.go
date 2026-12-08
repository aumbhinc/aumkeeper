package config

import (
	"log"
	"os"

	"aumkeeper/internal/secure"
)

// devSSNKey is used only when APP_ENV=development and SSN_ENCRYPTION_KEY
// is unset. It is public, so it protects nothing: never use it for real data.
const devSSNKey = "ZGV2ZWxvcG1lbnQtb25seS1ub3Qtc2VjcmV0LWtleSE="

// SSNCipher returns the cipher for SSNs from SSN_ENCRYPTION_KEY (base64 of
// 32 random bytes; make one with `openssl rand -base64 32`). It returns
// nil when no usable key is set: the app still runs, but refuses to save
// SSNs rather than store them in the clear.
//
// Keep the key safe and never change it without re-encrypting: SSNs
// encrypted with a lost key cannot be recovered.
func SSNCipher() *secure.Cipher {
	key := os.Getenv("SSN_ENCRYPTION_KEY")
	if key == "" && os.Getenv("APP_ENV") == "development" {
		log.Println("⚠️ SSN_ENCRYPTION_KEY not set: using the public development key")
		key = devSSNKey
	}
	if key == "" {
		log.Println("⚠️ SSN_ENCRYPTION_KEY not set: SSNs cannot be saved")
		return nil
	}
	c, err := secure.NewCipher(key)
	if err != nil {
		log.Printf("❌ SSN_ENCRYPTION_KEY is invalid (%v): SSNs cannot be saved", err)
		return nil
	}
	return c
}
