package smtpimap

import (
	"encoding/base64"
	"fmt"
	"net/mail"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

var b64 = base64.RawURLEncoding

// messageID is base64url(mailbox) "." uidvalidity "." uid. A UIDVALIDITY that
// no longer matches means the uid names a different message now.
func messageID(mailbox string, validity uint32, uid imap.UID) string {
	return b64.EncodeToString([]byte(mailbox)) + "." + strconv.FormatUint(uint64(validity), 10) + "." + strconv.FormatUint(uint64(uid), 10)
}

func parseMessageID(id string) (mailbox string, validity uint32, uid imap.UID, err error) {
	parts := strings.Split(id, ".")
	if len(parts) != 3 {
		return "", 0, 0, fmt.Errorf("%w: message id %q", provider.ErrNotFound, id)
	}
	name, err1 := b64.DecodeString(parts[0])
	v, err2 := strconv.ParseUint(parts[1], 10, 32)
	u, err3 := strconv.ParseUint(parts[2], 10, 32)
	if err1 != nil || err2 != nil || err3 != nil || len(name) == 0 || u == 0 {
		return "", 0, 0, fmt.Errorf("%w: message id %q", provider.ErrNotFound, id)
	}
	return string(name), uint32(v), imap.UID(u), nil
}

// threadIDFromHeader is the base64url of the conversation root: the first
// Message-ID in References, else In-Reply-To, else the message's own id.
func threadIDFromHeader(h mail.Header) string {
	root := firstMessageID(h.Get("References"))
	if root == "" {
		root = firstMessageID(h.Get("In-Reply-To"))
	}
	if root == "" {
		root = strings.TrimSpace(h.Get("Message-Id"))
	}
	if root == "" {
		return ""
	}
	return b64.EncodeToString([]byte(root))
}

func firstMessageID(s string) string {
	i := strings.IndexByte(s, '<')
	if i < 0 {
		return ""
	}
	j := strings.IndexByte(s[i:], '>')
	if j < 0 {
		return ""
	}
	return s[i : i+j+1]
}

// parseThreadID returns the root Message-ID a thread id names.
func parseThreadID(id string) (string, error) {
	b, err := b64.DecodeString(id)
	root := string(b)
	if err != nil || !strings.HasPrefix(root, "<") || !strings.HasSuffix(root, ">") || strings.ContainsAny(root, " \r\n\"") {
		return "", fmt.Errorf("%w: thread id %q", provider.ErrNotFound, id)
	}
	return root, nil
}

// cursor is "v1.<uidvalidity>.<last uid>": the next page is the UIDs below it.
func encodeCursor(validity uint32, uid imap.UID) string {
	return fmt.Sprintf("v1.%d.%d", validity, uid)
}

func parseCursor(c string) (validity uint32, uid imap.UID, err error) {
	parts := strings.Split(c, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return 0, 0, fmt.Errorf("%w: cursor", provider.ErrInvalidQuery)
	}
	v, err1 := strconv.ParseUint(parts[1], 10, 32)
	u, err2 := strconv.ParseUint(parts[2], 10, 32)
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("%w: cursor", provider.ErrInvalidQuery)
	}
	return uint32(v), imap.UID(u), nil
}
