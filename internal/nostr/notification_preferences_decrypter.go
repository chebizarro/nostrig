package nostr

import (
	"context"
	"fmt"

	gonostr "fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
)

// LocalCoordinatorDecrypter adapts a raw coordinator secret to Decrypter.
// Production workers should prefer an operator-owned remote implementation.
type LocalCoordinatorDecrypter struct {
	secret gonostr.SecretKey
}

// NewLocalCoordinatorDecrypter keeps the compatibility path explicit while
// preventing the wrapped secret from being serialized as public struct data.
func NewLocalCoordinatorDecrypter(secret gonostr.SecretKey) LocalCoordinatorDecrypter {
	return LocalCoordinatorDecrypter{secret: secret}
}

func (d LocalCoordinatorDecrypter) Decrypt(ctx context.Context, ciphertext string, sender gonostr.PubKey) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("decrypt notification interests: context is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	conversation, err := nip44.GenerateConversationKey(sender, d.secret)
	if err != nil {
		return "", fmt.Errorf("derive notification interest conversation key: %w", err)
	}
	return nip44.Decrypt(ciphertext, conversation)
}

func (d LocalCoordinatorDecrypter) CoordinatorPubkey() (gonostr.PubKey, error) {
	return d.secret.Public(), nil
}
