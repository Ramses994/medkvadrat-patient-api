package otp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

const (
	AccessScopeFamily = "family"
	AccessScopeDirect = "direct"
)

// MaxRecipientKey is an opaque recipient id. It is not a phone and is safe to store.
func MaxRecipientKey(userID int64) string {
	if userID <= 0 {
		return ""
	}
	return "max:" + strconv.FormatInt(userID, 10)
}

// MailboxRecipientKey is mail: plus 16 hex chars of HMAC-SHA256(mailbox).
// The mailbox itself is never stored or returned.
func MailboxRecipientKey(secret, mailbox string) string {
	mailbox = mailboxKey(mailbox)
	if mailbox == "" || secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(mailbox))
	sum := mac.Sum(nil)
	return "mail:" + hex.EncodeToString(sum[:8])
}

func mailboxKey(email string) string {
	email = strings.TrimSpace(email)
	i := strings.LastIndex(email, "@")
	if i < 0 {
		return email
	}
	return email[:i+1] + strings.ToLower(email[i+1:])
}
