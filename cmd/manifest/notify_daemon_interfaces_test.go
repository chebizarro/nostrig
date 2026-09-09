package main

import (
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notificationworker"
)

var _ notificationworker.DeliverySigner = (*nostrcrypto.NIP46Signer)(nil)
